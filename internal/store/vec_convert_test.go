package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/filelock"
)

// While one process converts the vec0 table, other writable opens go on with
// the vec0 table instead of queueing behind the conversion, and they fail
// nothing; once the lock is free an open converts and truncates the WAL that
// the copy filled.
func TestLegacyVec0ConversionOneProcessAtATime(t *testing.T) {
	path := legacyArchive(t)
	lk, err := filelock.Try(VecConvertLockPath(path))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open while another process converts: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("open waited %s", d)
	}
	ctx := context.Background()
	if l, _ := ChunkVecLayout(ctx, st.DB()); l != VecLegacy {
		t.Fatalf("layout %v while the lock is held elsewhere", l)
	}
	if _, err := DeleteVecs(ctx, st.DB(), `rowid=?`, 1); err != nil {
		t.Fatalf("delete on the vec0 table: %v", err)
	}
	st.Close()
	lk.Release()

	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if l, _ := ChunkVecLayout(ctx, st.DB()); l != VecTable {
		t.Fatalf("layout %v after the lock was released", l)
	}
	var n int
	st.DB().QueryRow(`SELECT count(*) FROM chunk_vec`).Scan(&n)
	if n != legacyRows-1 {
		t.Fatalf("%d vectors, want %d (one deleted before the conversion)", n, legacyRows-1)
	}
	if fi, err := os.Stat(path + "-wal"); err == nil && fi.Size() != 0 {
		t.Fatalf("WAL holds %d bytes after the conversion", fi.Size())
	}
}

// A conversion that fails (bad shadow data here, a full disk in practice) is
// not repeated by every following open: it waits vecConvertRetry, and a
// successful conversion clears the record.
func TestLegacyVec0FailedConversionIsNotRetriedAtOnce(t *testing.T) {
	path := legacyArchive(t)
	db, err := openDB(path, map[string][]string{"_pragma": {"busy_timeout(2000)"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE chunk_vec_rowids SET chunk_offset = 6 WHERE rowid = 8`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	before := legacyConvertAttempts.Load()
	for i := 0; i < 3; i++ {
		st, err := Open(path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		st.Close()
	}
	if n := legacyConvertAttempts.Load() - before; n != 1 {
		t.Fatalf("%d conversion attempts in three opens, want 1", n)
	}
	if _, err := os.Stat(VecConvertFailedPath(path)); err != nil {
		t.Fatalf("no failure record: %v", err)
	}
	// repair the data and let the wait pass
	db, _ = openDB(path, map[string][]string{"_pragma": {"busy_timeout(2000)"}})
	db.Exec(`UPDATE chunk_vec_rowids SET chunk_offset = 7 WHERE rowid = 8`)
	db.Close()
	old := vecConvertRetry
	vecConvertRetry = 0
	defer func() { vecConvertRetry = old }()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if l, _ := ChunkVecLayout(context.Background(), st.DB()); l != VecTable {
		t.Fatalf("layout %v after the retry", l)
	}
	if _, err := os.Stat(VecConvertFailedPath(path)); err == nil {
		t.Fatal("failure record left after a successful conversion")
	}
}
