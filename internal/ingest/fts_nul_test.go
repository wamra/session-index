package ingest

import (
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/zst"
)

// legacyFTS copies internal/store/testdata/legacy-fts-nul.db.gz (an archive
// written by v1.1.0 whose FTS rows hold NUL bytes, see the store tests).
func legacyFTS(t *testing.T) string {
	t.Helper()
	t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(t.TempDir(), "keys"))
	f, err := os.Open(filepath.Join("..", "store", "testdata", "legacy-fts-nul.db.gz"))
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

func ftsIntegrityAll(t *testing.T, st *store.Store) []string {
	t.Helper()
	var bad []string
	for _, tbl := range []string{"asset_fts", "chunk_fts", "file_fts", "tool_fts"} {
		if _, err := st.DB().Exec(`INSERT INTO ` + tbl + `(` + tbl + `, rank) VALUES('integrity-check', 1)`); err != nil {
			bad = append(bad, tbl+": "+err.Error())
		}
	}
	return bad
}

// Superseding records whose tool_fts and chunk rows the 1.x engine indexed
// with a NUL byte, before the FTS rebuild (a hook open), used to fail with
// "database disk image is malformed" (or damage the index on a larger
// archive). It succeeds, and the next normal open leaves a clean index
// without the superseded rows.
func TestSupersedeBeforeFTSRebuild(t *testing.T) {
	path := legacyFTS(t)
	ctx := context.Background()
	st, err := store.OpenWith(path, store.Opts{DeferVecConvert: true, DeferFTSRebuild: true})
	if err != nil {
		t.Fatal(err)
	}
	var fileID int64
	if err := st.DB().QueryRow(`SELECT id FROM files WHERE path LIKE '%.jsonl'`).Scan(&fileID); err != nil {
		t.Fatal(err)
	}
	if count(t, st, `SELECT count(*) FROM tool_fts`) == 0 || count(t, st, `SELECT count(*) FROM chunks WHERE instr(text, char(0)) > 0`) == 0 {
		t.Fatal("fixture has no NUL rows")
	}
	tx, err := st.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := supersede(ctx, tx, fileID); err != nil {
		tx.Rollback()
		t.Fatalf("supersede before the FTS rebuild: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	st.Close()

	st, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if bad := ftsIntegrityAll(t, st); len(bad) > 0 {
		t.Fatalf("after the rebuild: %v", bad)
	}
	for _, q := range []string{
		`SELECT count(*) FROM tool_fts`,
		`SELECT count(*) FROM chunk_fts WHERE chunk_fts MATCH 'alphaword'`,
		`SELECT count(*) FROM fts_pending`,
	} {
		if n := count(t, st, q); n != 0 {
			t.Errorf("%s = %d after the rebuild, want 0", q, n)
		}
	}
}

// Repair on a 1.x archive with NUL rows deletes orphans without failing,
// rebuilds over NUL-free text and marks the archive.
func TestRepairOnLegacyFTSNul(t *testing.T) {
	path := legacyFTS(t)
	st, err := store.OpenWith(path, store.Opts{DeferVecConvert: true, DeferFTSRebuild: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.DB().Exec(`UPDATE records SET superseded=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := Repair(context.Background(), st); err != nil {
		t.Fatalf("repair: %v", err)
	}
	if bad := ftsIntegrityAll(t, st); len(bad) > 0 {
		t.Fatalf("after repair: %v", bad)
	}
	if n := count(t, st, `SELECT count(*) FROM tool_fts`); n != 0 {
		t.Errorf("%d orphan tool_fts rows kept", n)
	}
	if n := count(t, st, `SELECT count(*) FROM meta WHERE key=?`, store.FTSRebuiltKey); n != 1 {
		t.Error("repair did not mark the archive")
	}
}

// Text with a NUL byte is indexed without it, so the 1.x engine on a shared
// archive tokenizes it the same way; the archived line keeps it.
func TestIngestIndexesTextWithoutNul(t *testing.T) {
	st, root := setup(t)
	p := mainPath(root)
	line := `{"type":"user","uuid":"u1","sessionId":"` + sid + `","timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":"visible part\u0000after the nul byte, long enough to make a chunk"}}` + "\n" +
		`{"type":"user","uuid":"r1","sessionId":"` + sid + `","timestamp":"2026-01-01T00:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"tool says\u0000zebrafish"}]}}` + "\n"
	if !strings.Contains(line, `\u0000`) {
		t.Fatal("test line has no escaped NUL")
	}
	write(t, p, line, false)
	if _, err := File(context.Background(), st, root, p, ""); err != nil {
		t.Fatal(err)
	}
	if n := count(t, st, `SELECT count(*) FROM chunks`); n == 0 {
		t.Fatal("no chunks")
	}
	if n := count(t, st, `SELECT count(*) FROM tool_fts`); n == 0 {
		t.Fatal("no tool_fts rows")
	}
	for _, q := range []string{
		`SELECT count(*) FROM chunks WHERE instr(text, char(0)) > 0`,
		`SELECT count(*) FROM tool_fts WHERE instr(text, char(0)) > 0`,
	} {
		if n := count(t, st, q); n != 0 {
			t.Errorf("%s = %d", q, n)
		}
	}
	if n := count(t, st, `SELECT count(*) FROM tool_fts WHERE tool_fts MATCH 'zebrafish'`); n != 1 {
		t.Errorf("text after the NUL found %d times", n)
	}
	var raw []byte
	if err := st.DB().QueryRow(`SELECT raw FROM records WHERE uuid='r1'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if b, err := zst.Decompress(raw); err != nil || !strings.Contains(string(b), `\u0000zebrafish`) {
		t.Fatalf("archived line changed: %q, %v", b, err)
	}
}
