package store

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
)

// snapshotWant is the documented outcome of one Snapshot.
type snapshotWant struct {
	err     error
	errText string
	state   FileState // the form of the copy when the run works
}

func (w snapshotWant) works() bool { return w.err == nil && w.errText == "" }

// snapshotOracle follows the documentation of Snapshot and SnapshotOpts: the
// key is 32 bytes or absent, dst may exist only with Replace, the archive
// must be there and not owned by an encrypt or decrypt run, and the copy is
// encrypted exactly when a key is given, whatever the form of the source.
// Where two refusals apply the one listed first here is reported.
func snapshotOracle(c matrixtest.Combo) snapshotWant {
	switch {
	case c.Is("copy-key", "bad-length"):
		return snapshotWant{errText: "invalid key length"}
	case c.Is("destination", "exists") && c.Is("replace", "no"):
		return snapshotWant{errText: "exists"}
	case c.Is("source", "migrating"):
		return snapshotWant{err: ErrMigrating}
	case c.Is("source", atAbsent):
		return snapshotWant{errText: "no archive at"}
	case c.Is("copy-key", "key"):
		return snapshotWant{state: FileOpaque}
	}
	return snapshotWant{state: FilePlain}
}

// Full: the four conditions each refuse the copy on their own and in
// combination, and 48 combinations are quick.
var snapshotMatrix = matrixtest.Matrix{
	Name:     "snapshot an archive",
	Strategy: matrixtest.Full,
	Dims: []matrixtest.Dim{
		{Name: "source", Levels: []string{atPlain, atEncrypted, atAbsent, "migrating"}},
		{Name: "destination", Levels: []string{"absent", "exists"}},
		{Name: "replace", Levels: []string{"no", "yes"}},
		{Name: "copy-key", Levels: []string{"none", "key", "bad-length"}},
	},
}

func TestSnapshotMatrix(t *testing.T) {
	const old = "what was at the destination before"
	matrixtest.Run(t, snapshotMatrix, func(t *testing.T, c matrixtest.Combo) {
		want := snapshotOracle(c)
		var src string
		if c.Is("source", "migrating") {
			src = givenArchiveFile(t, atPlain)
			givenMarker(t, src, "")
		} else {
			src = givenArchiveFile(t, c.Get("source"))
		}
		dst := filepath.Join(t.TempDir(), "out", "copy.sqlite")
		if c.Is("destination", "exists") {
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dst, []byte(old), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		o := SnapshotOpts{Replace: c.Is("replace", "yes")}
		switch c.Get("copy-key") {
		case "key":
			o.Key = wrongKey // any 32 bytes: the copy has a key of its own
		case "bad-length":
			o.Key = wrongKey[:5]
		}
		before := dirDigest(t, src)

		res, err := Snapshot(context.Background(), src, dst, o)

		if d := sameDigest(before, dirDigest(t, src)); d != "" {
			t.Fatalf("the snapshot changed its source: %s", d)
		}
		if !want.works() {
			if err == nil {
				t.Fatal("the snapshot worked")
			}
			if want.err != nil {
				thenErrIs(t, err, want.err)
			} else {
				thenErrHas(t, err, want.errText)
			}
			if c.Is("destination", "exists") {
				if b, _ := os.ReadFile(dst); string(b) != old {
					t.Fatal("a refused snapshot changed the destination")
				}
			} else if exists(dst) {
				t.Fatal("a refused snapshot wrote the destination")
			}
			return
		}
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		thenFileState(t, dst, want.state)
		hexKey := ""
		if want.state == FileOpaque {
			hexKey = hex.EncodeToString(o.Key)
		}
		if got := rawCount(t, dst, hexKey, `SELECT count(*) FROM records`); got != seedRecords {
			t.Fatalf("the copy holds %d records, want %d", got, seedRecords)
		}
		if got := rawCount(t, dst, hexKey, `SELECT count(*) FROM chunk_fts WHERE chunk_fts MATCH ?`, seedWord); got != seedRecords {
			t.Fatalf("the copy's index finds %d chunks, want %d", got, seedRecords)
		}
		if res.Tables["records"] != seedRecords || res.Tables["chunk_vec"] != seedRecords {
			t.Fatalf("reported counts %v", res.Tables)
		}
		if fi, err := os.Stat(dst); err != nil || fi.Size() != res.Size || res.Size == 0 {
			t.Fatalf("reported size %d, file %v %v", res.Size, fi, err)
		}
		ents, err := os.ReadDir(filepath.Dir(dst))
		if err != nil || len(ents) != 1 {
			t.Fatalf("the destination folder holds %d files, want the copy alone (%v)", len(ents), err)
		}
	})
}

// A copy cannot be written over the archive it is read from, by either name
// of the file.
func TestSnapshotRefusesItsOwnSource(t *testing.T) {
	src := givenArchiveFile(t, atPlain)
	before := dirDigest(t, src)
	for _, dst := range []string{src, filepath.Join(filepath.Dir(src), ".", filepath.Base(src))} {
		_, err := Snapshot(context.Background(), src, dst, SnapshotOpts{Replace: true})
		thenErrHas(t, err, "cannot replace the archive it is made from")
	}
	if d := sameDigest(before, dirDigest(t, src)); d != "" {
		t.Fatalf("changed: %s", d)
	}
	// Two names that do not exist are the same file when they clean to the same path.
	a := filepath.Join(t.TempDir(), "none.sqlite")
	if !sameFile(a, filepath.Join(filepath.Dir(a), "x", "..", "none.sqlite")) || sameFile(a, a+"2") {
		t.Fatal("sameFile on missing files")
	}
}
