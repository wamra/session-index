package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/store"
)

// Every command that only reads the archive, as the args to run it.
func readOnlyCommands(t *testing.T) map[string][]string {
	return map[string][]string{
		"search":          {"search", "zebrafish", "--mode", "fts", "--json"},
		"show":            {"show", tsid},
		"files":           {"files", "zebra"},
		"stats":           {"stats"},
		"usage":           {"usage", "--own"},
		"usage-dashboard": {"usage", "dashboard", "--own", "--out", filepath.Join(t.TempDir(), "d.html")},
		"restore":         {"restore", tsid, "--to", filepath.Join(t.TempDir(), "out")},
	}
}

func fileBytes(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A read leaves the archive file byte-identical (the -wal and -shm files may
// change), runs no migration, and works while another connection holds a
// write transaction.
func TestReadCommandsOpenReadOnly(t *testing.T) {
	_, db := seedRoot(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	w, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	tx, err := w.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO meta(key,value) VALUES('held','1') ON CONFLICT(key) DO UPDATE SET value='2'`); err != nil {
		t.Fatal(err)
	}
	defer func() { tx.Rollback(); w.Close() }()
	before := fileBytes(t, db)
	for name, args := range readOnlyCommands(t) {
		code, _, e := runCLI(t, args...)
		if code != 0 {
			t.Errorf("%s: exit %d: %s", name, code, e)
		}
		if strings.Contains(e, "migrat") || strings.Contains(e, "rebuilt") {
			t.Errorf("%s: migrated: %s", name, e)
		}
		if !bytes.Equal(before, fileBytes(t, db)) {
			t.Errorf("%s changed the archive file", name)
		}
	}
}

// With no archive a read neither creates the file nor its directory.
func TestReadCommandsDoNotCreateArchive(t *testing.T) {
	_, db := seedRoot(t)
	for name, args := range readOnlyCommands(t) {
		code, _, e := runCLI(t, args...)
		if code != 1 || !strings.Contains(e, "no archive at") {
			t.Errorf("%s: exit %d: %s", name, code, e)
		}
		if _, err := os.Stat(db); err == nil {
			t.Fatalf("%s created %s", name, db)
		}
		if _, err := os.Stat(filepath.Dir(db)); err == nil {
			t.Fatalf("%s created the archive directory", name)
		}
	}
}

// An archive on an older schema (as right after a plugin update, before any
// ingest) is refused by every read with the command that upgrades it, and is
// left as it is.
func TestReadCommandsRefuseOlderSchema(t *testing.T) {
	defer func(d time.Duration) { readRetryWindow = d }(readRetryWindow)
	readRetryWindow = 0
	_, db := seedRoot(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	w, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.DB().Exec(`DROP TABLE usage`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.DB().Exec(`ALTER TABLE assets DROP COLUMN next_retry_at`); err != nil {
		t.Fatal(err)
	}
	if err := w.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	before := fileBytes(t, db)
	for name, args := range readOnlyCommands(t) {
		code, _, e := runCLI(t, args...)
		if code != 1 || !strings.Contains(e, "session-index sweep") || !strings.Contains(e, "table usage") || !strings.Contains(e, "assets.next_retry_at") {
			t.Errorf("%s: exit %d: %s", name, code, e)
		}
		if !bytes.Equal(before, fileBytes(t, db)) {
			t.Errorf("%s changed the archive file", name)
		}
	}
	// the writing command upgrades it, then the reads work
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	if code, _, e := runCLI(t, "search", "zebrafish", "--mode", "fts"); code != 0 {
		t.Fatalf("search after upgrade %d %s", code, e)
	}
}

// An archive whose chunk_vec is still the vec0 table of an earlier version
// is read as it is (the documented read-only fallback), with a note naming
// the command that converts it; nothing is converted by a read, and no read
// returns a partial result without saying so.
func TestReadCommandsOnVec0Archive(t *testing.T) {
	defer func(d time.Duration) { readRetryWindow = d }(readRetryWindow)
	readRetryWindow = 0
	_, db := seedRoot(t)
	installLegacyArchive(t, db)
	cfg := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(cfg, []byte(`{"embed":{"dims":4}}`), 0o600)
	t.Setenv("SESSION_INDEX_CONFIG", cfg)
	before := fileBytes(t, db)
	for name, args := range readOnlyCommands(t) {
		code, o, e := runCLI(t, args...)
		switch {
		case code == 0:
			if !strings.Contains(e, "vec0") && name != "restore" && name != "show" {
				t.Errorf("%s: worked on a vec0 archive without a note: %s", name, e)
			}
		case code == 1 && (strings.Contains(e, " lacks ") || strings.Contains(e, "no messages for") || strings.Contains(e, "no files for")):
			// refused naming the upgrading command, or no such session in the fixture
		default:
			t.Errorf("%s: exit %d: %s%s", name, code, o, e)
		}
		if !bytes.Equal(before, fileBytes(t, db)) {
			t.Errorf("%s changed the archive file", name)
		}
		if l := chunkVecLayout(t, db); l != store.VecLegacy {
			t.Fatalf("%s converted chunk_vec (layout %v)", name, l)
		}
	}
}

// With no own archive but a usable peer, search reads the peer alone, says so
// and creates nothing; with no usable peer either it exits 1.
func TestSearchPeersOnlyWithoutOwnArchive(t *testing.T) {
	_, db := seedRoot(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	peer := filepath.Join(t.TempDir(), "peer.sqlite")
	if err := os.Rename(db, peer); err != nil {
		t.Fatal(err)
	}
	os.Remove(db + "-wal")
	os.Remove(db + "-shm")
	if err := os.RemoveAll(filepath.Dir(db)); err != nil {
		t.Fatal(err)
	}
	before := fileBytes(t, peer)
	code, out, e := runCLI(t, "search", "zebrafish", "--mode", "fts", "--json", "--db", peer)
	if code != 0 || !strings.Contains(out, tsid) || !strings.Contains(e, "no own archive") {
		t.Fatalf("peer-only search: %d %q %q", code, out, e)
	}
	if _, err := os.Stat(filepath.Dir(db)); err == nil {
		t.Fatal("the own archive directory was created")
	}
	if !bytes.Equal(before, fileBytes(t, peer)) {
		t.Fatal("the peer file changed")
	}
	if code, _, e := runCLI(t, "search", "zebrafish", "--mode", "fts", "--db", filepath.Join(t.TempDir(), "missing.sqlite")); code != 1 || !strings.Contains(e, "no archive") {
		t.Fatalf("no own archive and no usable peer: %d %q", code, e)
	}
	if _, err := os.Stat(filepath.Dir(db)); err == nil {
		t.Fatal("the own archive directory was created")
	}
}

// A reader that arrives while the first writer is still creating the schema
// waits for it (bounded) instead of failing.
func TestReadWaitsForSchemaBeingCreated(t *testing.T) {
	_, db := seedRoot(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	w, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.DB().Exec(`DROP TABLE usage`); err != nil {
		t.Fatal(err)
	}
	w.Close()
	defer func(d time.Duration) { readRetryWindow = d }(readRetryWindow)
	readRetryWindow = 10 * time.Second
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(400 * time.Millisecond)
		st, err := store.Open(db) // the writer finishing the schema
		if err == nil {
			st.Close()
		}
	}()
	st, err := openReadOnly("test", io.Discard)
	<-done
	if err != nil {
		t.Fatalf("the reader did not wait for the schema: %v", err)
	}
	st.Close()
}
