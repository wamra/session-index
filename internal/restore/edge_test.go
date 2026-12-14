package restore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/zst"
)

// givenAsset stores one archived file directly, as a sweep of path would.
// mode and mtime may be nil (an archive from before they were recorded).
func givenAsset(t *testing.T, st *store.Store, session, path, kind, content string, mode, mtime any) {
	t.Helper()
	sum := sha256.Sum256([]byte(content))
	if _, err := st.DB().Exec(`INSERT INTO assets(profile, session_id, path, kind, size, mtime, mode, sha256, raw) VALUES('p',?,?,?,?,?,?,?,?)`,
		session, path, kind, len(content), mtime, mode, hex.EncodeToString(sum[:]), zst.Compress([]byte(content))); err != nil {
		t.Fatal(err)
	}
}

func mustExec(t *testing.T, st *store.Store, q string, args ...any) {
	t.Helper()
	res, err := st.DB().Exec(q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		t.Fatalf("%s: changed no row", q)
	}
}

func TestDocReturnsTheNewestArchivedCopy(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	p := givenArchivedProfile(t, st)

	got, err := Doc(ctx, st, "plans:p/b.md")
	if err != nil || string(got) != "# plan b\n\nsecond" {
		t.Fatalf("Doc: %q, %v", got, err)
	}
	// The same plan archived from a second location, edited later and earlier.
	later, earlier := p.mtime.Add(1).UnixNano(), p.mtime.Add(-1).UnixNano()
	givenAsset(t, st, "plans:p", filepath.Join(t.TempDir(), "plans", "b.md"), "plans", "# plan b, edited", 0o600, later)
	givenAsset(t, st, "plans:p", filepath.Join(t.TempDir(), "plans", "b.md"), "plans", "# plan b, stale", 0o600, earlier)
	if got, err = Doc(ctx, st, "plans:p/b.md"); err != nil || string(got) != "# plan b, edited" {
		t.Fatalf("Doc with three copies: %q, %v", got, err)
	}

	for id, want := range map[string]string{
		"plans:p":           "does not name a file",
		sid:                 "does not name a file",
		"plans:p/none.md":   "no archived file for plans:p/none.md",
		"plans:other/b.md":  "no archived file",
		"uploads:p/nothing": "no archived file",
	} {
		got, err := Doc(ctx, st, id)
		if got != nil {
			t.Errorf("%s: returned %q", id, got)
		}
		thenRefused(t, err, want)
	}
}

// Two archived copies of one plan have the same place below a --to folder:
// the second cannot be placed, and the first is taken back.
func TestToDirWithTwoCopiesOfOneFileLeavesNothingBehind(t *testing.T) {
	st := openStore(t)
	givenAsset(t, st, "plans:p", filepath.Join(t.TempDir(), "plans", "x.md"), "plans", "one", 0o600, int64(1))
	givenAsset(t, st, "plans:p", filepath.Join(t.TempDir(), "plans", "x.md"), "plans", "two", 0o600, int64(1))
	to := t.TempDir()
	placed, err := SessionOptions(context.Background(), st, "plans:p", to, Options{})
	thenRefused(t, err, "place "+filepath.Join(to, "plans", "x.md"))
	if len(placed) != 0 {
		t.Errorf("files left in place: %v", placed)
	}
	thenTreeHolds(t, to, map[string]string{})
}

// An asset without a recorded mode or time is written private, at the time
// of the restore.
func TestAssetWithoutModeAndMtime(t *testing.T) {
	st := openStore(t)
	givenAsset(t, st, "plans:p", filepath.Join(t.TempDir(), "plans", "x.md"), "plans", "body", nil, nil)
	to := t.TempDir()
	placed, err := SessionOptions(context.Background(), st, "plans:p", to, Options{})
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(to, "plans", "x.md")
	thenPlaced(t, placed, []string{target})
	thenTreeHolds(t, to, map[string]string{"plans/x.md": "body"})
	fi, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %o, want 600", fi.Mode().Perm())
	}
	if fi.ModTime().Unix() < 1_700_000_000 {
		t.Errorf("mtime %v is not the time of the restore", fi.ModTime())
	}
}

// Damage in the archive is found before anything is written.
func TestDamagedArchiveRowsAreRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		damage func(t *testing.T, st *store.Store)
		id     string
		want   string
	}{
		"asset bytes changed": {func(t *testing.T, st *store.Store) {
			mustExec(t, st, `UPDATE assets SET raw=? WHERE path LIKE '%a.md'`, zst.Compress([]byte("# plan a\n\nFIRST")))
		}, "plans:p", "content does not match archived sha256/size"},
		"asset size changed": {func(t *testing.T, st *store.Store) {
			mustExec(t, st, `UPDATE assets SET size=size+1 WHERE path LIKE '%a.md'`)
		}, "plans:p", "content does not match archived sha256/size"},
		"asset bytes unreadable": {func(t *testing.T, st *store.Store) {
			mustExec(t, st, `UPDATE assets SET raw=x'0102' WHERE path LIKE '%a.md'`)
		}, "plans:p/a.md", "decompress"},
		"line unreadable": {func(t *testing.T, st *store.Store) {
			mustExec(t, st, `UPDATE records SET raw=x'0102' WHERE line_no=2 AND file_id=(SELECT id FROM files WHERE kind='main')`)
		}, sid, "line 2: decompress"},
		"line length changed": {func(t *testing.T, st *store.Store) {
			mustExec(t, st, `UPDATE records SET byte_len=byte_len+1 WHERE line_no=1 AND file_id=(SELECT id FROM files WHERE kind='main')`)
		}, sid, "does not match line length"},
		"subagent file outside its session folder": {func(t *testing.T, st *store.Store) {
			mustExec(t, st, `UPDATE files SET path=? WHERE kind='subagent'`, filepath.Join("elsewhere", "agent-x.jsonl"))
		}, sid, "has no session directory " + sid},
		"main file without a project folder": {func(t *testing.T, st *store.Store) {
			mustExec(t, st, `UPDATE files SET path='lonely.jsonl' WHERE kind='main'`)
		}, sid, "has no project directory"},
		"plan outside a plans folder": {func(t *testing.T, st *store.Store) {
			mustExec(t, st, `UPDATE assets SET path=? WHERE path LIKE '%a.md'`, filepath.Join("elsewhere", "a.md"))
		}, "plans:p", "cannot place asset"},
	} {
		t.Run(name, func(t *testing.T) {
			st := openStore(t)
			givenArchivedProfile(t, st)
			tc.damage(t, st)
			to := t.TempDir()
			placed, err := SessionOptions(context.Background(), st, tc.id, to, Options{})
			thenRefused(t, err, tc.want)
			if len(placed) != 0 {
				t.Errorf("placed %v", placed)
			}
			thenTreeHolds(t, to, map[string]string{})
			if _, err := Doc(context.Background(), st, "plans:p/a.md"); (err != nil) != (name == "asset bytes changed" || name == "asset size changed" || name == "asset bytes unreadable") {
				t.Errorf("Doc of the plan: %v", err)
			}
		})
	}
}

// A --to folder that cannot be created is reported, and the temp files of
// the files written before it are removed.
func TestTargetFolderThatCannotBeCreated(t *testing.T) {
	st := openStore(t)
	givenArchivedProfile(t, st)
	blocker := filepath.Join(t.TempDir(), "file")
	writeFile(t, blocker, "x")
	for _, id := range []string{sid, "plans:p"} {
		placed, err := SessionOptions(context.Background(), st, id, filepath.Join(blocker, "out"), Options{})
		if err == nil || len(placed) != 0 {
			t.Errorf("%s: placed %v, error %v", id, placed, err)
		}
	}
	if b, err := os.ReadFile(blocker); err != nil || string(b) != "x" {
		t.Errorf("the file in the way changed: %q %v", b, err)
	}
}

func TestClosedArchiveIsAnError(t *testing.T) {
	st := openStore(t)
	givenArchivedProfile(t, st)
	st.Close()
	if _, err := SessionOptions(context.Background(), st, sid, t.TempDir(), Options{}); err == nil {
		t.Error("SessionOptions on a closed archive must fail")
	}
	if _, err := Doc(context.Background(), st, "plans:p/a.md"); err == nil {
		t.Error("Doc on a closed archive must fail")
	}
}
