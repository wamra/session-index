package store

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// testdata/legacy-vec0.db.gz is a plaintext archive written by the
// previous build (sqlite-vec v0.1.6 vec0 chunk_vec, 4 dims): 1,100 rows
// inserted, every 7th deleted, 20 of those re-inserted, spread over two vec0
// chunks, with TEXT metadata above and below the 12-byte inline limit. The
// digest below was computed by that build through the vec0 module:
// sha256 over "rowid sha256(embedding) session_id project kind role ts\n",
// in rowid order.
const (
	legacyRows   = 963
	legacyDigest = "44655bd5223647ff5cdf223b197906d4bb72ac27aab6a27deb0dedc9c447d47e"
)

func legacyArchive(t *testing.T) string {
	t.Helper()
	t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(t.TempDir(), "keys"))
	f, err := os.Open(filepath.Join("testdata", "legacy-vec0.db.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "archive.sqlite")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, zr); err != nil {
		t.Fatal(err)
	}
	out.Close()
	return path
}

func vecRowsDigest(t *testing.T, q Querier, f VecFilter) (int, string) {
	t.Helper()
	var lines []string
	f.Meta = true
	err := ScanVectors(context.Background(), q, f, func(r *VecRow) error {
		s := sha256.Sum256(r.Embedding)
		lines = append(lines, fmt.Sprintf("%020d %d %s %s %s %s %s %d\n", r.ID, r.ID, hex.EncodeToString(s[:]), r.SessionID, r.Project, r.Kind, r.Role, r.TS))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l[21:]))
	}
	return len(lines), hex.EncodeToString(h.Sum(nil))
}

func TestLegacyVec0ReadOnlyReadsShadowTables(t *testing.T) {
	path := legacyArchive(t)
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if l, err := ChunkVecLayout(context.Background(), ro.DB()); err != nil || l != VecLegacy {
		t.Fatalf("layout %v %v", l, err)
	}
	n, d := vecRowsDigest(t, ro.DB(), VecFilter{})
	if n != legacyRows || d != legacyDigest {
		t.Fatalf("read %d rows digest %s, want %d %s", n, d, legacyRows, legacyDigest)
	}
	// filters run on the decoded metadata, as vec0 ran them
	var got int
	ScanVectors(context.Background(), ro.DB(), VecFilter{Project: "a-very-long-project-name-over-12", Kind: "main"}, func(r *VecRow) error {
		if r.Project != "a-very-long-project-name-over-12" || r.Kind != "main" {
			t.Fatalf("filter let through %+v", r)
		}
		got++
		return nil
	})
	if got == 0 {
		t.Fatal("filter matched nothing")
	}
	// direct SQL on the vec0 table names the conversion instead of a missing module
	if _, err := ro.DB().Exec(`SELECT count(*) FROM chunk_vec`); err == nil || !strings.Contains(err.Error(), "convert") {
		t.Fatalf("err = %v", err)
	}
}

func TestLegacyVec0ConvertedOnWritableOpen(t *testing.T) {
	path := legacyArchive(t)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if l, _ := ChunkVecLayout(ctx, st.DB()); l != VecTable {
		t.Fatalf("layout %v after a writable open", l)
	}
	n, d := vecRowsDigest(t, st.DB(), VecFilter{})
	if n != legacyRows || d != legacyDigest {
		t.Fatalf("converted %d rows digest %s, want %d %s", n, d, legacyRows, legacyDigest)
	}
	var shadows int
	st.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name LIKE 'chunk\_vec\_%' ESCAPE '\'`).Scan(&shadows)
	if shadows != 0 {
		t.Fatalf("%d vec0 shadow tables left", shadows)
	}
	if dims, _ := VecDims(st.DB()); dims != 4 {
		t.Fatalf("vec_dims %d", dims)
	}
	var ic string
	if err := st.DB().QueryRow(`PRAGMA integrity_check`).Scan(&ic); err != nil || ic != "ok" {
		t.Fatalf("integrity %q %v", ic, err)
	}
	// the existing statements keep working on the plain table
	if _, err := st.DB().Exec(`DELETE FROM chunk_vec WHERE rowid=?`, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO chunk_vec(rowid, embedding, session_id, project, kind, role, ts) VALUES (?,?,?,?,?,?,?)`, 1, make([]byte, 16), "s", "p", "main", "user", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO chunk_vec(rowid, embedding) VALUES (?,?)`, 99999, make([]byte, 20)); err == nil {
		t.Fatal("a 5-dim vector was accepted by a 4-dim table")
	}
	st.Close()
	// a second open finds nothing to convert
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if n, _ := vecRowsDigest(t, st.DB(), VecFilter{}); n != legacyRows {
		t.Fatalf("rows %d after reopen", n)
	}
}

// A failed copy check must leave the vec0 table as it was, and must not
// block the open (archiving goes on); ResetChunkVec (rebuild-derived) then
// replaces the unreadable vec0 table with an empty plain one.
func TestLegacyVec0ConversionRollsBackOnBadShadowData(t *testing.T) {
	path := legacyArchive(t)
	db, err := openDB(path, map[string][]string{"_pragma": {"busy_timeout(2000)"}})
	if err != nil {
		t.Fatal(err)
	}
	// point one live row at a slot whose validity bit is clear
	if _, err := db.Exec(`UPDATE chunk_vec_rowids SET chunk_offset = 6 WHERE rowid = 8`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open failed on an inconsistent vec0 table: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	if l, _ := ChunkVecLayout(ctx, st.DB()); l != VecLegacy {
		t.Fatalf("layout %v after a failed conversion", l)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM chunk_vec_rowids`).Scan(&n); err != nil || n != legacyRows {
		t.Fatalf("rowids %d %v", n, err)
	}
	conn, err := st.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	if err := ResetChunkVec(ctx, conn, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		t.Fatal(err)
	}
	if l, _ := ChunkVecLayout(ctx, st.DB()); l != VecTable {
		t.Fatalf("layout %v after reset", l)
	}
	var left int
	st.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name LIKE 'chunk\_vec\_%' ESCAPE '\'`).Scan(&left)
	if left != 0 {
		t.Fatalf("%d shadow tables left", left)
	}
	if _, err := st.DB().Exec(`INSERT INTO chunk_vec(rowid, embedding) VALUES (1, ?)`, make([]byte, 16)); err != nil {
		t.Fatalf("reset table keeps the archive's 4 dims: %v", err)
	}
}

// With DeferVecConvert (the hook path, which has a time limit) the open
// leaves the vec0 table for a later open.
func TestLegacyVec0ConversionDeferred(t *testing.T) {
	path := legacyArchive(t)
	st, err := OpenWith(path, Opts{DeferVecConvert: true})
	if err != nil {
		t.Fatal(err)
	}
	if l, _ := ChunkVecLayout(context.Background(), st.DB()); l != VecLegacy {
		t.Fatalf("layout %v", l)
	}
	if n, d := vecRowsDigest(t, st.DB(), VecFilter{}); n != legacyRows || d != legacyDigest {
		t.Fatalf("%d rows digest %s", n, d)
	}
	st.Close()
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if l, _ := ChunkVecLayout(context.Background(), st.DB()); l != VecTable {
		t.Fatalf("layout %v after a normal open", l)
	}
}

// Encrypting, and publishing a snapshot of, an archive that still has the
// vec0 table must work without the vec0 module and keep every vector.
func TestLegacyVec0ArchiveEncryptsAndSnapshots(t *testing.T) {
	path := legacyArchive(t)
	_, key := newKey(t, path)
	if _, err := Encrypt(context.Background(), path, key, fast); err != nil {
		t.Fatal(err)
	}
	if s, _ := Sniff(path); s != FileOpaque {
		t.Fatal("not encrypted")
	}
	dst := filepath.Join(t.TempDir(), "replica.sqlite")
	if _, err := Snapshot(context.Background(), path, dst, SnapshotOpts{}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, dst} {
		ro, err := OpenReadOnly(p)
		if err != nil {
			t.Fatal(err)
		}
		if l, _ := ChunkVecLayout(context.Background(), ro.DB()); l != VecLegacy {
			t.Fatalf("%s: layout %v", p, l)
		}
		n, d := vecRowsDigest(t, ro.DB(), VecFilter{})
		ro.Close()
		if n != legacyRows || d != legacyDigest {
			t.Fatalf("%s: %d rows digest %s", p, n, d)
		}
	}
}

// Outside the conversion the vec0 table can be connected (integrity_check)
// but not queried, and no new vec0 table can be created.
func TestLegacyVec0StubRefusesQueries(t *testing.T) {
	path := legacyArchive(t)
	db, err := openDB(path, map[string][]string{"_pragma": {"busy_timeout(2000)"}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var ic string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&ic); err != nil || ic != "ok" {
		t.Fatalf("integrity %q %v", ic, err)
	}
	for _, q := range []string{`DELETE FROM chunk_vec`, `SELECT rowid FROM chunk_vec LIMIT 1`,
		`CREATE VIRTUAL TABLE v2 USING vec0(embedding float[4])`} {
		if _, err := db.Exec(q); err == nil {
			t.Fatalf("%s succeeded", q)
		}
	}
	// the connection stays usable after the refusals
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM chunk_vec_rowids`).Scan(&n); err != nil || n != legacyRows {
		t.Fatalf("rowids %d %v", n, err)
	}
	if _, err := db.Exec(`SELECT rowid FROM chunk_vec LIMIT 1`); err == nil || !strings.Contains(err.Error(), "convert") {
		t.Fatalf("second query: %v", err)
	}
}

// Several writers opening an unconverted archive at once: one converts, the
// others wait for its transaction and find nothing left to do.
func TestLegacyVec0ConcurrentOpens(t *testing.T) {
	path := legacyArchive(t)
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() {
			st, err := Open(path)
			if err == nil {
				err = st.Close()
			}
			errs <- err
		}()
	}
	for i := 0; i < 4; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if l, _ := ChunkVecLayout(context.Background(), ro.DB()); l != VecTable {
		t.Fatalf("layout %v", l)
	}
	if n, d := vecRowsDigest(t, ro.DB(), VecFilter{}); n != legacyRows || d != legacyDigest {
		t.Fatalf("%d rows digest %s", n, d)
	}
}
