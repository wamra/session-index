package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/wamra/session-index/internal/filelock"
	"github.com/wamra/session-index/internal/paths"
)

// Archives written by earlier versions keep chunk_vec as a sqlite-vec "vec0"
// virtual table. This build has no vec0 module: it reads those vectors
// straight from the vec0 shadow tables (read-only opens, peers), and a
// writable open converts the table once into the plain table of
// CreateChunkVecSQL, copying every stored vector (nothing is re-embedded).
//
// The vec0 storage read here is that of sqlite-vec v0.1.6 (the version the
// earlier builds embedded): for a table T,
//   - T_chunks(chunk_id, size, validity, rowids): one row per chunk of `size`
//     slots; bit i of validity marks slot i in use;
//   - T_rowids(rowid, id, chunk_id, chunk_offset): the slot of every live row;
//   - T_vector_chunks00(rowid = chunk_id, vectors): size*dims little-endian
//     float32 values;
//   - T_metadatachunksNN(rowid = chunk_id, data): metadata column NN, an
//     int64 per slot for INTEGER, a 16-byte view per slot for TEXT (int32
//     length, then the first 12 bytes);
//   - T_metadatatextNN(rowid, data): the whole TEXT value when longer than 12
//     bytes, keyed by the row's rowid.
// A deleted row keeps its bytes in the chunk; only its validity bit and its
// T_rowids row are removed, so live rows are found through T_rowids.

// VecLayout is how an archive stores chunk_vec.
type VecLayout int

const (
	// VecNone: no chunk_vec table.
	VecNone VecLayout = iota
	// VecTable: the plain table of CreateChunkVecSQL.
	VecTable
	// VecLegacy: the vec0 virtual table of earlier versions.
	VecLegacy
)

var legacyVecRe = regexp.MustCompile(`(?is)^\s*CREATE\s+VIRTUAL\s+TABLE\b.*\bUSING\s+vec0\s*\(`)

// vecLayout reads how chunk_vec is stored, with its DDL.
func vecLayout(ctx context.Context, q Querier) (VecLayout, string, error) {
	rows, err := q.QueryContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='chunk_vec'`)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	if !rows.Next() {
		return VecNone, "", rows.Err()
	}
	var ddl sql.NullString
	if err := rows.Scan(&ddl); err != nil {
		return 0, "", err
	}
	if legacyVecRe.MatchString(ddl.String) {
		return VecLegacy, ddl.String, nil
	}
	return VecTable, ddl.String, nil
}

// ChunkVecLayout reports how the archive behind db stores chunk_vec.
func ChunkVecLayout(ctx context.Context, db Querier) (VecLayout, error) {
	l, _, err := vecLayout(ctx, db)
	return l, err
}

const (
	metaText = iota
	metaInteger
)

type legacyCol struct {
	name string
	kind int
}

// legacyDef is the part of a vec0 definition this reader supports: one
// float32 vector column and TEXT/INTEGER metadata columns, in order.
type legacyDef struct {
	dims int
	meta []legacyCol
}

var (
	legacyVecColRe  = regexp.MustCompile(`(?i)^\w+\s+float\[(\d+)\]$`)
	legacyMetaColRe = regexp.MustCompile(`(?i)^(\w+)\s+(text|integer|int)$`)
)

func parseLegacyDef(ddl string) (legacyDef, error) {
	var d legacyDef
	open := strings.Index(ddl, "(")
	end := strings.LastIndex(ddl, ")")
	if open < 0 || end < open {
		return d, fmt.Errorf("unreadable vec0 definition: %s", ddl)
	}
	for _, part := range strings.Split(ddl[open+1:end], ",") {
		part = strings.Join(strings.Fields(part), " ")
		if m := legacyVecColRe.FindStringSubmatch(part); m != nil && d.dims == 0 {
			d.dims, _ = strconv.Atoi(m[1])
			continue
		}
		if m := legacyMetaColRe.FindStringSubmatch(part); m != nil {
			k := metaText
			if !strings.EqualFold(m[2], "text") {
				k = metaInteger
			}
			d.meta = append(d.meta, legacyCol{name: strings.ToLower(m[1]), kind: k})
			continue
		}
		return d, fmt.Errorf("unsupported vec0 column %q in %s", part, ddl)
	}
	if d.dims <= 0 {
		return d, fmt.Errorf("no float vector column in %s", ddl)
	}
	return d, nil
}

type legacyPos struct {
	id, off int64
}

// scanLegacy calls fn for every live row of a vec0 chunk_vec, read from its
// shadow tables through q (use one transaction for a consistent snapshot).
func scanLegacy(ctx context.Context, q Querier, ddl string, f VecFilter, fn func(*VecRow) error) error {
	def, err := parseLegacyDef(ddl)
	if err != nil {
		return err
	}
	if f.Dims > 0 && f.Dims != def.dims {
		return fmt.Errorf("vector size %d, chunk_vec stores %d", f.Dims, def.dims)
	}
	wantMeta := f.Meta || f.Project != "" || f.Kind != "" || f.Role != "" || f.Since != 0
	colIdx := map[string]int{}
	for i, c := range def.meta {
		colIdx[c.name] = i
	}
	for _, n := range []string{"session_id", "project", "kind", "role", "ts"} {
		if _, ok := colIdx[n]; !ok && wantMeta {
			return fmt.Errorf("vec0 chunk_vec has no %s column", n)
		}
	}

	byChunk := map[int64][]legacyPos{}
	if err := eachRow(ctx, q, `SELECT rowid, chunk_id, chunk_offset FROM chunk_vec_rowids`, nil, func(r *sql.Rows) error {
		var p legacyPos
		var chunk int64
		if err := r.Scan(&p.id, &chunk, &p.off); err != nil {
			return err
		}
		if f.IDs != nil && !f.IDs[p.id] {
			return nil
		}
		byChunk[chunk] = append(byChunk[chunk], p)
		return nil
	}); err != nil {
		return err
	}
	long := make([]map[int64]string, len(def.meta))
	if wantMeta {
		for i, c := range def.meta {
			if c.kind != metaText {
				continue
			}
			m := map[int64]string{}
			if err := eachRow(ctx, q, fmt.Sprintf(`SELECT rowid, data FROM chunk_vec_metadatatext%02d`, i), nil, func(r *sql.Rows) error {
				var id int64
				var s sql.NullString
				if err := r.Scan(&id, &s); err != nil {
					return err
				}
				m[id] = s.String
				return nil
			}); err != nil {
				return err
			}
			long[i] = m
		}
	}

	type chunk struct {
		id, size int64
		validity []byte
	}
	var chunks []chunk
	if err := eachRow(ctx, q, `SELECT chunk_id, size, validity FROM chunk_vec_chunks ORDER BY chunk_id`, nil, func(r *sql.Rows) error {
		var c chunk
		if err := r.Scan(&c.id, &c.size, &c.validity); err != nil {
			return err
		}
		chunks = append(chunks, c)
		return nil
	}); err != nil {
		return err
	}
	seen := 0
	vbytes := int64(def.dims) * 4
	row := &VecRow{}
	for _, c := range chunks {
		pos := byChunk[c.id]
		if len(pos) == 0 {
			continue
		}
		seen += len(pos)
		vectors, err := blobByRowid(ctx, q, `chunk_vec_vector_chunks00`, "vectors", c.id)
		if err != nil {
			return err
		}
		if int64(len(vectors)) < c.size*vbytes {
			return fmt.Errorf("vec0 chunk %d: %d vector bytes, want %d", c.id, len(vectors), c.size*vbytes)
		}
		metas := make([][]byte, len(def.meta))
		if wantMeta {
			for i := range def.meta {
				if metas[i], err = blobByRowid(ctx, q, fmt.Sprintf(`chunk_vec_metadatachunks%02d`, i), "data", c.id); err != nil {
					return err
				}
			}
		}
		for _, p := range pos {
			if p.off < 0 || p.off >= c.size || int64(len(c.validity)) <= p.off/8 || c.validity[p.off/8]&(1<<(p.off%8)) == 0 {
				return fmt.Errorf("vec0 row %d: slot %d of chunk %d is not marked in use", p.id, p.off, c.id)
			}
			*row = VecRow{ID: p.id, Embedding: vectors[p.off*vbytes : (p.off+1)*vbytes]}
			if wantMeta {
				vals := make([]string, len(def.meta))
				ints := make([]int64, len(def.meta))
				for i, col := range def.meta {
					b := metas[i]
					switch col.kind {
					case metaInteger:
						if int64(len(b)) < (p.off+1)*8 {
							return fmt.Errorf("vec0 metadata %s of chunk %d is short", col.name, c.id)
						}
						ints[i] = int64(binary.LittleEndian.Uint64(b[p.off*8:]))
					case metaText:
						if int64(len(b)) < (p.off+1)*16 {
							return fmt.Errorf("vec0 metadata %s of chunk %d is short", col.name, c.id)
						}
						v := b[p.off*16 : (p.off+1)*16]
						n := int(int32(binary.LittleEndian.Uint32(v)))
						switch {
						case n < 0:
							return fmt.Errorf("vec0 row %d: bad %s length %d", p.id, col.name, n)
						case n <= 12:
							vals[i] = string(v[4 : 4+n])
						default:
							s, ok := long[i][p.id]
							if !ok || len(s) != n {
								return fmt.Errorf("vec0 row %d: %s text missing", p.id, col.name)
							}
							vals[i] = s
						}
					}
				}
				row.SessionID = vals[colIdx["session_id"]]
				row.Project = vals[colIdx["project"]]
				row.Kind = vals[colIdx["kind"]]
				row.Role = vals[colIdx["role"]]
				row.TS = ints[colIdx["ts"]]
				if !f.match(row) {
					continue
				}
			}
			if err := fn(row); err != nil {
				return err
			}
		}
	}
	total := 0
	for _, p := range byChunk {
		total += len(p)
	}
	if seen != total {
		return fmt.Errorf("vec0 chunk_vec: %d rows point at missing chunks", total-seen)
	}
	return nil
}

func blobByRowid(ctx context.Context, q Querier, table, col string, rowid int64) ([]byte, error) {
	var b []byte
	found := false
	err := eachRow(ctx, q, `SELECT `+col+` FROM `+table+` WHERE rowid = ?`, []any{rowid}, func(r *sql.Rows) error {
		found = true
		return r.Scan(&b)
	})
	if err == nil && !found {
		err = fmt.Errorf("%s has no row %d", table, rowid)
	}
	return b, err
}

func eachRow(ctx context.Context, q Querier, query string, args []any, fn func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// vecDigest is an order-independent checksum of chunk_vec rows.
type vecDigest struct {
	n   int
	sum [4]uint64
}

func (d *vecDigest) add(r *VecRow) {
	h := sha256.New()
	fmt.Fprintf(h, "%d\x00%s\x00%s\x00%s\x00%s\x00%d\x00", r.ID, r.SessionID, r.Project, r.Kind, r.Role, r.TS)
	h.Write(r.Embedding)
	s := h.Sum(nil)
	for i := range d.sum {
		d.sum[i] += binary.LittleEndian.Uint64(s[i*8:])
	}
	d.n++
}

var legacyShadowRe = regexp.MustCompile(`^chunk_vec_(info|chunks|rowids|auxiliary|vector_chunks\d\d|metadatachunks\d\d|metadatatext\d\d)$`)

// migrateLegacyVec converts a vec0 chunk_vec into the plain table, in one
// IMMEDIATE transaction: every live vector and its metadata is copied, the
// copy is checked (row count and checksum against the vec0 rows), then the
// vec0 table and its shadow tables are dropped. A failure leaves the archive
// as it was.
func migrateLegacyVec(db *sql.DB) error {
	ctx := context.Background()
	if l, _, err := vecLayout(ctx, db); err != nil || l != VecLegacy {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			conn.ExecContext(ctx, `ROLLBACK`)
		}
	}()
	// Another process may have converted it while this one waited for the lock.
	l, ddl, err := vecLayout(ctx, conn)
	if err != nil {
		return err
	}
	if l != VecLegacy {
		done = true
		_, err := conn.ExecContext(ctx, `COMMIT`)
		return err
	}
	legacyConvertAttempts.Add(1)
	def, err := parseLegacyDef(ddl)
	if err != nil {
		return err
	}
	create := strings.Replace(CreateChunkVecSQL(def.dims), "chunk_vec(", "chunk_vec_v2(", 1)
	if _, err := conn.ExecContext(ctx, create); err != nil {
		return err
	}
	stmt, err := conn.PrepareContext(ctx, `INSERT INTO chunk_vec_v2(id, embedding, session_id, project, kind, role, ts) VALUES (?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	var src vecDigest
	err = scanLegacy(ctx, conn, ddl, VecFilter{Meta: true}, func(r *VecRow) error {
		src.add(r)
		_, err := stmt.ExecContext(ctx, r.ID, r.Embedding, r.SessionID, r.Project, r.Kind, r.Role, r.TS)
		return err
	})
	stmt.Close()
	if err != nil {
		return err
	}
	var live int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM chunk_vec_rowids`).Scan(&live); err != nil {
		return err
	}
	var dst vecDigest
	if err := scanTable(ctx, conn, "chunk_vec_v2", VecFilter{Meta: true}, func(r *VecRow) error { dst.add(r); return nil }); err != nil {
		return err
	}
	if src.n != live || dst != src {
		return fmt.Errorf("copy check failed: %d live vec0 rows, %d read, %d copied (checksums equal: %v)", live, src.n, dst.n, dst.sum == src.sum)
	}

	var shadows []string
	if err := eachRow(ctx, conn, `SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'chunk\_vec\_%' ESCAPE '\'`, nil, func(r *sql.Rows) error {
		var n string
		if err := r.Scan(&n); err != nil {
			return err
		}
		if legacyShadowRe.MatchString(n) {
			shadows = append(shadows, n)
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `DROP TABLE chunk_vec`); err != nil {
		return fmt.Errorf("drop the vec0 table: %w", err)
	}
	for _, n := range shadows {
		if _, err := conn.ExecContext(ctx, `DROP TABLE "`+n+`"`); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, `ALTER TABLE chunk_vec_v2 RENAME TO chunk_vec`); err != nil {
		return err
	}
	if BeforeVecConvertCommit != nil {
		BeforeVecConvertCommit()
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	done = true
	fmt.Fprintf(os.Stderr, "session-index: converted %d vectors from the vec0 chunk_vec table to a plain table (copied, not re-embedded)\n", src.n)
	return nil
}

// Conn is the part of *sql.Conn and *sql.Tx ResetChunkVec uses.
type Conn interface {
	Querier
	Execer
}

// ResetChunkVec empties chunk_vec inside the caller's write transaction. With
// dims > 0 the table is recreated at that size (a changed embedder); with
// dims == 0 the rows are deleted and the size kept. A vec0 table of an
// earlier version (one that could not be converted) is dropped with its
// shadow tables and recreated as the plain table.
func ResetChunkVec(ctx context.Context, c Conn, dims int) error {
	l, ddl, err := vecLayout(ctx, c)
	if err != nil {
		return err
	}
	if l == VecTable && dims == 0 {
		_, err := c.ExecContext(ctx, `DELETE FROM chunk_vec`)
		return err
	}
	if dims == 0 {
		if dims = ddlDims(ddl); dims == 0 {
			dims = VecDim
		}
	}
	var drop []string
	if l != VecNone {
		drop = append(drop, "chunk_vec")
	}
	if l == VecLegacy {
		if err := eachRow(ctx, c, `SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'chunk\_vec\_%' ESCAPE '\'`, nil, func(r *sql.Rows) error {
			var n string
			if err := r.Scan(&n); err != nil {
				return err
			}
			if legacyShadowRe.MatchString(n) {
				drop = append(drop, n)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for _, n := range drop {
		if _, err := c.ExecContext(ctx, `DROP TABLE "`+n+`"`); err != nil {
			return err
		}
	}
	_, err = c.ExecContext(ctx, CreateChunkVecSQL(dims))
	return err
}

// The vec0 module stub. Every connection registers it, so that a vec0
// chunk_vec of an earlier version can be connected: PRAGMA integrity_check
// (run on every copy by encrypt, decrypt and publish) connects every virtual
// table, and DROP TABLE needs the module. Queries on the stub fail with a
// hint instead of "no such module", and creating a vec0 table is refused.
// Its Destroy leaves the shadow tables alone (migrateLegacyVec drops them
// after copying), so a DROP outside the conversion loses no vector.
// (Destroy must not fail: the driver releases the table on any Destroy.)

var errLegacyVec0 = errors.New("chunk_vec is a vec0 table from an earlier version; open the archive for writing once (for example `session-index sweep`) to convert it")

type vec0Stub struct{}

func vec0StubConnect(c *sqlite3.Conn, _, _, _ string, _ ...string) (vec0Stub, error) {
	return vec0Stub{}, c.DeclareVTab(`CREATE TABLE x(embedding, session_id, project, kind, role, ts)`)
}

func vec0StubCreate(*sqlite3.Conn, string, string, string, ...string) (vec0Stub, error) {
	return vec0Stub{}, errLegacyVec0
}

func (vec0Stub) BestIndex(*sqlite3.IndexInfo) error { return errLegacyVec0 }
func (vec0Stub) Open() (sqlite3.VTabCursor, error)  { return nil, errLegacyVec0 }
func (vec0Stub) Destroy() error                     { return nil }

func registerVec0Stub(c *sqlite3.Conn) error {
	return sqlite3.CreateModule(c, "vec0", vec0StubCreate, vec0StubConnect)
}

// DeleteVecs deletes the chunk_vec rows whose rowid matches cond (a WHERE
// clause on "rowid", for example "rowid=?") and returns how many. On a vec0
// table of an earlier version that is not converted yet (a hook leaves the
// conversion to the embed it starts), the vec0 stub cannot be written, so the
// rows are removed from its chunk_vec_rowids shadow table instead: the
// conversion copies only the rows listed there, so a deleted vector does not
// come back, and the slot it leaves is dropped with the vec0 table.
func DeleteVecs(ctx context.Context, c Conn, cond string, args ...any) (int64, error) {
	l, _, err := vecLayout(ctx, c)
	if err != nil {
		return 0, err
	}
	table := "chunk_vec"
	switch l {
	case VecNone:
		return 0, nil
	case VecLegacy:
		table = "chunk_vec_rowids"
	}
	r, err := c.ExecContext(ctx, `DELETE FROM `+table+` WHERE `+cond, args...)
	if err != nil {
		return 0, err
	}
	n, _ := r.RowsAffected()
	return n, nil
}

// BeforeVecConvertCommit is a test seam: when set, the vec0 conversion calls
// it after the copy, the drops and the rename, just before COMMIT (the
// stress tests kill the process there).
var BeforeVecConvertCommit func()

// vecConvertRetry is how long a failed vec0 conversion waits before an open
// tries again (a var so tests can shorten it).
var vecConvertRetry = time.Hour

// legacyConvertAttempts counts migrateLegacyVec runs that found a vec0 table
// (for tests).
var legacyConvertAttempts atomic.Int64

// VecConvertLockPath is the lock held by the process converting the vec0
// table of the archive at path.
func VecConvertLockPath(path string) string { return paths.SidecarBase(path) + ".vecconvert.lock" }

// VecConvertFailedPath records the last failed vec0 conversion of the archive
// at path (time and error); its age gates the next attempt.
func VecConvertFailedPath(path string) string { return paths.SidecarBase(path) + ".vecconvert-failed" }

// convertLegacyVec converts a vec0 chunk_vec once, without ever failing the
// open. Only one process tries at a time: an open that finds the lock taken
// goes on with the vec0 table (its rows can still be read and deleted, see
// DeleteVecs) rather than wait behind a copy of every vector. A failure is
// recorded next to the archive and not retried for vecConvertRetry, so a
// full disk does not make every hook-started embed copy all vectors again.
// After a conversion the WAL, which then holds a copy of every vector, is
// checkpointed and truncated. With path == "" (MigrateWith on a bare handle)
// it converts without lock or record.
func convertLegacyVec(db *sql.DB, path string) {
	ctx := context.Background()
	if l, _, err := vecLayout(ctx, db); err != nil || l != VecLegacy {
		return
	}
	if path != "" {
		fp := VecConvertFailedPath(path)
		if fi, err := os.Stat(fp); err == nil && time.Since(fi.ModTime()) < vecConvertRetry {
			return
		}
		lk, err := filelock.Try(VecConvertLockPath(path))
		if err != nil {
			return // another process is converting
		}
		defer lk.Release()
	}
	err := migrateLegacyVec(db)
	if err != nil {
		// Nothing was changed. The open goes on so archiving continues; search
		// reads the vec0 vectors; new embeddings wait for the conversion.
		retry := ""
		if path != "" {
			msg := fmt.Sprintf("%s %v\n", time.Now().UTC().Format(time.RFC3339), err)
			os.WriteFile(VecConvertFailedPath(path), []byte(msg), 0o600)
			retry = fmt.Sprintf("; it is tried again after %s, or sooner once %s is removed", vecConvertRetry, VecConvertFailedPath(path))
		}
		fmt.Fprintf(os.Stderr, "session-index: could not convert the vec0 chunk_vec table, left as it was: %v. Archiving and search go on; new embeddings wait for the conversion%s. Every stored vector is kept (`session-index rebuild-derived` would drop them all and re-embed, so it is not needed for this)\n", err, retry)
		return
	}
	if path == "" {
		return
	}
	os.Remove(VecConvertFailedPath(path))
	if conn, err := db.Conn(ctx); err == nil { // OpenWith's handle: busy_timeout 30000
		conn.ExecContext(ctx, `PRAGMA busy_timeout=2000`)
		conn.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
		conn.ExecContext(ctx, `PRAGMA busy_timeout=30000`)
		conn.Close()
	}
}
