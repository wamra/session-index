package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/keys"
)

// Reusable steps for the tests of this package: given (an archive file in a
// known state, a key in a known state, a marker), when (an open), then
// (error kind, file state, rows). Every step works in temp folders and with a
// private key folder.

// States of the archive file (givenArchiveFile).
const (
	atAbsent       = "absent"        // no file
	atEmpty        = "empty"         // a file of zero bytes
	atPlain        = "plain"         // a plaintext archive holding the seeded rows
	atPlainEarlier = "plain-earlier" // the same, as written before the migrations table existed
	atEncrypted    = "encrypted"     // an encrypted archive holding the seeded rows
)

// States of the key (givenKey).
const (
	keyNoFile   = "no-key-file" // no key file next to the archive
	keyUnlocked = "unlocked"    // a key file, and its key cached on this machine
	keyWrong    = "wrong"       // a key file, and another key cached under its id
	keyLocked   = "locked"      // a key file, and no key cached
)

// What givenArchiveFile seeds into a populated archive.
const (
	seedRecords = 3 // records, chunks (indexed in chunk_fts) and vectors
	seedTools   = 2 // tool_fts rows
	seedWord    = "quokka"
)

// givenKeyDir points the machine's key folder at a temp folder.
func givenKeyDir(t *testing.T) {
	t.Helper()
	t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(t.TempDir(), "keys"))
}

// seedRows writes the seeded rows: one file, seedRecords records each with a
// chunk indexed in chunk_fts and a vector, and seedTools tool_fts rows.
func seedRows(t *testing.T, db *sql.DB) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO files(id, path, session_id, kind) VALUES(1, 'p/s1.jsonl', 's1', 'main')`)
	exec(`INSERT INTO sessions(session_id, project) VALUES('s1', 'proj')`)
	for i := 1; i <= seedRecords; i++ {
		text := fmt.Sprintf("%s number %d", seedWord, i)
		exec(`INSERT INTO records(id, file_id, line_no, byte_off, byte_len, uuid, type, session_id) VALUES(?, 1, ?, 0, 1, ?, 'user', 's1')`, i, i, fmt.Sprintf("u%d", i))
		exec(`INSERT INTO chunks(id, record_id, session_id, kind, role, seq, text) VALUES(?, ?, 's1', 'main', 'user', 0, ?)`, i, i, text)
		exec(`INSERT INTO chunk_fts(rowid, text) VALUES(?, ?)`, i, text)
		exec(`INSERT INTO chunk_vec(id, embedding, session_id, project, kind, role, ts) VALUES(?, ?, 's1', 'proj', 'main', 'user', ?)`,
			i, vec(float32(i), 0, 0, 1), 100*i)
	}
	for i := 1; i <= seedTools; i++ {
		exec(`INSERT INTO tool_fts(text, record_id) VALUES(?, ?)`, fmt.Sprintf("tool output about %s %d", seedWord, i), i)
	}
}

// givenArchiveFile sets the key folder and brings a new archive path to the
// given state. An encrypted archive gets a key file whose key is cached.
func givenArchiveFile(t *testing.T, state string) string {
	t.Helper()
	givenKeyDir(t)
	path := filepath.Join(t.TempDir(), "archive.sqlite")
	switch state {
	case atAbsent:
		return path
	case atEmpty:
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	case atPlain, atPlainEarlier, atEncrypted:
	default:
		t.Fatalf("givenArchiveFile: unknown state %q", state)
	}
	if state == atEncrypted {
		newKey(t, path)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	seedRows(t, st.DB())
	if err := st.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if state == atPlainEarlier {
		earlier(t, path)
	}
	return path
}

// wrongKey is a key no archive of a test was made with.
var wrongKey = bytes.Repeat([]byte{7}, keys.Size)

// givenKey brings the key of the archive at path to the given state.
func givenKey(t *testing.T, path, state string) {
	t.Helper()
	kf := keys.Path(path)
	id, err := keys.ID(kf)
	if errors.Is(err, keys.ErrNoKeyFile) {
		if state == keyNoFile {
			return
		}
		id, _ = newKey(t, path)
	} else if err != nil {
		t.Fatal(err)
	}
	switch state {
	case keyUnlocked:
	case keyNoFile:
		if _, err := keys.Forget(id); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(kf); err != nil {
			t.Fatal(err)
		}
	case keyWrong:
		if err := keys.Store(id, wrongKey); err != nil {
			t.Fatal(err)
		}
	case keyLocked:
		if _, err := keys.Forget(id); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("givenKey: unknown state %q", state)
	}
}

// givenMarker leaves the marker file of an encrypt or decrypt run next to the
// archive, with the given content.
func givenMarker(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(MarkerPath(path), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// givenOpen opens the archive for writing and closes it when the test ends.
func givenOpen(t *testing.T, path string) *Store {
	t.Helper()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// givenClosedDB returns the handle of a populated archive after it was
// closed: every statement on it fails, as on a database that went away.
func givenClosedDB(t *testing.T) *sql.DB {
	t.Helper()
	st, err := Open(givenArchiveFile(t, atPlain))
	if err != nil {
		t.Fatal(err)
	}
	db := st.DB()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return db
}

// Open modes of whenOpened.
const (
	openReadWrite = "read-write"
	openReadOnly  = "read-only"
)

// whenOpened opens the archive in the given mode.
func whenOpened(path, mode string) (*Store, error) {
	if mode == openReadOnly {
		return OpenReadOnly(path)
	}
	return Open(path)
}

// thenErrIs fails unless err is (wraps) want; a nil want requires no error.
func thenErrIs(t *testing.T, err, want error) {
	t.Helper()
	if want == nil {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	if !errors.Is(err, want) {
		t.Fatalf("error %v, want %v", err, want)
	}
}

// thenErrHas fails unless err is an error whose text holds every part.
func thenErrHas(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want one holding %q", parts)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Fatalf("error %q lacks %q", err, p)
		}
	}
}

// thenFileState fails unless Sniff reports want for path.
func thenFileState(t *testing.T, path string, want FileState) {
	t.Helper()
	got, err := Sniff(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("file state of %s is %d, want %d", filepath.Base(path), got, want)
	}
}

// thenCount fails unless the count query returns want.
func thenCount(t *testing.T, db *sql.DB, want int, q string, args ...any) {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	if n != want {
		t.Fatalf("%s = %d, want %d", q, n, want)
	}
}

// thenSeedIntact fails unless db holds exactly the seeded rows, with both
// full-text indexes answering for them.
func thenSeedIntact(t *testing.T, db *sql.DB) {
	t.Helper()
	thenCount(t, db, seedRecords, `SELECT count(*) FROM records`)
	thenCount(t, db, seedRecords, `SELECT count(*) FROM chunk_vec`)
	thenCount(t, db, seedRecords, `SELECT count(*) FROM chunk_fts WHERE chunk_fts MATCH ?`, seedWord)
	thenCount(t, db, seedTools, `SELECT count(*) FROM tool_fts WHERE tool_fts MATCH ?`, seedWord)
}

// thenNoLeftovers fails if a marker or a half-built copy of a conversion is
// left next to the archive.
func thenNoLeftovers(t *testing.T, path string) {
	t.Helper()
	for _, p := range []string{MarkerPath(path), tempPath(path)} {
		if exists(p) {
			t.Fatalf("%s left behind", filepath.Base(p))
		}
	}
}

// rawCount opens the file at path as it is (with hexKey when encrypted) and
// returns the result of a count query.
func rawCount(t *testing.T, path, hexKey, q string, args ...any) int {
	t.Helper()
	db, err := openRaw(path, hexKey, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// givenBareArchive is givenArchiveFile for an archive that has the schema and
// no rows, plaintext or encrypted (key file written and key cached).
func givenBareArchive(t *testing.T, encrypted bool) string {
	t.Helper()
	path := givenArchiveFile(t, atAbsent)
	if encrypted {
		newKey(t, path)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// archiveKey returns the cached key of the archive at path, creating the key
// file when there is none yet.
func archiveKey(t *testing.T, path string) []byte {
	t.Helper()
	givenKey(t, path, keyUnlocked)
	key, _, err := keys.ForArchive(path)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
