package store

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
)

// convertWant is the documented outcome of one Encrypt or Decrypt run.
type convertWant struct {
	err        error  // the kind of error; nil with errText empty means the run works
	errText    string // for a failure that has no error kind of its own
	state      FileState
	backup     FileState // the form of the file that was kept (a run that works)
	markerKept bool      // the archive could not be put back: Recover needs the marker
}

func (w convertWant) works() bool { return w.err == nil && w.errText == "" }

// convertOracle follows the documentation of Encrypt, Decrypt and Recover:
// Encrypt replaces a plaintext archive with an encrypted copy and keeps the
// plaintext file, Decrypt is the reverse and needs the archive's own key, a
// run on an archive in the other form or on no archive is refused, a refused
// run leaves the archive as it was, and what an interrupted run left behind is
// repaired first (the marker stays only when the archive cannot be put back).
func convertOracle(c matrixtest.Combo) convertWant {
	encrypt := c.Is("direction", "encrypt")
	switch c.Get("start") {
	case atAbsent:
		if c.Is("leftover", "stale-copy") {
			return convertWant{errText: "names no usable copy", state: FileAbsent, markerKept: true}
		}
		return convertWant{errText: "no archive at", state: FileAbsent}
	case atPlain:
		if encrypt {
			return convertWant{state: FileOpaque, backup: FilePlain}
		}
		return convertWant{errText: "is not encrypted", state: FilePlain}
	}
	switch {
	case encrypt:
		return convertWant{errText: "not a plaintext archive", state: FileOpaque}
	case c.Is("key", "other"):
		return convertWant{err: ErrWrongKey, state: FileOpaque}
	}
	return convertWant{state: FilePlain, backup: FileOpaque}
}

// Full: 42 combinations, and what is left over, the form of the archive and
// the key decide the outcome together.
var convertMatrix = matrixtest.Matrix{
	Name:     "encrypt or decrypt an archive",
	Strategy: matrixtest.Full,
	Dims: []matrixtest.Dim{
		{Name: "direction", Levels: []string{"encrypt", "decrypt"}},
		{Name: "start", Levels: []string{atPlain, atEncrypted, atAbsent}},
		{Name: "key", Levels: []string{"own", "other"}},
		{Name: "content", Levels: []string{"bare", "populated"}},
		{Name: "leftover", Levels: []string{"none", "stale-copy", "moved-away"}},
	},
	Exclude: []matrixtest.Exclusion{
		{Reason: "Encrypt is given the key to encrypt with; there is no earlier key that it could fail to match",
			Match: func(c matrixtest.Combo) bool { return c.Is("direction", "encrypt") && c.Is("key", "other") }},
		{Reason: "an archive that is not there has no content",
			Match: func(c matrixtest.Combo) bool { return c.Is("start", atAbsent) && c.Is("content", "populated") }},
		{Reason: "moved-away is an archive that an interrupted run renamed to its backup name, so there is an archive",
			Match: func(c matrixtest.Combo) bool { return c.Is("start", atAbsent) && c.Is("leftover", "moved-away") }},
	},
}

func TestConvertMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("takes several seconds")
	}
	ctx := context.Background()
	matrixtest.Run(t, convertMatrix, func(t *testing.T, c matrixtest.Combo) {
		want := convertOracle(c)
		start, populated := c.Get("start"), c.Is("content", "populated")
		var path string
		switch {
		case start == atAbsent:
			path = givenArchiveFile(t, atAbsent)
		case populated:
			path = givenArchiveFile(t, start)
		default:
			path = givenBareArchive(t, start == atEncrypted)
		}
		own := archiveKey(t, path)
		key := own
		if c.Is("key", "other") {
			key = wrongKey
		}
		ownHex := ""
		if start == atEncrypted {
			ownHex = hex.EncodeToString(own)
		}
		rows := 0
		if populated {
			rows = seedRecords
		}

		switch c.Get("leftover") {
		case "stale-copy":
			// The run stopped while it built the copy: an empty marker and
			// half a copy.
			givenMarker(t, path, "")
			if err := os.WriteFile(tempPath(path), []byte("half a copy"), 0o600); err != nil {
				t.Fatal(err)
			}
		case "moved-away":
			// The run stopped between its two renames: the archive sits under
			// the backup name that the marker records.
			moved := path + ".plaintext-20260101-000000"
			if start == atEncrypted {
				moved = path + ".encrypted-20260101-000000"
			}
			if err := os.Rename(path, moved); err != nil {
				t.Fatal(err)
			}
			givenMarker(t, path, fmt.Sprintf(`{"pid":1,"started":"2026-01-01T00:00:00Z","backup":%q}`, filepath.Base(moved)))
		}

		var said []string
		o := fast
		o.Progress = func(s string) { said = append(said, s) }
		var backup string
		var err error
		if c.Is("direction", "encrypt") {
			backup, err = Encrypt(ctx, path, key, o)
		} else {
			backup, err = Decrypt(ctx, path, key, o)
		}

		if repaired := strings.Contains(strings.Join(said, "\n"), "repairing an interrupted run"); repaired != !c.Is("leftover", "none") {
			t.Fatalf("progress %q: a repair was announced = %v", said, repaired)
		}
		if exists(MarkerPath(path)) != want.markerKept {
			t.Fatalf("marker left = %v, want %v", !want.markerKept, want.markerKept)
		}
		if !want.markerKept && exists(tempPath(path)) {
			t.Fatal("the half-built copy was left behind")
		}
		thenFileState(t, path, want.state)
		if !want.works() {
			if err == nil {
				t.Fatalf("the run worked, backup %s", backup)
			}
			if want.err != nil {
				thenErrIs(t, err, want.err)
			} else {
				thenErrHas(t, err, want.errText)
			}
			if backup != "" {
				t.Fatalf("a refused run returned the backup name %q", backup)
			}
			if start != atAbsent {
				// The archive is as it was, in its form and in its rows.
				if got := rawCount(t, path, ownHex, `SELECT count(*) FROM records`); got != rows {
					t.Fatalf("%d records after a refused run, want %d", got, rows)
				}
			}
			return
		}
		if err != nil {
			t.Fatalf("convert: %v", err)
		}
		if last := said[len(said)-1]; last != "swapping" {
			t.Fatalf("last step %q, want swapping", last)
		}
		thenFileState(t, backup, want.backup)
		backupHex, newHex := "", hex.EncodeToString(own)
		if want.backup == FileOpaque {
			backupHex, newHex = newHex, ""
		}
		if got := rawCount(t, backup, backupHex, `SELECT count(*) FROM records`); got != rows {
			t.Fatalf("the kept file holds %d records, want %d", got, rows)
		}
		if got := rawCount(t, path, newHex, `SELECT count(*) FROM records`); got != rows {
			t.Fatalf("the converted archive holds %d records, want %d", got, rows)
		}
		// Every open site goes on working without a setting.
		st := givenOpen(t, path)
		if populated {
			thenSeedIntact(t, st.DB())
		} else {
			thenCount(t, st.DB(), 0, `SELECT count(*) FROM records`)
		}
	})
}
