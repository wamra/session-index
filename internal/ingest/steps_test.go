package ingest

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/zst"
)

// Reusable steps for the tests of this package. A test reads as given (an
// archive, a transcript, a fault), when (an ingest or a maintenance pass
// runs), then (the stored rows). The archive of every test is the one setup
// opens in a temp folder.

// Session shapes: where a transcript sits under the projects root decides
// its kind (see paths.Classify).
const (
	shapeMain     = paths.KindMain
	shapeSubagent = paths.KindSubagent
	shapeWorkflow = paths.KindWorkflow
)

// transcriptPath is the path of a transcript of session sid of the given
// shape under root, and the agent id that location gives it.
func transcriptPath(root, shape string) (path, agentID string) {
	switch shape {
	case shapeSubagent:
		return filepath.Join(root, "proj", sid, "subagents", "agent-x.jsonl"), "agent-x"
	case shapeWorkflow:
		return filepath.Join(root, "proj", sid, "workflows", "wf_1", "agent-w.jsonl"), "agent-w"
	}
	return mainPath(root), ""
}

// givenTranscript writes path with the given lines (each already ends in a
// newline), replacing what was there.
func givenTranscript(t *testing.T, path string, lines ...string) {
	t.Helper()
	write(t, path, strings.Join(lines, ""), false)
}

// givenAppended adds lines to the end of path.
func givenAppended(t *testing.T, path string, lines ...string) {
	t.Helper()
	write(t, path, strings.Join(lines, ""), true)
}

// givenProfileTree makes <profile>/projects in a temp folder and returns the
// profile folder and the projects root, so the folders next to projects/
// (plans, paste-cache, tasks, uploads, file-history) are swept too.
func givenProfileTree(t *testing.T) (profDir, root string) {
	t.Helper()
	profDir = t.TempDir()
	root = filepath.Join(profDir, "projects")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	return profDir, root
}

// givenFailingWrite makes every op ("INSERT", "UPDATE OF col" or "DELETE") on
// table fail from now on, the way a full disk or a damaged table would, and
// returns the step that lifts the fault. The message of the failure names the
// table, so a test can tell which write stopped the pass.
func givenFailingWrite(t *testing.T, st *store.Store, op, table string) (lift func()) {
	t.Helper()
	name := "fault_" + table + "_" + strings.ToLower(strings.Fields(op)[0])
	q := fmt.Sprintf(`CREATE TRIGGER %s BEFORE %s ON %s BEGIN SELECT RAISE(ABORT, 'injected fault on %s'); END`, name, op, table, table)
	if _, err := st.DB().Exec(q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return func() {
		t.Helper()
		if _, err := st.DB().Exec(`DROP TRIGGER ` + name); err != nil {
			t.Fatal(err)
		}
	}
}

// givenMissingTable takes table out of the archive, the way a damaged or
// half-restored archive lacks it, and returns the step that puts it back.
func givenMissingTable(t *testing.T, st *store.Store, table string) (lift func()) {
	t.Helper()
	if _, err := st.DB().Exec(`ALTER TABLE ` + table + ` RENAME TO ` + table + `_gone`); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := st.DB().Exec(`ALTER TABLE ` + table + `_gone RENAME TO ` + table); err != nil {
			t.Fatal(err)
		}
	}
}

// whenIngested ingests path and fails the test on an error.
func whenIngested(t *testing.T, st *store.Store, root, path string) Result {
	t.Helper()
	res, err := File(context.Background(), st, root, path, "")
	if err != nil {
		t.Fatalf("ingest %s: %v", path, err)
	}
	return res
}

// whenIngestFails ingests path, fails the test unless that is an error whose
// text holds want, and returns the error.
func whenIngestFails(t *testing.T, st *store.Store, root, path, want string) error {
	t.Helper()
	res, err := File(context.Background(), st, root, path, "")
	if err == nil {
		t.Fatalf("ingest %s succeeded (%+v), want an error holding %q", path, res, want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("ingest %s: error %q does not hold %q", path, err, want)
	}
	if res != (Result{}) {
		t.Fatalf("a failed ingest reported %+v", res)
	}
	return err
}

// whenSwept sweeps root for profile and fails the test on an error.
func whenSwept(t *testing.T, st *store.Store, root, profile string) Summary {
	t.Helper()
	sum, err := Sweep(context.Background(), st, root, profile)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return sum
}

// thenCount fails unless the one number q selects is want.
func thenCount(t *testing.T, st *store.Store, want int, q string, args ...any) {
	t.Helper()
	if got := count(t, st, q, args...); got != want {
		t.Fatalf("%d, want %d: %s %v", got, want, q, args)
	}
}

// rowsOf returns the rows q selects, each as its columns joined by "|"
// (NULL prints as <nil>).
func rowsOf(t *testing.T, st *store.Store, q string, args ...any) []string {
	t.Helper()
	rows, err := st.DB().Query(q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			parts[i] = fmt.Sprint(v)
		}
		out = append(out, strings.Join(parts, "|"))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// thenRows fails unless q selects exactly the wanted rows, in order.
func thenRows(t *testing.T, st *store.Store, want []string, q string, args ...any) {
	t.Helper()
	got := rowsOf(t, st, q, args...)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%s %v\n got %q\nwant %q", q, args, got, want)
	}
}

// derivedTables are the tables an ingest or a maintenance pass writes.
var derivedTables = []string{"files", "records", "messages", "chunks", "chunk_fts", "tool_fts", "sessions",
	"file_changes", "file_fts", "tool_outputs", "summaries", "usage", "assets", "asset_fts"}

// archiveCounts is the number of rows of every derived table, as one line.
func archiveCounts(t *testing.T, st *store.Store) string {
	t.Helper()
	var b strings.Builder
	for _, tab := range derivedTables {
		fmt.Fprintf(&b, "%s=%d ", tab, count(t, st, `SELECT count(*) FROM `+tab))
	}
	return b.String()
}

// thenLossless fails unless the live records of path, joined by newlines, are
// exactly the bytes of the file: the archive keeps every physical line.
func thenLossless(t *testing.T, st *store.Store, path string) {
	t.Helper()
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := st.DB().Query(`SELECT r.raw, r.byte_len FROM records r JOIN files f ON f.id=r.file_id
		WHERE f.path=? AND r.superseded=0 ORDER BY r.line_no`, path)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got bytes.Buffer
	for rows.Next() {
		var raw []byte
		var n int64
		if err := rows.Scan(&raw, &n); err != nil {
			t.Fatal(err)
		}
		line, err := zst.Decompress(raw)
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(line))+1 != n {
			t.Fatalf("byte_len %d for a line of %d bytes", n, len(line))
		}
		got.Write(line)
		got.WriteByte('\n')
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Fatalf("live records do not reproduce %s:\n got %q\nwant %q", path, got.Bytes(), want)
	}
}

// thenInBackoff fails unless path carries a retry time in the future and a
// failure count of want.
func thenInBackoff(t *testing.T, st *store.Store, path string, want int) {
	t.Helper()
	var retry string
	if err := st.DB().QueryRow(`SELECT COALESCE(next_retry_at,'') FROM files WHERE path=?`, path).Scan(&retry); err != nil {
		t.Fatalf("no files row for %s after a failed ingest: %v", path, err)
	}
	at, err := time.Parse(time.RFC3339, retry)
	if err != nil || !at.After(time.Now()) {
		t.Fatalf("next_retry_at %q is not a time in the future", retry)
	}
	thenRows(t, st, []string{fmt.Sprint(want)}, `SELECT value FROM meta WHERE key=?`, failKey(path))
}

// thenNotInBackoff fails if path still carries a retry time or a failure count.
func thenNotInBackoff(t *testing.T, st *store.Store, path string) {
	t.Helper()
	thenCount(t, st, 0, `SELECT count(*) FROM files WHERE path=? AND next_retry_at IS NOT NULL`, path)
	thenCount(t, st, 0, `SELECT count(*) FROM meta WHERE key=?`, failKey(path))
}
