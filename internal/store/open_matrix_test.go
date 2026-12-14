package store

import (
	"context"
	"io/fs"
	"testing"

	"github.com/wamra/session-index/internal/keys"
	"github.com/wamra/session-index/internal/matrixtest"
)

// openWant is the documented outcome of one open.
type openWant struct {
	err      error  // the kind of error; nil with errText empty means the open works
	errText  string // for a failure that has no error kind of its own
	state    FileState
	rows     int  // seeded records the handle sees (0 in an archive without them)
	tables   bool // the handle sees an archive (false: a file with no table yet)
	current  bool // the schema is the current one after the open
	writable bool
}

func (w openWant) opens() bool { return w.err == nil && w.errText == "" }

// openOracle derives the outcome from the documentation of Open, OpenReadOnly,
// keyFor, ErrMigrating and ErrWrongKey:
//   - OpenReadOnly opens an existing file only, migrates nothing, writes nothing;
//   - a marker file refuses every open of an archive that is there;
//   - which way a file is opened is decided from the file itself: a plaintext
//     archive needs no key, whatever key file sits next to it; a new archive is
//     encrypted when a key file is already there;
//   - an encrypted archive needs its key file and the key cached, and a cached
//     key that is not its key is ErrWrongKey; a failed open changes nothing.
func openOracle(c matrixtest.Combo) openWant {
	readOnly := c.Is("mode", openReadOnly)
	file, key := c.Get("file"), c.Get("key")
	before := map[string]FileState{atAbsent: FileAbsent, atEmpty: FileAbsent, atPlain: FilePlain, atPlainEarlier: FilePlain, atEncrypted: FileOpaque}[file]
	fail := func(err error, text string) openWant { return openWant{err: err, errText: text, state: before} }
	if readOnly && file == atAbsent {
		return fail(fs.ErrNotExist, "")
	}
	if c.Is("marker", "present") {
		return fail(ErrMigrating, "")
	}
	switch file {
	case atAbsent, atEmpty:
		if key == keyLocked {
			return fail(keys.ErrLocked, "")
		}
		if readOnly {
			return openWant{state: FileAbsent} // nothing is created: there is no archive to read yet
		}
		w := openWant{state: FilePlain, tables: true, current: true, writable: true}
		if key != keyNoFile {
			w.state = FileOpaque
		}
		return w
	case atPlain, atPlainEarlier:
		return openWant{state: FilePlain, rows: seedRecords, tables: true, current: !readOnly || file == atPlain, writable: !readOnly}
	}
	switch key {
	case keyNoFile:
		return fail(nil, keys.FileName)
	case keyLocked:
		return fail(keys.ErrLocked, "")
	case keyWrong:
		return fail(ErrWrongKey, "")
	}
	return openWant{state: FileOpaque, rows: seedRecords, tables: true, current: true, writable: !readOnly}
}

// Full over what remains: the conditions interact (the marker, the missing
// file and the key are checked in an order that the outcome depends on).
var openMatrix = matrixtest.Matrix{
	Name:     "open an archive",
	Strategy: matrixtest.Full,
	Dims: []matrixtest.Dim{
		{Name: "mode", Levels: []string{openReadWrite, openReadOnly}},
		{Name: "file", Levels: []string{atAbsent, atEmpty, atPlain, atPlainEarlier, atEncrypted}},
		{Name: "key", Levels: []string{keyNoFile, keyUnlocked, keyWrong, keyLocked}},
		{Name: "marker", Levels: []string{"none", "present"}},
	},
	Exclude: []matrixtest.Exclusion{
		{Reason: "a cached key can only be the wrong one for an archive that was encrypted with another; without an encrypted archive it is the unlocked case",
			Match: func(c matrixtest.Combo) bool { return c.Is("key", keyWrong) && !c.Is("file", atEncrypted) }},
		{Reason: "a marker refuses the open before any key is looked at, so with a marker one key state (no key file) stands for all",
			Match: func(c matrixtest.Combo) bool { return c.Is("marker", "present") && !c.Is("key", keyNoFile) }},
	},
}

func TestOpenMatrix(t *testing.T) {
	matrixtest.Run(t, openMatrix, func(t *testing.T, c matrixtest.Combo) {
		if c.Is("file", atEncrypted) && c.Is("key", keyNoFile) && c.Is("marker", "none") && testing.Short() {
			t.Skip("the open waits about a second for a key file that may still be written")
		}
		want := openOracle(c)
		path := givenArchiveFile(t, c.Get("file"))
		givenKey(t, path, c.Get("key"))
		if c.Is("marker", "present") {
			givenMarker(t, path, "")
		}
		before := dirDigest(t, path)

		st, err := whenOpened(path, c.Get("mode"))
		if !want.opens() {
			if err == nil {
				st.Close()
				t.Fatal("the open worked")
			}
			if want.err != nil {
				thenErrIs(t, err, want.err)
			} else {
				thenErrHas(t, err, want.errText)
			}
			if d := sameDigest(before, dirDigest(t, path)); d != "" {
				t.Fatalf("a refused open changed the archive folder: %s", d)
			}
			thenFileState(t, path, want.state)
			return
		}
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		db := st.DB()
		up, err := PendingUpgrade(context.Background(), db)
		if err != nil {
			t.Fatal(err)
		}
		if up.Empty == want.tables {
			t.Fatalf("PendingUpgrade.Empty = %v, want %v", up.Empty, !want.tables)
		}
		if want.tables {
			thenCount(t, db, want.rows, `SELECT count(*) FROM records`)
			thenCount(t, db, want.rows, `SELECT count(*) FROM chunk_fts WHERE chunk_fts MATCH ?`, seedWord)
			if got := HasMessageFlags(db); got != want.current {
				t.Fatalf("message flag columns present = %v, want %v", got, want.current)
			}
			if upToDate := len(up.Missing) == 0 && len(up.Notes) == 0; upToDate != want.current {
				t.Fatalf("pending upgrade %+v, want none = %v", up, want.current)
			}
		}
		_, werr := db.Exec(`CREATE TABLE IF NOT EXISTS probe_write(x)`)
		if (werr == nil) != want.writable {
			t.Fatalf("a write through the handle: %v, want writable = %v", werr, want.writable)
		}
		if got := st.Path(); got != path {
			t.Fatalf("Path() = %q, want %q", got, path)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		thenFileState(t, path, want.state)
	})
}
