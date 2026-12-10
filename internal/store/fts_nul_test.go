package store

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/filelock"
)

// testdata/legacy-fts-nul.db.gz is a plaintext archive written by the v1.1.0
// build (driver v0.21.3) with testdata/mkftsnul: one transcript ingested by
// that build whose user messages (chunks, chunk_fts) and tool results
// (tool_fts) contain a NUL byte, plus asset_fts and file_fts rows with a NUL,
// and one row without a NUL in each table. That engine's trigram tokenizer
// stopped at the first NUL; this one indexes the whole text, so every FTS5
// table of the fixture fails integrity-check here until it is rebuilt.
func legacyFTSArchive(t *testing.T) string {
	t.Helper()
	t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(t.TempDir(), "keys"))
	f, err := os.Open(filepath.Join("testdata", "legacy-fts-nul.db.gz"))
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

var legacyFTS = []string{"asset_fts", "chunk_fts", "file_fts", "tool_fts"}

// ftsIntegrity runs integrity-check with rank 1, which also compares an
// external-content table (chunk_fts) with its content.
func ftsIntegrity(db Execer, table string) error {
	_, err := db.ExecContext(context.Background(), `INSERT INTO "`+table+`"("`+table+`", rank) VALUES('integrity-check', 1)`)
	return err
}

func ftsRebuilt(t *testing.T, st *Store) bool {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM meta WHERE key=?`, FTSRebuiltKey).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func countQ(t *testing.T, st *Store, q string, args ...any) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func deferredOpen(t *testing.T, path string) *Store {
	t.Helper()
	st, err := OpenWith(path, Opts{DeferVecConvert: true, DeferFTSRebuild: true})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// The fixture fails integrity-check under this engine; a deferred (hook) open
// leaves it so; the first normal open rebuilds every FTS5 table once over
// NUL-free text, records that in meta, and keeps every row; later opens do
// not rebuild again.
func TestLegacyFTSNulRebuiltOnce(t *testing.T) {
	path := legacyFTSArchive(t)
	st := deferredOpen(t, path)
	for _, tbl := range legacyFTS {
		if err := ftsIntegrity(st.DB(), tbl); err == nil {
			t.Fatalf("%s passes integrity-check before the rebuild: the fixture does not reproduce the bug", tbl)
		}
	}
	if ftsRebuilt(t, st) {
		t.Fatal("deferred open marked the archive rebuilt")
	}
	rows := map[string]int{}
	for _, tbl := range legacyFTS {
		rows[tbl] = countQ(t, st, `SELECT count(*) FROM `+tbl)
	}
	st.Close()

	before := ftsRebuildRuns.Load()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if ftsRebuildRuns.Load() != before+1 {
		t.Fatalf("rebuild ran %d times on the first normal open", ftsRebuildRuns.Load()-before)
	}
	if !ftsRebuilt(t, st) {
		t.Fatal("meta not marked after the rebuild")
	}
	for _, tbl := range legacyFTS {
		if err := ftsIntegrity(st.DB(), tbl); err != nil {
			t.Errorf("%s after the rebuild: %v", tbl, err)
		}
		if n := countQ(t, st, `SELECT count(*) FROM `+tbl); n != rows[tbl] {
			t.Errorf("%s has %d rows after the rebuild, had %d", tbl, n, rows[tbl])
		}
	}
	if n := countQ(t, st, `SELECT count(*) FROM tool_fts_content WHERE instr(c0, char(0)) > 0`) + countQ(t, st, `SELECT count(*) FROM chunks WHERE instr(text, char(0)) > 0`); n != 0 {
		t.Errorf("%d indexed texts still hold a NUL", n)
	}
	// The text after the NUL, which the old engine never indexed, is found now;
	// the archived record is untouched.
	if n := countQ(t, st, `SELECT count(*) FROM tool_fts WHERE tool_fts MATCH 'zebrahidden3'`); n != 1 {
		t.Errorf("tool_fts finds the text after the NUL %d times, want 1", n)
	}
	if n := countQ(t, st, `SELECT count(*) FROM chunk_fts WHERE chunk_fts MATCH 'hiddenword2'`); n != 1 {
		t.Errorf("chunk_fts finds the text after the NUL %d times, want 1", n)
	}
	st.Close()

	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if ftsRebuildRuns.Load() != before+1 {
		t.Fatal("a second open rebuilt again")
	}
}

// A new archive needs no rebuild and is marked at creation.
func TestNewArchiveMarkedFTSRebuilt(t *testing.T) {
	t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(t.TempDir(), "keys"))
	before := ftsRebuildRuns.Load()
	st, err := Open(filepath.Join(t.TempDir(), "new.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if !ftsRebuilt(t, st) {
		t.Fatal("new archive not marked")
	}
	if ftsRebuildRuns.Load() != before {
		t.Fatal("new archive was rebuilt")
	}
}

// Before the rebuild a delete of a row the old engine indexed would fail
// ("database disk image is malformed") or damage the index. DeleteFTS and
// DeleteChunkFTS delete rows without a NUL and leave rows with one for the
// rebuild, which removes them afterwards.
func TestDeleteBeforeRebuildIsDeferred(t *testing.T) {
	path := legacyFTSArchive(t)
	st := deferredOpen(t, path)
	ctx := context.Background()
	db := st.DB()
	tools := countQ(t, st, `SELECT count(*) FROM tool_fts`)
	n, err := DeleteFTS(ctx, db, "tool_fts", `record_id IS NOT NULL`)
	if err != nil {
		t.Fatalf("delete of old-engine rows: %v", err)
	}
	if n != int64(tools) || countQ(t, st, `SELECT count(*) FROM tool_fts`) != tools-1 {
		t.Fatalf("matched %d rows (%d left of %d), want all matched and only the row without a NUL deleted now", n, countQ(t, st, `SELECT count(*) FROM tool_fts`), tools)
	}
	if _, err := DeleteFTS(ctx, db, "asset_fts", `asset_id IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := DeleteFTS(ctx, db, "file_fts", `change_id IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT id, text FROM chunks`)
	if err != nil {
		t.Fatal(err)
	}
	type ch struct {
		id   int64
		text string
	}
	var cs []ch
	for rows.Next() {
		var c ch
		rows.Scan(&c.id, &c.text)
		cs = append(cs, c)
	}
	rows.Close()
	for _, c := range cs {
		if err := DeleteChunkFTS(ctx, db, c.id, c.text); err != nil {
			t.Fatalf("chunk %d: %v", c.id, err)
		}
		if _, err := DeleteVecs(ctx, db, `rowid=?`, c.id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`DELETE FROM chunks`); err != nil {
		t.Fatal(err)
	}
	if countQ(t, st, `SELECT count(*) FROM fts_pending`) == 0 {
		t.Fatal("nothing left for the rebuild")
	}
	st.Close()

	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, tbl := range legacyFTS {
		if err := ftsIntegrity(st.DB(), tbl); err != nil {
			t.Errorf("%s: %v", tbl, err)
		}
		if n := countQ(t, st, `SELECT count(*) FROM `+tbl); n != 0 {
			t.Errorf("%s keeps %d deleted rows after the rebuild", tbl, n)
		}
	}
	if n := countQ(t, st, `SELECT count(*) FROM chunk_fts WHERE chunk_fts MATCH 'alphaword'`); n != 0 {
		t.Errorf("chunk_fts still matches %d deleted chunks", n)
	}
	if n := countQ(t, st, `SELECT count(*) FROM fts_pending`); n != 0 {
		t.Errorf("%d pending deletes left", n)
	}
}

// After the rebuild, a row with a NUL can only come from an older build (1.x,
// or 2.0.0 on another machine) writing to a shared archive; which engine
// indexed it is unknown, so its delete is deferred too and re-arms the
// rebuild for the next normal open.
func TestNulRowAfterRebuildRearms(t *testing.T) {
	path := legacyFTSArchive(t)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// A 1.x writer would index only "older build"; insert the content row
	// through the shadow table and the index entry for the prefix, which is
	// what the old engine stores.
	if _, err := st.DB().Exec(`INSERT INTO tool_fts(rowid, text, record_id) VALUES(9000, 'older build', 77)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE tool_fts_content SET c0 = CAST(? AS TEXT) WHERE id = 9000`, []byte("older build\x00tail")); err != nil {
		t.Fatal(err)
	}
	n, err := DeleteFTS(ctx, st.DB(), "tool_fts", `record_id = 77`)
	if err != nil || n != 1 || countQ(t, st, `SELECT count(*) FROM fts_pending`) != 1 {
		t.Fatalf("delete: %d, %v", n, err)
	}
	st.Close()
	before := ftsRebuildRuns.Load()
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if ftsRebuildRuns.Load() != before+1 {
		t.Fatal("pending delete did not trigger a rebuild")
	}
	if ftsRebuildTables.Load() != 1 {
		t.Fatal("re-armed rebuild did not rebuild only tool_fts")
	}
	if n := countQ(t, st, `SELECT count(*) FROM tool_fts WHERE record_id = 77`); n != 0 {
		t.Fatalf("row kept: %d", n)
	}
	if err := ftsIntegrity(st.DB(), "tool_fts"); err != nil {
		t.Fatal(err)
	}
}

// A pending delete whose row changed in the meantime (deleted by an older
// build, rowid taken by a new row) leaves the new row alone.
func TestPendingDeleteChecksContent(t *testing.T) {
	path := legacyFTSArchive(t)
	st := deferredOpen(t, path)
	ctx := context.Background()
	var rid int64
	if err := st.DB().QueryRow(`SELECT rowid FROM tool_fts WHERE instr(text, char(0)) > 0 LIMIT 1`).Scan(&rid); err != nil {
		t.Fatal(err)
	}
	if _, err := DeleteFTS(ctx, st.DB(), "tool_fts", `rowid = ?`, rid); err != nil {
		t.Fatal(err)
	}
	// What an older build would do: delete it and reuse the rowid.
	if _, err := st.DB().Exec(`UPDATE tool_fts_content SET c0 = 'replacement row' WHERE id = ?`, rid); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if n := countQ(t, st, `SELECT count(*) FROM tool_fts WHERE rowid = ?`, rid); n != 1 {
		t.Fatal("the pending delete removed a row whose content had changed")
	}
}

// A failed rebuild leaves the archive as it was and the open working, is
// recorded and not retried before ftsRebuildRetry; removing the record lets
// the next open try again.
func TestFTSRebuildFailureKeepsArchiving(t *testing.T) {
	path := legacyFTSArchive(t)
	BeforeFTSRebuildCommit = func() error { return errors.New("injected") }
	t.Cleanup(func() { BeforeFTSRebuildCommit = nil })
	st, err := OpenWith(path, Opts{DeferVecConvert: true})
	if err != nil {
		t.Fatalf("open after a failed rebuild: %v", err)
	}
	if ftsRebuilt(t, st) {
		t.Fatal("marked after a failure")
	}
	if _, err := os.Stat(FTSRebuildFailedPath(path)); err != nil {
		t.Fatalf("failure not recorded: %v", err)
	}
	if _, err := st.DB().Exec(`INSERT INTO meta(key, value) VALUES('still', 'writable')`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	BeforeFTSRebuildCommit = nil
	before := ftsRebuildRuns.Load()
	st, err = OpenWith(path, Opts{DeferVecConvert: true})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if ftsRebuildRuns.Load() != before {
		t.Fatal("retried before ftsRebuildRetry")
	}
	os.Remove(FTSRebuildFailedPath(path))
	st, err = OpenWith(path, Opts{DeferVecConvert: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if !ftsRebuilt(t, st) {
		t.Fatal("not rebuilt once the record was removed")
	}
	if _, err := os.Stat(FTSRebuildFailedPath(path)); !os.IsNotExist(err) {
		t.Fatal("failure record kept after success")
	}
}

// While another process rebuilds, an open does not wait for it.
func TestFTSRebuildOneProcessAtATime(t *testing.T) {
	path := legacyFTSArchive(t)
	lk, err := filelock.Try(FTSRebuildLockPath(path))
	if err != nil {
		t.Fatal(err)
	}
	st, err := OpenWith(path, Opts{DeferVecConvert: true})
	if err != nil {
		t.Fatal(err)
	}
	if ftsRebuilt(t, st) {
		t.Fatal("rebuilt while the lock was held elsewhere")
	}
	st.Close()
	lk.Release()
	st, err = OpenWith(path, Opts{DeferVecConvert: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if !ftsRebuilt(t, st) {
		t.Fatal("not rebuilt after the lock was released")
	}
}

// ClearFTS empties a table without tokenizing its rows (a DELETE would fail on
// rows the old engine indexed).
func TestClearFTSOnStaleIndex(t *testing.T) {
	st := deferredOpen(t, legacyFTSArchive(t))
	defer st.Close()
	for _, tbl := range []string{"tool_fts", "file_fts", "asset_fts"} {
		if err := ClearFTS(context.Background(), st.DB(), tbl); err != nil {
			t.Fatalf("%s: %v", tbl, err)
		}
		if n := countQ(t, st, `SELECT count(*) FROM `+tbl); n != 0 {
			t.Fatalf("%s: %d rows", tbl, n)
		}
		if err := ftsIntegrity(st.DB(), tbl); err != nil {
			t.Fatalf("%s: %v", tbl, err)
		}
	}
}

func TestFTSText(t *testing.T) {
	if got := FTSText("a\x00b\x00\x00c"); got != "a b  c" {
		t.Fatalf("%q", got)
	}
	if s := "plain"; FTSText(s) != s {
		t.Fatal("changed a plain string")
	}
}

// TestFTSRebuildTiming times the rebuild of a synthetic tool_fts of
// SI_FTS_TIMING_ROWS rows (default 130000) of ~2 KB each. Opt-in: set
// SI_FTS_TIMING=1.
func TestFTSRebuildTiming(t *testing.T) {
	if os.Getenv("SI_FTS_TIMING") == "" {
		t.Skip("set SI_FTS_TIMING=1")
	}
	rows := 130000
	if v := os.Getenv("SI_FTS_TIMING_ROWS"); v != "" {
		fmt.Sscan(v, &rows)
	}
	t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(t.TempDir(), "keys"))
	path := filepath.Join(t.TempDir(), "big.sqlite")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	words := strings.Fields("alpha beta gamma delta error warning panic stack trace file path config session archive summary output tool result")
	tx, _ := st.DB().Begin()
	stmt, _ := tx.Prepare(`INSERT INTO tool_fts(text, record_id) VALUES(?, ?)`)
	var sb strings.Builder
	for i := 0; i < rows; i++ {
		sb.Reset()
		for j := 0; sb.Len() < 2000; j++ {
			fmt.Fprintf(&sb, "%s%d ", words[(i*7+j*13)%len(words)], (i*31+j)%997)
		}
		if i%100 == 0 {
			sb.WriteString("\x00tail")
		}
		if _, err := stmt.Exec(sb.String(), i); err != nil {
			t.Fatal(err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM meta WHERE key=?`, FTSRebuiltKey); err != nil {
		t.Fatal(err)
	}
	st.Checkpoint()
	st.Close()
	fi, _ := os.Stat(path)
	start := time.Now()
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	t.Logf("open with the rebuild of %d tool_fts rows (archive %d MB): %s", rows, fi.Size()>>20, time.Since(start))
	if !ftsRebuilt(t, st) {
		t.Fatal("not rebuilt")
	}
}
