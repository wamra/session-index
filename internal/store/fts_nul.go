package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wamra/session-index/internal/filelock"
	"github.com/wamra/session-index/internal/paths"
)

// Text containing a NUL byte is tokenized differently by the SQLite of the
// 1.x builds (driver v0.21.3), whose FTS5 trigram tokenizer stopped at the
// first NUL, and by this one, which indexes the whole text. On an archive
// written by 1.x this engine therefore reports a "malformed inverted index"
// for every FTS5 table holding such a row, and deleting such a row here
// re-tokenizes it differently from what was indexed: the delete fails
// ("database disk image is malformed") or damages the index.
//
// So:
//   - text is indexed without NUL bytes (FTSText): both engines tokenize it
//     the same way, and 1.x builds writing to a shared archive can delete it;
//   - the first normal (not deferred) open of an archive that is not marked
//     with FTSRebuiltKey replaces the NUL bytes in the indexed text (the
//     content of tool_fts, asset_fts and file_fts, and chunks.text, which
//     chunk_fts indexes; never the archived records), rebuilds every FTS5
//     table and sets the mark. A rebuild re-reads the content, so it also
//     undoes any damage done to the index by an earlier build;
//   - a row that still holds a NUL when it is deleted (before that rebuild,
//     or written later by an older build on a shared archive) was indexed by
//     an engine that is not known, so DeleteFTS and DeleteChunkFTS leave it
//     and record it in fts_pending; the next normal open deletes it and
//     rebuilds.

// FTSRebuiltKey is the meta key set once every FTS5 table of the archive was
// rebuilt over NUL-free text by this engine (or the archive was created by
// it).
const FTSRebuiltKey = "fts_nul_rebuilt"

// FTSText returns s as it is indexed: every NUL byte replaced by a space.
func FTSText(s string) string {
	if strings.IndexByte(s, 0) < 0 {
		return s
	}
	return strings.ReplaceAll(s, "\x00", " ")
}

type ftsInfo struct {
	name string
	// content is the external content table ("" when the table stores its
	// content in name_content) and contentRowid its key column.
	content, contentRowid string
	cols                  []string
}

var (
	ftsContentRe      = regexp.MustCompile(`(?i)\bcontent\s*=\s*'([^']*)'`)
	ftsContentRowidRe = regexp.MustCompile(`(?i)\bcontent_rowid\s*=\s*'([^']*)'`)
)

func ftsInfoOf(ctx context.Context, q Querier, table string) (ftsInfo, error) {
	inf := ftsInfo{name: table}
	if strings.ContainsAny(table, "\"` ") {
		return inf, fmt.Errorf("fts table name %q", table)
	}
	var ddl string
	if err := eachRow(ctx, q, `SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, []any{table}, func(r *sql.Rows) error { return r.Scan(&ddl) }); err != nil {
		return inf, err
	}
	if ddl == "" {
		return inf, fmt.Errorf("no fts table %s", table)
	}
	if m := ftsContentRe.FindStringSubmatch(ddl); m != nil {
		inf.content = m[1]
		inf.contentRowid = "rowid"
		if m := ftsContentRowidRe.FindStringSubmatch(ddl); m != nil {
			inf.contentRowid = m[1]
		}
	}
	err := eachRow(ctx, q, `SELECT name FROM pragma_table_info(?)`, []any{table}, func(r *sql.Rows) error {
		var n string
		if err := r.Scan(&n); err != nil {
			return err
		}
		inf.cols = append(inf.cols, n)
		return nil
	})
	if err == nil && len(inf.cols) == 0 {
		err = fmt.Errorf("fts table %s has no columns", table)
	}
	return inf, err
}

// rowDigest is a checksum of the column values of one FTS row, the same for
// the values read through the table and through its _content shadow table.
func rowDigest(vals []any) string {
	h := sha256.New()
	var n [8]byte
	for _, v := range vals {
		switch x := v.(type) {
		case nil:
			h.Write([]byte{'n'})
		case int64:
			h.Write([]byte{'i'})
			binary.LittleEndian.PutUint64(n[:], uint64(x))
			h.Write(n[:])
		case float64:
			h.Write([]byte{'f'})
			binary.LittleEndian.PutUint64(n[:], math.Float64bits(x))
			h.Write(n[:])
		case string:
			binary.LittleEndian.PutUint64(n[:], uint64(len(x)))
			h.Write([]byte{'s'})
			h.Write(n[:])
			h.Write([]byte(x))
		case []byte:
			binary.LittleEndian.PutUint64(n[:], uint64(len(x)))
			h.Write([]byte{'s'})
			h.Write(n[:])
			h.Write(x)
		default:
			fmt.Fprintf(h, "?%v", x)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func hasNul(vals []any) bool {
	for _, v := range vals {
		switch x := v.(type) {
		case string:
			if strings.IndexByte(x, 0) >= 0 {
				return true
			}
		case []byte:
			if bytes.IndexByte(x, 0) >= 0 {
				return true
			}
		}
	}
	return false
}

// scanRow reads one row of n+1 columns (rowid first).
func scanRow(r *sql.Rows, n int) (int64, []any, error) {
	var id int64
	vals := make([]any, n)
	dst := make([]any, n+1)
	dst[0] = &id
	for i := range vals {
		dst[i+1] = &vals[i]
	}
	err := r.Scan(dst...)
	return id, vals, err
}

func deferFTSDelete(ctx context.Context, e Execer, table string, rowid int64, digest string) error {
	_, err := e.ExecContext(ctx, `INSERT OR REPLACE INTO fts_pending(tbl, rid, digest) VALUES(?,?,?)`, table, rowid, digest)
	return err
}

// DeleteFTS deletes the rows of an FTS5 table that stores its content
// (tool_fts, asset_fts, file_fts) matching cond, a trusted WHERE clause on its
// columns. A row whose text holds a NUL byte is left in place and recorded in
// fts_pending instead (see the comment at the top of this file); the next
// normal open deletes it. It returns how many rows matched.
func DeleteFTS(ctx context.Context, c Conn, table, cond string, args ...any) (int64, error) {
	inf, err := ftsInfoOf(ctx, c, table)
	if err != nil {
		return 0, err
	}
	if inf.content != "" {
		return 0, fmt.Errorf("DeleteFTS on the external-content table %s", table)
	}
	var clean []int64
	type pend struct {
		id     int64
		digest string
	}
	var nul []pend
	err = eachRow(ctx, c, `SELECT rowid, * FROM "`+table+`" WHERE `+cond, args, func(r *sql.Rows) error {
		id, vals, err := scanRow(r, len(inf.cols))
		if err != nil {
			return err
		}
		if hasNul(vals) {
			nul = append(nul, pend{id, rowDigest(vals)})
		} else {
			clean = append(clean, id)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	for _, id := range clean {
		if _, err := c.ExecContext(ctx, `DELETE FROM "`+table+`" WHERE rowid=?`, id); err != nil {
			return 0, err
		}
	}
	for _, p := range nul {
		if err := deferFTSDelete(ctx, c, table, p.id, p.digest); err != nil {
			return 0, err
		}
	}
	return int64(len(clean) + len(nul)), nil
}

// DeleteChunkFTS removes chunk id, whose chunks.text is text, from chunk_fts
// (an external-content table: the caller deletes the chunks row). For a
// text with a NUL byte the index entry is left and fts_pending makes the next
// normal open rebuild chunk_fts, which drops it.
func DeleteChunkFTS(ctx context.Context, e Execer, id int64, text string) error {
	if strings.IndexByte(text, 0) >= 0 {
		return deferFTSDelete(ctx, e, "chunk_fts", id, "")
	}
	_, err := e.ExecContext(ctx, `INSERT INTO chunk_fts(chunk_fts, rowid, text) VALUES('delete', ?, ?)`, id, text)
	return err
}

// ClearFTS deletes every row of an FTS5 table without tokenizing them (a
// DELETE would fail on rows indexed by the 1.x engine): the content is
// emptied and the index rebuilt, or for an external-content table the
// 'delete-all' command is run.
func ClearFTS(ctx context.Context, c Conn, table string) error {
	inf, err := ftsInfoOf(ctx, c, table)
	if err != nil {
		return err
	}
	if inf.content != "" {
		if err := FTSCommand(ctx, c, table, "delete-all"); err != nil {
			return err
		}
	} else {
		if _, err := c.ExecContext(ctx, `DELETE FROM "`+table+`_content"`); err != nil {
			return err
		}
		if err := FTSCommand(ctx, c, table, "rebuild"); err != nil {
			return err
		}
	}
	_, err = c.ExecContext(ctx, `DELETE FROM fts_pending WHERE tbl=?`, table)
	return err
}

// rebuildFTSTable applies the pending deletes of table, replaces the NUL
// bytes of its content and rebuilds it, inside the caller's transaction.
func rebuildFTSTable(ctx context.Context, c Conn, table string) error {
	inf, err := ftsInfoOf(ctx, c, table)
	if err != nil {
		return err
	}
	src, key := `"`+table+`_content"`, "id"
	cols := make([]string, len(inf.cols))
	if inf.content != "" {
		src, key = `"`+inf.content+`"`, `"`+inf.contentRowid+`"`
		for i, n := range inf.cols {
			cols[i] = `"` + n + `"`
		}
	} else {
		for i := range inf.cols {
			cols[i] = fmt.Sprintf("c%d", i)
		}
		type pend struct {
			id     int64
			digest string
		}
		var ps []pend
		if err := eachRow(ctx, c, `SELECT rid, digest FROM fts_pending WHERE tbl=?`, []any{table}, func(r *sql.Rows) error {
			var p pend
			if err := r.Scan(&p.id, &p.digest); err != nil {
				return err
			}
			ps = append(ps, p)
			return nil
		}); err != nil {
			return err
		}
		for _, p := range ps {
			var cur string
			if err := eachRow(ctx, c, `SELECT id, `+strings.Join(cols, ", ")+` FROM `+src+` WHERE id=?`, []any{p.id}, func(r *sql.Rows) error {
				_, vals, err := scanRow(r, len(cols))
				cur = rowDigest(vals)
				return err
			}); err != nil {
				return err
			}
			// A row changed since (deleted by an older build, its rowid reused)
			// is not the one to delete.
			if cur == p.digest {
				if _, err := c.ExecContext(ctx, `DELETE FROM `+src+` WHERE id=?`, p.id); err != nil {
					return err
				}
			}
		}
	}
	for _, col := range cols {
		type fix struct {
			id   int64
			text string
		}
		var fs []fix
		if err := eachRow(ctx, c, `SELECT `+key+`, `+col+` FROM `+src+` WHERE typeof(`+col+`)='text' AND instr(`+col+`, char(0)) > 0`, nil, func(r *sql.Rows) error {
			var f fix
			if err := r.Scan(&f.id, &f.text); err != nil {
				return err
			}
			fs = append(fs, f)
			return nil
		}); err != nil {
			return err
		}
		for _, f := range fs {
			if _, err := c.ExecContext(ctx, `UPDATE `+src+` SET `+col+`=? WHERE `+key+`=?`, FTSText(f.text), f.id); err != nil {
				return err
			}
		}
	}
	if err := FTSCommand(ctx, c, table, "rebuild"); err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, `DELETE FROM fts_pending WHERE tbl=?`, table)
	return err
}

// RebuildFTS applies the pending deletes, replaces the NUL bytes of the
// indexed text and rebuilds every FTS5 table, then sets FTSRebuiltKey, all
// inside the caller's write transaction (repair uses it).
func RebuildFTS(ctx context.Context, c Conn) error {
	tables, err := FTSTables(ctx, c)
	if err != nil {
		return err
	}
	for _, t := range tables {
		if err := rebuildFTSTable(ctx, c, t); err != nil {
			return err
		}
	}
	return markFTSRebuilt(ctx, c)
}

func markFTSRebuilt(ctx context.Context, e Execer) error {
	_, err := e.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key, value) VALUES(?, ?)`, FTSRebuiltKey, time.Now().UTC().Format(time.RFC3339))
	return err
}

// ftsRebuildNeeded reports whether the archive is not marked, or has pending
// deletes.
func ftsRebuildNeeded(ctx context.Context, q Querier) (bool, error) {
	var marked, pending int
	err := eachRow(ctx, q, `SELECT (SELECT count(*) FROM meta WHERE key=?), (SELECT count(*) FROM (SELECT 1 FROM fts_pending LIMIT 1))`, []any{FTSRebuiltKey}, func(r *sql.Rows) error {
		return r.Scan(&marked, &pending)
	})
	return err == nil && (marked == 0 || pending > 0), err
}

// BeforeFTSRebuildCommit is a test seam: when set, the FTS rebuild calls it
// before committing each table and rolls back on an error.
var BeforeFTSRebuildCommit func() error

// ftsRebuildRetry is how long a failed FTS rebuild waits before an open tries
// again.
var ftsRebuildRetry = time.Hour

// ftsRebuildRuns counts rebuilds started by opens, and ftsRebuildTables
// holds how many tables the last one rebuilt (for tests).
var ftsRebuildRuns, ftsRebuildTables atomic.Int64

// FTSRebuildLockPath is the lock held by the process rebuilding the FTS5
// tables of the archive at path.
func FTSRebuildLockPath(path string) string { return paths.SidecarBase(path) + ".ftsrebuild.lock" }

// FTSRebuildFailedPath records the last failed FTS rebuild of the archive at
// path (time and error); its age gates the next attempt.
func FTSRebuildFailedPath(path string) string { return paths.SidecarBase(path) + ".ftsrebuild-failed" }

// ensureFTSRebuilt marks a new archive, or rebuilds the FTS5 tables of an
// existing one once (see the top of this file), without ever failing the
// open. It follows convertLegacyVec: skipped by deferred (hook) opens, one
// process at a time (an open that finds the lock taken goes on), a failure
// is recorded next to the archive and not retried for ftsRebuildRetry, and
// the WAL is truncated afterwards. Each table is rebuilt in its own IMMEDIATE
// transaction so other writers wait for one table at most.
func ensureFTSRebuilt(db *sql.DB, o Opts, isNew bool) error {
	ctx := context.Background()
	if isNew {
		_, err := db.Exec(`INSERT OR IGNORE INTO meta(key, value) VALUES(?, ?)`, FTSRebuiltKey, time.Now().UTC().Format(time.RFC3339))
		return err
	}
	if o.DeferFTSRebuild {
		return nil
	}
	if need, err := ftsRebuildNeeded(ctx, db); err != nil || !need {
		return err
	}
	if o.path != "" {
		if fi, err := os.Stat(FTSRebuildFailedPath(o.path)); err == nil && time.Since(fi.ModTime()) < ftsRebuildRetry {
			return nil
		}
		lk, err := filelock.Try(FTSRebuildLockPath(o.path))
		if err != nil {
			return nil // another process is rebuilding
		}
		defer lk.Release()
	}
	start := time.Now()
	n, err := rebuildAllFTS(ctx, db)
	if err != nil {
		retry := ""
		if o.path != "" {
			msg := fmt.Sprintf("%s %v\n", time.Now().UTC().Format(time.RFC3339), err)
			os.WriteFile(FTSRebuildFailedPath(o.path), []byte(msg), 0o600)
			retry = fmt.Sprintf("; it is tried again after %s, or sooner once %s is removed (or run `session-index repair`)", ftsRebuildRetry, FTSRebuildFailedPath(o.path))
		}
		fmt.Fprintf(os.Stderr, "session-index: could not rebuild the full-text indexes after the upgrade: %v. Archiving and search go on%s\n", err, retry)
		return nil
	}
	if n == 0 || o.path == "" {
		return nil
	}
	fmt.Fprintf(os.Stderr, "session-index: rebuilt %d full-text indexes for this SQLite version in %s (NUL bytes in the indexed text replaced by spaces; archived records unchanged)\n", n, time.Since(start).Round(time.Millisecond))
	os.Remove(FTSRebuildFailedPath(o.path))
	if conn, err := db.Conn(ctx); err == nil {
		conn.ExecContext(ctx, `PRAGMA busy_timeout=2000`)
		conn.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
		conn.ExecContext(ctx, `PRAGMA busy_timeout=30000`)
		conn.Close()
	}
	return nil
}

// rebuildAllFTS rebuilds every FTS5 table (once marked, only those with
// pending deletes), one IMMEDIATE transaction each, then sets the mark; it returns how many tables it rebuilt (0 when another
// process finished first).
func rebuildAllFTS(ctx context.Context, db *sql.DB) (int, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	inTx := func(fn func() error) error {
		if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
			return err
		}
		if err := fn(); err != nil {
			conn.ExecContext(ctx, `ROLLBACK`)
			return err
		}
		if BeforeFTSRebuildCommit != nil {
			if err := BeforeFTSRebuildCommit(); err != nil {
				conn.ExecContext(ctx, `ROLLBACK`)
				return err
			}
		}
		_, err := conn.ExecContext(ctx, `COMMIT`)
		if err != nil {
			conn.ExecContext(ctx, `ROLLBACK`)
		}
		return err
	}
	// Another process may have rebuilt while this one waited for the lock.
	if need, err := ftsRebuildNeeded(ctx, conn); err != nil || !need {
		return 0, err
	}
	ftsRebuildRuns.Add(1)
	tables, err := FTSTables(ctx, conn)
	if err != nil {
		return 0, err
	}
	// Once marked, only the tables with pending deletes need a rebuild.
	var marked int
	if err := eachRow(ctx, conn, `SELECT count(*) FROM meta WHERE key=?`, []any{FTSRebuiltKey}, func(r *sql.Rows) error { return r.Scan(&marked) }); err != nil {
		return 0, err
	}
	if marked > 0 {
		pending := map[string]bool{}
		if err := eachRow(ctx, conn, `SELECT DISTINCT tbl FROM fts_pending`, nil, func(r *sql.Rows) error {
			var t string
			err := r.Scan(&t)
			pending[t] = true
			return err
		}); err != nil {
			return 0, err
		}
		var only []string
		for _, t := range tables {
			if pending[t] {
				only = append(only, t)
			}
		}
		tables = only
	}
	ftsRebuildTables.Store(int64(len(tables)))
	if marked > 0 {
		if _, err := conn.ExecContext(ctx, `DELETE FROM fts_pending WHERE tbl NOT IN (SELECT name FROM sqlite_master WHERE type='table')`); err != nil {
			return 0, err
		}
	}
	for _, t := range tables {
		if err := inTx(func() error { return rebuildFTSTable(ctx, conn, t) }); err != nil {
			return 0, err
		}
	}
	return len(tables), inTx(func() error { return markFTSRebuilt(ctx, conn) })
}
