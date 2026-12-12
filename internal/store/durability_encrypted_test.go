package store

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	mrand "math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/keys"
)

// Encrypted archives: a failed open must never change the archive. Wrong key,
// missing key file, a key file replaced while the archive is open, damaged
// ciphertext and a truncated file all have to end in ErrWrongKey or another
// clear error, and the bytes of the archive, its -wal included, have to be
// the same afterwards (compared by SHA-256 before and after).

// dirDigest hashes every file of the archive's folder except the key folder.
func dirDigest(t *testing.T, path string) map[string]string {
	t.Helper()
	out := map[string]string{}
	ents, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasPrefix(e.Name(), filepath.Base(path)) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(filepath.Dir(path), e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(b)
		out[e.Name()] = fmt.Sprintf("%x/%d", s[:6], len(b))
	}
	return out
}

// sameDigest compares two digests, ignoring an empty -shm or -wal that a
// failed open may leave behind (they hold no data).
func sameDigest(a, b map[string]string) string {
	var diffs []string
	names := map[string]bool{}
	for n := range a {
		names[n] = true
	}
	for n := range b {
		names[n] = true
	}
	for n := range names {
		if a[n] == b[n] || strings.HasSuffix(n, "-shm") { // the -shm is shared memory, rebuilt on demand
			continue
		}
		if (strings.HasSuffix(n, "-shm") || strings.HasSuffix(n, "-wal")) && (a[n] == "" || strings.HasSuffix(a[n], "/0")) && (b[n] == "" || strings.HasSuffix(b[n], "/0")) {
			continue
		}
		diffs = append(diffs, fmt.Sprintf("%s: %q -> %q", n, a[n], b[n]))
	}
	sort.Strings(diffs)
	return strings.Join(diffs, "; ")
}

// encryptedWithData creates an encrypted archive holding batches written by a
// process that is then killed (so a -wal with acknowledged data is left, when
// leaveWAL), or closed cleanly.
func encryptedWithData(t *testing.T, batches int, leaveWAL bool) (path string, ledger string, id string, key []byte) {
	t.Helper()
	path = durArchive(t, true)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	id, err = keys.ID(keys.Path(path))
	if err != nil {
		t.Fatal(err)
	}
	key, err = keys.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	ledger = filepath.Join(dir, "enc.ledger")
	env := []string{"SI_DUR_PATH=" + path, "SI_DUR_ID=enc", "SI_DUR_LEDGER=" + ledger, "SI_DUR_COUNT=" + strconv.Itoa(batches), "SI_DUR_SEED=7", "SI_DUR_MAXSECS=120"}
	ps := newDurProcs(t)
	if leaveWAL {
		done := filepath.Join(dir, "done")
		env = append(env, "SI_DUR_NOAUTOCKPT=1", "SI_DUR_DONE="+done, "SI_DUR_HOLD=1")
		p := ps.start("writer", env...)
		for i := 0; ; i++ {
			if _, err := os.Stat(done); err == nil {
				break
			}
			if i > 4000 {
				t.Fatal("the writer did not finish")
			}
			sleepMs(20)
		}
		ps.kill(p)
		if fileSize(t, path+"-wal") == 0 {
			t.Fatal("no -wal left behind")
		}
	} else {
		p := ps.start("writer", env...)
		if code, out := ps.wait(p); code != 0 {
			t.Fatalf("writer: %d %s", code, out)
		}
	}
	if readLedgers(ledger).total() != batches {
		t.Fatalf("ledger holds %d, want %d", readLedgers(ledger).total(), batches)
	}
	return
}

// openFails requires a failed open (plain and read-only) that leaves the archive
// folder byte for byte as it was, and returns the errors. A wrong key used to
// make Open delete a non-empty -wal, losing every acknowledged batch in it.
func openFails(t *testing.T, label, path string) (error, error) {
	t.Helper()
	before := dirDigest(t, path)
	st, err := Open(path)
	if err == nil {
		st.Close()
		t.Errorf("%s: Open succeeded", label)
	}
	if d := sameDigest(before, dirDigest(t, path)); d != "" {
		t.Errorf("%s: a failed Open changed the archive folder: %s", label, d)
	}
	mid := dirDigest(t, path)
	ro, roErr := OpenReadOnly(path)
	if roErr == nil {
		ro.Close()
		t.Errorf("%s: OpenReadOnly succeeded", label)
	}
	if d := sameDigest(mid, dirDigest(t, path)); d != "" {
		t.Errorf("%s: a failed OpenReadOnly changed the archive folder: %s", label, d)
	}
	return err, roErr
}

func TestEncryptedWrongKeyLeavesArchiveUntouched(t *testing.T) {
	for _, leaveWAL := range []bool{false, true} {
		name := "clean"
		if leaveWAL {
			name = "with-left-over-wal"
		}
		t.Run(name, func(t *testing.T) {
			if leaveWAL && testing.Short() {
				t.Skip("-short; starts processes")
			}
			path, ledger, id, key := encryptedWithData(t, 25, leaveWAL)
			wrong := make([]byte, len(key))
			rand.Read(wrong)
			if err := keys.Store(id, wrong); err != nil {
				t.Fatal(err)
			}
			err, roErr := openFails(t, "wrong key", path)
			if !errors.Is(err, ErrWrongKey) || !errors.Is(roErr, ErrWrongKey) {
				t.Errorf("wrong key: Open: %v; OpenReadOnly: %v; want ErrWrongKey", err, roErr)
			}
			for _, e := range []error{err, roErr} {
				if e != nil && strings.Contains(e.Error(), fmt.Sprintf("%x", wrong)) {
					t.Errorf("an error message shows the key: %v", e)
				}
			}
			// with the right key every acknowledged batch is still there
			if err := keys.Store(id, key); err != nil {
				t.Fatal(err)
			}
			st, err := Open(path)
			if err != nil {
				t.Fatalf("open with the right key afterwards: %v", err)
			}
			defer st.Close()
			if res, err := checkArchive(st.DB(), readLedgers(ledger)); err != nil {
				t.Fatalf("after the wrong-key attempts (%d batches):\n%v", res.Batches, err)
			}
		})
	}
}

func TestEncryptedMissingAndReplacedKeyFile(t *testing.T) {
	path, ledger, id, key := encryptedWithData(t, 25, false)
	kf := keys.Path(path)
	orig, err := os.ReadFile(kf)
	if err != nil {
		t.Fatal(err)
	}
	// missing key file
	os.Remove(kf)
	err, roErr := openFails(t, "missing key file", path)
	for _, e := range []error{err, roErr} {
		if e == nil || !strings.Contains(e.Error(), "key file") || !strings.Contains(e.Error(), "missing") {
			t.Errorf("missing key file: want an error that says the key file is missing, got %v", e)
		}
	}
	// the key file of another archive: not unlocked here, then unlocked
	otherID, otherKey, err := keys.Create(kf, []byte("another passphrase"), cheapKDF)
	if err != nil {
		t.Fatal(err)
	}
	err, roErr = openFails(t, "key file replaced, locked", path)
	for _, e := range []error{err, roErr} {
		if !errors.Is(e, keys.ErrLocked) {
			t.Errorf("replaced key file, key not cached: want keys.ErrLocked, got %v", e)
		}
	}
	if err := keys.Store(otherID, otherKey); err != nil {
		t.Fatal(err)
	}
	err, roErr = openFails(t, "key file replaced, other key unlocked", path)
	if !errors.Is(err, ErrWrongKey) || !errors.Is(roErr, ErrWrongKey) {
		t.Errorf("replaced key file, other key cached: Open %v; OpenReadOnly %v; want ErrWrongKey", err, roErr)
	}
	// a garbage key file
	os.WriteFile(kf, []byte("not json"), 0o600)
	if err, roErr = openFails(t, "garbage key file", path); err == nil || roErr == nil {
		t.Error("garbage key file: no error")
	}
	// the right one back: everything is there
	os.WriteFile(kf, orig, 0o600)
	if err := keys.Store(id, key); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if res, err := checkArchive(st.DB(), readLedgers(ledger)); err != nil {
		t.Fatalf("after the key file was restored (%d batches):\n%v", res.Batches, err)
	}
}

// A connection that is already open keeps its key when the key file is
// replaced under it: its commits go on, and are readable with the original key.
func TestEncryptedKeyFileReplacedWhileOpen(t *testing.T) {
	path, ledger, id, key := encryptedWithData(t, 10, false)
	kf := keys.Path(path)
	orig, _ := os.ReadFile(kf)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	w, err := newDurWriter(st.DB(), "enc", 5)
	if err != nil {
		t.Fatal(err)
	}
	acked := readLedgers(ledger)
	commit := func() {
		seq := w.seq
		if err := w.commit(); err != nil {
			t.Fatalf("commit after the key file was replaced: %v", err)
		}
		acked["enc"] = append(acked["enc"], seq)
	}
	commit()
	os.Remove(kf)
	otherID, otherKey, err := keys.Create(kf, []byte("another passphrase"), cheapKDF)
	if err != nil {
		t.Fatal(err)
	}
	keys.Store(otherID, otherKey)
	before := dirDigest(t, path)
	if st2, err := Open(path); err == nil {
		st2.Close()
		t.Error("a second Open succeeded with a replaced key file")
	} else if !errors.Is(err, ErrWrongKey) {
		t.Errorf("second Open: %v, want ErrWrongKey", err)
	}
	if d := sameDigest(before, dirDigest(t, path)); d != "" {
		t.Errorf("a failed Open while the archive is open changed it: %s", d)
	}
	commit() // the open connection still works
	if res, err := checkArchive(st.DB(), acked); err != nil {
		t.Fatalf("on the open connection (%d batches):\n%v", res.Batches, err)
	}
	st.Close()
	os.WriteFile(kf, orig, 0o600)
	keys.Store(id, key)
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if res, err := checkArchive(st.DB(), acked); err != nil {
		t.Fatalf("with the original key file back (%d batches):\n%v", res.Batches, err)
	}
}

// Damaged ciphertext: flipped bytes in the first page make the archive look
// like one opened with the wrong key (ErrWrongKey: the two cannot be told
// apart), in a later page they are found by integrity_check or a query;
// a file cut short is refused or reported. A failed open never writes.
func TestEncryptedCorruptCiphertext(t *testing.T) {
	seed := durSeed(t)
	rng := mrand.New(mrand.NewSource(seed))
	path, ledger, _, _ := encryptedWithData(t, 60, false)
	if _, err := os.Stat(path + "-wal"); err == nil {
		t.Fatal("a clean close left a -wal")
	}
	pristine, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pages := len(pristine) / 4096
	if pages < 8 || len(pristine)%4096 != 0 {
		t.Fatalf("archive of %d bytes", len(pristine))
	}
	trials := durScale(12, 80)
	var wrongKey, opened, noticed int
	for i := 0; i < trials; i++ {
		b := append([]byte(nil), pristine...)
		var what string
		switch i % 4 {
		case 0: // first page
			off := rng.Intn(4096)
			b[off] ^= 1 << rng.Intn(8)
			what = fmt.Sprintf("flip in page 1 at %d", off)
		case 1, 2: // a later page
			off := 4096 + rng.Intn(len(b)-4096)
			b[off] ^= 1 << rng.Intn(8)
			what = fmt.Sprintf("flip at %d (page %d of %d)", off, off/4096+1, pages)
		case 3: // cut short
			n := rng.Intn(len(b))
			b = b[:n]
			what = fmt.Sprintf("cut to %d of %d bytes", n, len(pristine))
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		before := dirDigest(t, path)
		st, err := Open(path)
		if err != nil {
			if i%4 == 0 && !errors.Is(err, ErrWrongKey) {
				t.Errorf("%s: Open: %v, want ErrWrongKey", what, err)
			}
			if errors.Is(err, ErrWrongKey) {
				wrongKey++
			}
			if d := sameDigest(before, dirDigest(t, path)); d != "" {
				t.Errorf("%s: a failed Open changed the archive: %s", what, d)
			}
			continue
		}
		opened++
		_, cerr := checkArchive(st.DB(), readLedgers(ledger))
		st.Close()
		if i%4 != 0 && cerr == nil && i%4 != 3 {
			t.Errorf("%s: the damage went unnoticed: open and the full check passed", what)
		}
		if cerr != nil {
			noticed++
		}
		if d := sameDigest(before, dirDigest(t, path)); d != "" {
			t.Errorf("%s: opening and checking a damaged archive changed it: %s", what, d)
		}
	}
	os.WriteFile(path, pristine, 0o600)
	t.Logf("%d damaged copies: %d refused with ErrWrongKey, %d opened (of which %d reported by the checks)", trials, wrongKey, opened, noticed)
}
