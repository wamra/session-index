//go:build !windows

package store

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/ncruces/go-sqlite3"
	"github.com/wamra/session-index/internal/paths"
)

const writerRows = 300

// TestRenameWriter is the child process of the tests below, not a test: it
// writes its rows to the database at RENAME_WRITER_DB, one transaction each.
func TestRenameWriter(t *testing.T) {
	p, tag := os.Getenv("RENAME_WRITER_DB"), os.Getenv("RENAME_WRITER_TAG")
	if p == "" {
		t.Skip("child process only")
	}
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for i := 0; i < writerRows; i++ {
		if _, err := st.DB().Exec(`INSERT INTO meta(key,value) VALUES(?, 'x')`, tag+strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
		if i%50 == 49 {
			st.Checkpoint() // busy is fine
		}
	}
}

func newOldDB(t *testing.T, name string) (old, target string) {
	t.Helper()
	dir := t.TempDir()
	old = filepath.Join(dir, name)
	st, err := Open(old)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO meta(key,value) VALUES('seed','1')`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	return old, filepath.Join(dir, paths.ArchiveName)
}

func checkRows(t *testing.T, p string, want int) {
	t.Helper()
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var res string
	if err := st.DB().QueryRow(`PRAGMA integrity_check`).Scan(&res); err != nil || res != "ok" {
		t.Fatalf("integrity_check: %q, %v", res, err)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM meta WHERE value='x' OR key='seed'`).Scan(&n); err != nil || n != want {
		t.Fatalf("%d rows, %v; want %d", n, err, want)
	}
}

func TestRenameKeepsOneDatabaseUnderBothNames(t *testing.T) {
	for _, name := range paths.OldNames {
		t.Run(name, func(t *testing.T) {
			old, target := newOldDB(t, name)
			if got := RenameToSessions(old); got != target {
				t.Fatalf("got %s", got)
			}
			if to, err := os.Readlink(old); err != nil || to != paths.ArchiveName {
				t.Fatalf("old name: %q, %v", to, err)
			}
			if MarkerPath(target) != old+".migrating" || FTSRebuildLockPath(target) != old+".ftsrebuild.lock" {
				t.Errorf("sidecars moved: %s", MarkerPath(target))
			}
			// Two processes at once, one per name.
			var wg sync.WaitGroup
			for _, p := range []string{old, target} {
				wg.Add(1)
				go func(p string) {
					defer wg.Done()
					c := exec.Command(os.Args[0], "-test.run=^TestRenameWriter$")
					c.Env = append(os.Environ(), "RENAME_WRITER_DB="+p, "RENAME_WRITER_TAG="+filepath.Base(p))
					if out, err := c.CombinedOutput(); err != nil {
						t.Errorf("writer on %s: %v\n%s", p, err, out)
					}
				}(p)
			}
			wg.Wait()
			checkRows(t, target, 2*writerRows+1)
			checkRows(t, old, 2*writerRows+1)
			// SQLite named its files after the real one.
			if fi, err := os.Lstat(old + "-wal"); err != nil || !fi.IsDir() {
				t.Errorf("guard: %v", err)
			}
			if got := RenameToSessions(old); got != target {
				t.Errorf("second call: %s", got)
			}
		})
	}
}

// A connection that resolved the old name before the rename and reads nothing
// until after it must fail to write, not start a second WAL.
func TestRenameStopsAConnectionOpenedBeforeIt(t *testing.T) {
	for _, pragma := range []string{"", "PRAGMA journal_mode=WAL"} {
		t.Run(pragma, func(t *testing.T) {
			old, target := newOldDB(t, paths.OldArchiveName)
			late, err := sqlite3.Open(old)
			if err != nil {
				t.Fatal(err)
			}
			defer late.Close()
			if got := RenameToSessions(old); got != target {
				t.Skipf("an open connection that has read nothing blocked the rename: %s", got)
			}
			err = late.Exec(pragma + `; CREATE TABLE late(x)`)
			if err == nil {
				t.Fatal("the late connection wrote under the old name")
			}
			t.Log(err)
			checkRows(t, target, 1)
		})
	}
}

func TestRenameSkipsAnOpenDatabase(t *testing.T) {
	old, target := newOldDB(t, paths.OldArchiveName)
	st, err := Open(old)
	if err != nil {
		t.Fatal(err)
	}
	if got := RenameToSessions(old); got != old || exists(target) {
		t.Fatalf("renamed an open database: %s", got)
	}
	if _, err := st.DB().Exec(`INSERT INTO meta(key,value) VALUES('a','x')`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if got := RenameToSessions(old); got != target {
		t.Fatalf("after close: %s", got)
	}
	checkRows(t, target, 2)
}

func TestRenameStoppedAtAnyStepLeavesAWorkingDatabase(t *testing.T) {
	defer func() { BeforeRenameStep = nil }()
	for _, step := range []string{"link", "swap", "guard"} {
		t.Run(step, func(t *testing.T) {
			old, target := newOldDB(t, paths.OldArchiveName)
			BeforeRenameStep = func(s string) error {
				if s == step {
					return errors.New("stop")
				}
				return nil
			}
			got := RenameToSessions(old)
			if pick := paths.ArchivePath(filepath.Dir(old)); step != "guard" && (got != old || pick != old) {
				t.Fatalf("returned %s, picks %s", got, pick)
			}
			checkRows(t, got, 1)
			BeforeRenameStep = nil
			if got := RenameToSessions(old); got != target {
				t.Fatalf("retry: %s", got)
			}
			checkRows(t, target, 1)
		})
	}
}

func TestRenameLeavesOtherFilesAlone(t *testing.T) {
	old, _ := newOldDB(t, "mine.db")
	if got := RenameToSessions(old); got != old {
		t.Errorf("custom name: %s", got)
	}
	old, target := newOldDB(t, paths.OldArchiveName)
	os.WriteFile(target, []byte("other"), 0o600)
	if got := RenameToSessions(old); got != old {
		t.Errorf("beside another sessions.db: %s", got)
	}
}

// Encrypt and decrypt of a renamed database keep the link, and use the marker
// name an older version looks for.
func TestRenamedDatabaseEncryptsBehindTheLink(t *testing.T) {
	old, target := newOldDB(t, paths.OldArchiveName)
	if got := RenameToSessions(old); got != target {
		t.Fatalf("got %s", got)
	}
	t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(t.TempDir(), "keys"))
	_, key := newKey(t, target)
	if _, err := Encrypt(context.Background(), target, key, ConvertOpts{}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{old, target} {
		if s, err := Sniff(p); err != nil || s != FileOpaque {
			t.Fatalf("%s: %v, %v", p, s, err)
		}
	}
	checkRows(t, old, 1)
	if _, err := Decrypt(context.Background(), target, key, ConvertOpts{}); err != nil {
		t.Fatal(err)
	}
	checkRows(t, old, 1)
	if to, err := os.Readlink(old); err != nil || to != paths.ArchiveName {
		t.Fatalf("link: %q, %v", to, err)
	}
}
