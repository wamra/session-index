package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/wamra/session-index/internal/keys"
)

// seedArchive makes a real archive with n records.
func seedArchive(t *testing.T, path string, n int) *Store {
	t.Helper()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if _, err := st.DB().Exec(`INSERT INTO meta(key,value) VALUES(?,?)`, fmt.Sprintf("k%d", i), strings.Repeat("x", 200)); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func TestSnapshotWhileAnotherConnectionWrites(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "archive.db")
	st := seedArchive(t, src, 2000)
	defer st.Close()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	writes := 0
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := st.DB().Exec(`INSERT INTO meta(key,value) VALUES(?,?)`, fmt.Sprintf("w%d", i), "y"); err == nil {
				writes++
			}
		}
	}()
	dst := filepath.Join(dir, "out", "copy.db")
	res, err := Snapshot(context.Background(), src, dst, SnapshotOpts{})
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if writes == 0 {
		t.Fatal("the writer never wrote: the test proves nothing")
	}
	if res.Size == 0 || res.Tables["meta"] < 2000 {
		t.Fatalf("result %+v", res)
	}
	if _, err := os.Stat(dst + "-wal"); err == nil {
		t.Fatal("a DELETE-mode copy must have no -wal file")
	}
	leftovers, _ := filepath.Glob(dst + ".tmp-*")
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left: %v", leftovers)
	}
	if fi, _ := os.Stat(dst); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	if _, err := Snapshot(context.Background(), src, dst, SnapshotOpts{}); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Fatalf("an existing copy must not be replaced without Replace: %v", err)
	}
	if _, err := Snapshot(context.Background(), src, dst, SnapshotOpts{Replace: true}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if _, err := Snapshot(context.Background(), src, src, SnapshotOpts{Replace: true}); err == nil {
		t.Fatal("the archive must never be replaced by its own copy")
	}
}

// An encrypted DELETE-mode copy opens read-only from a folder this process
// cannot write to, with no -wal or -shm file: what a peer on another machine does.
func TestSnapshotEncryptedOpensReadOnlyFromAReadOnlyFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("folder permissions differ on Windows")
	}
	t.Setenv("SESSION_INDEX_KEY_DIR", t.TempDir())
	dir := t.TempDir()
	src := filepath.Join(dir, "archive.db")
	st := seedArchive(t, src, 50)
	st.Close()

	pub := filepath.Join(dir, "pub")
	if err := os.MkdirAll(pub, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := keys.Create(filepath.Join(pub, keys.FileName), []byte("correct horse battery"), keys.Params{Time: 1, MemoryKiB: 8, Threads: 1}); err != nil {
		t.Fatal(err)
	}
	kid, k, err := keys.Unwrap(filepath.Join(pub, keys.FileName), []byte("correct horse battery"))
	if err != nil {
		t.Fatal(err)
	}
	key := k
	if err := keys.Store(kid, key); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(pub, "archive.db")
	if _, err := Snapshot(context.Background(), src, dst, SnapshotOpts{Key: key}); err != nil {
		t.Fatal(err)
	}
	if state, _ := Sniff(dst); state != FileOpaque {
		t.Fatalf("the copy is not encrypted: %v", state)
	}
	if err := os.Chmod(pub, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(pub, 0o700)
	ro, err := OpenReadOnly(dst)
	if err != nil {
		t.Fatalf("open read-only: %v", err)
	}
	defer ro.Close()
	var n int
	if err := ro.DB().QueryRow(`SELECT count(*) FROM meta WHERE key LIKE 'k%'`).Scan(&n); err != nil || n != 50 {
		t.Fatalf("read: %d %v", n, err)
	}
	for _, s := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(dst + s); err == nil {
			t.Fatalf("reading created %s", s)
		}
	}
}
