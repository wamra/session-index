package ingest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/store"
)

func TestShellTargetsEdgeForms(t *testing.T) {
	for _, c := range []struct {
		name, cmd string
		want      []string
	}{
		{"quoted target with a space", `echo hi > "my file.txt"`, []string{"my file.txt"}},
		{"escaped quote inside double quotes", `echo "a \" b" > out.txt`, []string{"out.txt"}},
		{"backslash-escaped space", `echo hi > my\ file.txt`, []string{"my file.txt"}},
		{"redirect glued to the word", `echo hi>out.txt`, []string{"out.txt"}},
		{"heredoc with dash and spaces skips its body", "cat <<- EOF > out.txt\n\tbody > not-a-target.txt\n\tEOF\necho done > after.txt", []string{"out.txt", "after.txt"}},
		{"input redirect is not a write", `wc -l < in.txt`, nil},
		{"here-string is not a write", `grep x <<< "a.b" > out.txt`, []string{"out.txt"}},
		{"both streams to a file is not a plain write", `make &> build.log`, nil},
		{"stderr redirect is not a write target", `make 2> err.log`, nil},
		{"variable in the target", `echo x > $OUT/file.txt`, nil},
		{"brace expansion in an unquoted target", `echo x > {a,b}.txt`, nil},
		{"newline inside a quoted target", "echo x > \"a\nb.txt\"", nil},
		{"word without a slash or dot", `echo x > output`, nil},
		{"sudo tee", `echo x | sudo tee /etc/app.conf`, []string{"/etc/app.conf"}},
		{"variable assignment before tee", `LC_ALL=C tee out.log`, []string{"out.log"}},
		{"tee option is not a file", `tee -a out.log`, []string{"out.log"}},
		{"sed with combined flags", `sed -ni 's/a/b/p' conf.ini`, []string{"conf.ini"}},
		{"sed in place without a file", `sed -i 's/a/b/'`, nil},
		{"sed without in place", `sed 's/a/b/' conf.ini`, nil},
		{"sed with a script flag", `sed -i -e 's/a/b/' one.txt two.txt`, []string{"one.txt", "two.txt"}},
	} {
		if got := ShellTargets(c.cmd); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q -> %q, want %q", c.name, c.cmd, got, c.want)
		}
	}
}

func TestExtractFileChangesIgnoresUnusableInput(t *testing.T) {
	for _, c := range []struct{ tool, input string }{
		{"Edit", `{"old_string":"a","new_string":"b"}`},
		{"Edit", `not json`},
		{"MultiEdit", `{"edits":[{"old_string":"a","new_string":"b"}]}`},
		{"Write", `{"content":"x"}`},
		{"NotebookEdit", `{"new_source":"x"}`},
		{"Bash", `{"command":""}`},
		{"Bash", `[]`},
		{"Read", `{"file_path":"/work/x/a.txt"}`},
	} {
		if got := ExtractFileChanges(c.tool, []byte(c.input)); got != nil {
			t.Errorf("%s %s: %+v, want no change", c.tool, c.input, got)
		}
	}
	got := ExtractFileChanges("NotebookEdit", []byte(`{"notebook_path":"/work/x/n.ipynb","new_source":"print(1)"}`))
	want := []FileChange{{Tool: "NotebookEdit", FilePath: "/work/x/n.ipynb", Op: "edit", AddedChars: 8, Excerpt: "print(1)"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v, want %+v", got, want)
	}
}

func TestTruncBytesCutsOnARuneBoundary(t *testing.T) {
	for _, c := range []struct {
		s    string
		n    int
		want string
	}{
		{"abc", 5, "abc"},
		{"abc", 3, "abc"},
		{"abcdef", 2, "ab"},
		{"héllo", 2, "h"}, // the two-byte letter does not fit
		{"héllo", 3, "hé"},
		{"日本", 4, "日"},
		{"日本", 2, ""},
	} {
		if got := truncBytes(c.s, c.n); got != c.want {
			t.Errorf("truncBytes(%q, %d) = %q, want %q", c.s, c.n, got, c.want)
		}
	}
}

func TestSplitNul(t *testing.T) {
	for _, c := range []struct{ in, a, b string }{
		{"Write\x00/work/x/a.txt", "Write", "/work/x/a.txt"},
		{"no separator", "no separator", ""},
		{"\x00only", "", "only"},
	} {
		if a, b := splitNul(c.in); a != c.a || b != c.b {
			t.Errorf("splitNul(%q) = %q, %q; want %q, %q", c.in, a, b, c.a, c.b)
		}
	}
}

func TestPlanHeading(t *testing.T) {
	for _, c := range []struct{ name, text, want string }{
		{"heading first", "# Plan A\n\nbody", "# Plan A"},
		{"blank lines before the heading", "\n  \n## Steps  \nbody", "## Steps"},
		{"prose first", "Some prose\n# Later heading", ""},
		{"only blank lines", "\n\n  \n", ""},
		{"empty", "", ""},
		{"heading too long to repeat", "# " + strings.Repeat("x", maxPlanHeading), ""},
		// The limit is 200 runes, the heading mark included, counted in runes and not bytes.
		{"heading of exactly the limit", "# " + strings.Repeat("é", 198), "# " + strings.Repeat("é", 198)},
		{"heading one rune over the limit", "# " + strings.Repeat("é", 199), ""},
		{"spaces around the heading do not count", "  # " + strings.Repeat("é", 198) + "  \nbody", "# " + strings.Repeat("é", 198)},
	} {
		if got := planHeading(c.text); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestChunkTextsSkipsEmptyParagraphs(t *testing.T) {
	got := chunkTexts([]string{proseA + "\n\n\n\n" + proseB, "\n\n", "too short"})
	want := []string{proseA + "\n\n" + proseB}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q, want %q", got, want)
	}
}

func TestSetBackoffKeepsThePositiveValue(t *testing.T) {
	// backoffBase is a package variable: this test must not call t.Parallel.
	old := backoffBase
	t.Cleanup(func() { backoffBase = old })
	SetBackoff(2 * time.Second)
	if Backoff() != 2*time.Second {
		t.Fatalf("Backoff() = %v", Backoff())
	}
	for _, d := range []time.Duration{0, -time.Second} {
		SetBackoff(d)
		if Backoff() != 2*time.Second {
			t.Fatalf("SetBackoff(%v) changed the wait to %v", d, Backoff())
		}
	}
}

// The wait before a transcript is read again doubles with every failure in
// a row and never exceeds an hour.
func TestFileFailureBackoffGrows(t *testing.T) {
	// backoffBase is a package variable: this test must not call t.Parallel.
	old := backoffBase
	t.Cleanup(func() { backoffBase = old })
	backoffBase = 30 * time.Second
	st, root := setup(t)
	path := mainPath(root) // never written: every read fails
	for i, want := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute,
		16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour} {
		lo := time.Now().Add(want).Truncate(time.Second)
		_, err := File(context.Background(), st, root, path, "")
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("error %v, want file-not-found", err)
		}
		hi := time.Now().Add(want)
		thenInBackoff(t, st, path, i+1)
		var retry string
		if err := st.DB().QueryRow(`SELECT next_retry_at FROM files WHERE path=?`, path).Scan(&retry); err != nil {
			t.Fatal(err)
		}
		if at, _ := time.Parse(time.RFC3339, retry); at.Before(lo) || at.After(hi) {
			t.Fatalf("failure %d: retry at %s, want %v after the attempt", i+1, retry, want)
		}
	}
}

func TestFileRejectsAPathThatIsNoTranscript(t *testing.T) {
	st, root := setup(t)
	for _, p := range []string{
		filepath.Join(root, "proj", "notes.txt"),
		filepath.Join(root, "loose.jsonl"),
		filepath.Join(filepath.Dir(root), "elsewhere", "proj", sid+".jsonl"),
	} {
		write(t, p, userLine(1, proseA), false)
		_, err := File(context.Background(), st, root, p, "")
		if err == nil || !strings.Contains(err.Error(), "not a recognised transcript path") {
			t.Errorf("%s: error %v", p, err)
		}
	}
	// A path that is not a transcript is refused before anything is stored.
	thenCount(t, st, 0, `SELECT count(*) FROM files`)
}

// An unchanged file whose row predates the mode column gets its mode on the
// next pass, without being read again.
func TestUnchangedFileGetsItsMissingMode(t *testing.T) {
	st, root := setup(t)
	path := mainPath(root)
	givenTranscript(t, path, userLine(1, proseA))
	whenIngested(t, st, root, path)
	want := rowsOf(t, st, `SELECT mode FROM files`)
	if _, err := st.DB().Exec(`UPDATE files SET mode=NULL`); err != nil {
		t.Fatal(err)
	}
	if res := whenIngested(t, st, root, path); res != (Result{}) {
		t.Fatalf("an unchanged file was read again: %+v", res)
	}
	thenRows(t, st, want, `SELECT mode FROM files`)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	thenRows(t, st, []string{fmt.Sprint(int64(fi.Mode().Perm()))}, `SELECT mode FROM files`)
}

func TestSweepErrors(t *testing.T) {
	ctx := context.Background()
	t.Run("a root that does not exist", func(t *testing.T) {
		st, root := setup(t)
		_, err := Sweep(ctx, st, filepath.Join(root, "missing"), "")
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("error %v, want file-not-found", err)
		}
	})
	t.Run("the one-time backfill fails", func(t *testing.T) {
		st, root := setup(t)
		lift := givenMissingTable(t, st, "tool_outputs")
		_, err := Sweep(ctx, st, root, "")
		if err == nil || !strings.Contains(err.Error(), "backfill file changes and tool outputs") || !strings.Contains(err.Error(), "tool_outputs") {
			t.Fatalf("error %v", err)
		}
		lift()
		if sum := whenSwept(t, st, root, ""); sum != (Summary{}) {
			t.Fatalf("%+v", sum)
		}
	})
	t.Run("cancelled while a file is being ingested", func(t *testing.T) {
		st, root := setup(t)
		givenTranscript(t, mainPath(root), userLine(1, proseA))
		cctx, cancel := context.WithCancel(ctx)
		beforeTxn = cancel
		t.Cleanup(func() { beforeTxn = nil })
		sum, err := Sweep(cctx, st, root, "")
		if !errors.Is(err, context.Canceled) || sum.Files != 0 || sum.Failed != 0 {
			t.Fatalf("%+v %v, want the cancellation and no file counted", sum, err)
		}
		beforeTxn = nil
		// A cancelled ingest is not a failure of the file: no backoff.
		thenCount(t, st, 0, `SELECT count(*) FROM files WHERE next_retry_at IS NOT NULL`)
		if sum := whenSwept(t, st, root, ""); sum.Files != 1 || sum.NewLines != 1 {
			t.Fatalf("sweep after the cancellation: %+v", sum)
		}
	})
	t.Run("cancelled while the assets are archived", func(t *testing.T) {
		st, root := setup(t)
		for _, name := range []string{"a.json", "b.json"} {
			write(t, filepath.Join(root, "proj", name), `{"too":"large"}`, false)
		}
		// MaxAssetBytes and Stderr are package variables: this test must not call t.Parallel.
		oldMax, oldErr := MaxAssetBytes, Stderr
		t.Cleanup(func() { MaxAssetBytes, Stderr = oldMax, oldErr })
		MaxAssetBytes = 4
		cctx, cancel := context.WithCancel(ctx)
		var notes bytes.Buffer
		Stderr = writerFunc(func(p []byte) (int, error) { cancel(); return notes.Write(p) })
		sum, err := Sweep(cctx, st, root, "")
		// The first file is skipped as too large (the note cancels the
		// sweep), and the second is not looked at.
		if !errors.Is(err, context.Canceled) || sum.Assets != 1 || sum.AssetsSkipped != 1 {
			t.Fatalf("%+v %v", sum, err)
		}
		if !strings.Contains(notes.String(), "exceeds the 4 byte asset limit") {
			t.Fatalf("note %q", notes.String())
		}
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// ResolvePointers links a saved output to its archived file by exact path,
// then by <slug>/<sid>/tool-results/<file>, then by <sid>/tool-results/<file>.
func TestResolvePointersByPathForm(t *testing.T) {
	st, _ := setup(t)
	_, root := givenProfileTree(t)
	asset := filepath.Join(root, "proj", sid, "tool-results", "big.txt")
	writeMode(t, asset, "forty lines", 0o600, time.Unix(1700000000, 0))
	// One tool_result line per pointer form; the pointer text is replaced below.
	var lines []string
	for i := 1; i <= 6; i++ {
		lines = append(lines, specLine("tool-result", i).line)
	}
	givenTranscript(t, mainPath(root), lines...)
	whenSwept(t, st, root, "p1")
	sep := string(filepath.Separator)
	forms := []struct {
		name, saved string
		linked      bool
	}{
		{"exact path", asset, true},
		{"another home, same project", filepath.Join(sep+"other", "home", "proj", sid, "tool-results", "big.txt"), true},
		{"renamed project", filepath.Join(sep+"other", "renamed", sid, "tool-results", "big.txt"), true},
		{"three components only", filepath.Join(sid, "tool-results", "big.txt"), true},
		{"too short to identify a session", filepath.Join("tool-results", "big.txt"), false},
		{"a file that was never archived", filepath.Join(root, "proj", sid, "tool-results", "gone.txt"), false},
	}
	for i, f := range forms {
		if _, err := st.DB().Exec(`UPDATE tool_outputs SET saved_path=?, asset_id=NULL WHERE tool_use_id=?`, f.saved, fmt.Sprintf("toolu_%d", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	n, err := ResolvePointers(context.Background(), st.DB())
	if err != nil || n != 3 { // the exact path is set by the first statement, which is not counted
		t.Fatalf("n=%d err=%v", n, err)
	}
	for i, f := range forms {
		want := 0
		if f.linked {
			want = 1
		}
		if got := count(t, st, `SELECT count(*) FROM tool_outputs WHERE tool_use_id=? AND asset_id=(SELECT id FROM assets WHERE path=?)`, fmt.Sprintf("toolu_%d", i+1), asset); got != want {
			t.Errorf("%s: linked=%d, want %d", f.name, got, want)
		}
	}
}

// BackfillExtras skips the records that already have rows and the lines
// that carry no message, and counts the ones it inspected.
func TestBackfillExtrasSkipsWhatIsDone(t *testing.T) {
	st, root := setup(t)
	givenTranscript(t, mainPath(root),
		userLine(1, proseA), "\n", specLine("assistant-tool-use", 3).line, specLine("tool-result", 3).line, recapLine(5, recapBody))
	whenSwept(t, st, root, "")
	before := archiveCounts(t, st)
	mustExec(t, st, `DELETE FROM meta WHERE key='`+extrasFlag+`'`)
	// Of the three lines with a message, two already have their rows.
	n, err := BackfillExtras(context.Background(), st)
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v, want 1 record inspected", n, err)
	}
	if after := archiveCounts(t, st); after != before {
		t.Fatalf("rows were derived twice:\n was %s\n now %s", before, after)
	}
}

// A stored blob that cannot be read stops the pass that needs it, with an
// error that names it, and the pass changes nothing.
func TestDamagedBlobStopsThePass(t *testing.T) {
	ctx := context.Background()
	garbage := []byte("not a compressed frame")
	t.Run("rederive: a memory file", func(t *testing.T) {
		st := givenFullArchive(t, true)
		var id int64
		if err := st.DB().QueryRow(`SELECT id FROM assets WHERE kind='memory'`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().Exec(`UPDATE assets SET raw=? WHERE id=?`, garbage, id); err != nil {
			t.Fatal(err)
		}
		before := archiveState(t, st) // the state holds the stored bytes, so it is taken with the damage in place
		_, err := Rederive(ctx, st, "")
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("memory asset %d:", id)) {
			t.Fatalf("error %v", err)
		}
		if got := archiveState(t, st); got != before {
			t.Fatalf("the failed pass changed the archive:\n%s\nwas:\n%s", got, before)
		}
	})
	t.Run("rederive: a transcript line", func(t *testing.T) {
		st := givenFullArchive(t, true)
		before := archiveState(t, st)
		if _, err := st.DB().Exec(`UPDATE records SET raw=? WHERE uuid='a2'`, garbage); err != nil {
			t.Fatal(err)
		}
		if _, err := Rederive(ctx, st, ""); err == nil {
			t.Fatal("no error for a line that cannot be decompressed")
		}
		if got := archiveState(t, st); got != before {
			t.Fatalf("the failed pass changed the archive:\n%s\nwas:\n%s", got, before)
		}
	})
	t.Run("sweep: a plan without its session", func(t *testing.T) {
		st, _ := setup(t)
		profDir, root := givenProfileTree(t)
		writeMode(t, filepath.Join(profDir, "plans", "plan.md"), assetV1, 0o600, time.Unix(1700000000, 0))
		whenSwept(t, st, root, "p1")
		var id int64
		if err := st.DB().QueryRow(`SELECT id FROM assets`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		mustExec(t, st, `DELETE FROM sessions`)
		if _, err := st.DB().Exec(`UPDATE assets SET raw=? WHERE id=?`, garbage, id); err != nil {
			t.Fatal(err)
		}
		_, err := Sweep(ctx, st, root, "p1")
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("plans asset %d:", id)) {
			t.Fatalf("error %v", err)
		}
		thenCount(t, st, 0, `SELECT count(*) FROM sessions`)
	})
}

// Plans archived before each plan had a session of its own are given one by
// the next sweep, and the row all plans of the profile shared is dropped.
func TestSweepGivesEarlierPlansTheirOwnSession(t *testing.T) {
	st, _ := setup(t)
	profDir, root := givenProfileTree(t)
	writeMode(t, filepath.Join(profDir, "plans", "plan.md"), "# Stale quotes\n\n"+assetV1, 0o600, time.Unix(1700000000, 0))
	whenSwept(t, st, root, "p1")
	want := rowsOf(t, st, `SELECT kind, session_id, text FROM chunks`)
	if len(want) != 1 || !strings.HasPrefix(want[0], "plan|plans:p1/plan.md|plan.md\n# Stale quotes") {
		t.Fatalf("fixture chunks %q", want)
	}
	// What the earlier layout left: one shared session row and no chunks.
	mustExec(t, st, `DELETE FROM chunk_fts`, `DELETE FROM chunks`, `DELETE FROM sessions`,
		`INSERT INTO sessions(session_id, kind, title, message_count) VALUES('plans:p1','plan','plans',0)`)
	if sum := whenSwept(t, st, root, "p1"); sum.AssetsArchived != 0 {
		t.Fatalf("the unchanged plan was archived again: %+v", sum)
	}
	thenRows(t, st, want, `SELECT kind, session_id, text FROM chunks`)
	thenRows(t, st, []string{"plans:p1/plan.md|plan|Stale quotes"}, `SELECT session_id, kind, title FROM sessions`)
}

func TestFileHistoryIgnoresWhatIsNotASnapshot(t *testing.T) {
	st, _ := setup(t)
	profDir, _ := givenProfileTree(t)
	dir := filepath.Join(profDir, "file-history")
	for _, p := range []string{
		filepath.Join(dir, "loose-file"),            // no session folder
		filepath.Join(dir, sid, ".DS_Store"),        // not content
		filepath.Join(profDir, "elsewhere", "x@v1"), // outside the folder
	} {
		write(t, p, "x", false)
		if res, err := FileHistory(context.Background(), st, dir, p, "p1"); err != nil || res != (AssetResult{Ignored: true}) {
			t.Errorf("%s: %+v %v, want ignored", p, res, err)
		}
	}
	if res, err := FileHistory(context.Background(), st, dir, filepath.Join(dir, sid), "p1"); err != nil || res != (AssetResult{Ignored: true}) {
		t.Errorf("a folder: %+v %v, want ignored", res, err)
	}
	thenCount(t, st, 0, `SELECT count(*) FROM assets`)
}

// A second run of the enrichment that finds the watermark already at the
// newest record (another process got there first) does nothing.
func TestEnrichOnceWhenAnotherProcessFinished(t *testing.T) {
	st, root := setup(t)
	givenTranscript(t, mainPath(root), fixture())
	whenSwept(t, st, root, "")
	asOlderBinary(t, st, 0)
	if n, err := Enrich(context.Background(), st); err != nil || n != 5 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	before := state(t, st)
	n, more, err := enrichOnce(context.Background(), st.DB())
	if n != 0 || more || err != nil {
		t.Fatalf("n=%d more=%v err=%v", n, more, err)
	}
	if got := state(t, st); got != before {
		t.Fatalf("rows changed: %s", got)
	}
}

// The titles of a session come from its lines, so a rebuild of the derived
// rows finds them again.
func TestRederiveKeepsSessionTitles(t *testing.T) {
	st, root := setup(t)
	givenTranscript(t, mainPath(root), userLine(1, proseA), specLine("ai-title", 2).line, specLine("custom-title", 3).line)
	whenSwept(t, st, root, "p1")
	want := []string{sid + "|proj|main|Stale quotes|Pricing review|/work/x|main|1|p1"}
	q := `SELECT session_id, project, kind, title, custom_title, cwd, git_branch, message_count, profile FROM sessions`
	thenRows(t, st, want, q)
	mustExec(t, st, `DELETE FROM sessions`)
	if n, err := Rederive(context.Background(), st, ""); err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	thenRows(t, st, want, q)
}

// A changed vector size is stored with the rebuild or not at all.
func TestRederiveDimsIsAtomic(t *testing.T) {
	st, err := store.OpenWith(filepath.Join(t.TempDir(), "a.db"), store.Opts{Dims: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	lift := givenFailingWrite(t, st, "INSERT", "meta")
	if _, err := RederiveDims(context.Background(), st, "fingerprint-2", 6); err == nil || !strings.Contains(err.Error(), "injected fault on meta") {
		t.Fatalf("error %v", err)
	}
	lift()
	if d, err := store.VecDims(st.DB()); err != nil || d != 4 {
		t.Fatalf("vector size %d (%v) after a failed rebuild, want the old 4", d, err)
	}
	thenCount(t, st, 0, `SELECT count(*) FROM meta WHERE key='embedder_fingerprint' AND value='fingerprint-2'`)
	if _, err := RederiveDims(context.Background(), st, "fingerprint-2", 6); err != nil {
		t.Fatal(err)
	}
	if d, err := store.VecDims(st.DB()); err != nil || d != 6 {
		t.Fatalf("vector size %d (%v), want 6", d, err)
	}
	thenRows(t, st, []string{"fingerprint-2"}, `SELECT value FROM meta WHERE key='embedder_fingerprint'`)
}

// A folder where a file is expected is not an asset.
func TestAssetIgnoresAFolder(t *testing.T) {
	st, root := setup(t)
	dir := filepath.Join(root, "proj", sid, "tool-results", "nested")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if res, err := Asset(context.Background(), st, root, dir, "p1"); err != nil || res != (AssetResult{Ignored: true}) {
		t.Fatalf("%+v %v, want ignored", res, err)
	}
	thenCount(t, st, 0, `SELECT count(*) FROM assets`)
}
