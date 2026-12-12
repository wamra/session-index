package store

import (
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/wamra/session-index/internal/keys"
)

// TestWALDamage: the archive after an unclean stop (a killed writer leaves a
// -wal holding acknowledged batches on top of a checkpointed main file) with
// the -wal then damaged the way a failing disk or a full volume could:
//
//	truncated at a random byte offset     (a torn file extension)
//	truncated at a frame boundary
//	bytes zeroed or flipped in the last frame
//	a byte flipped in a random frame
//	the first bytes of the -wal zeroed    (a damaged WAL header)
//	the -wal deleted
//
// Required: the archive opens, passes integrity_check and the FTS checks, holds
// only whole batches that form a prefix of what was written, never loses a
// batch that was checkpointed before the crash, and takes new writes.
// Where the damage removes frames, the acknowledged batches in them are lost
// by design (SQLite replays the valid prefix of a WAL); the test logs how many
// and asserts consistency only. Deleting a non-empty -wal loses every batch
// that was not checkpointed: that is how SQLite behaves, not a defect.
//
// A -wal of an encrypted archive that is cut at a byte offset that is not a
// multiple of the 4096-byte cipher block makes the open fail with "disk I/O
// error" in this version of the driver (plaintext recovers); see walDamage.
func TestWALDamage(t *testing.T) {
	if testing.Short() {
		t.Skip("-short; starts processes")
	}
	forEncryption(t, walDamage)
}

const (
	walFrameSize = 24 + 4096
	walHeader    = 32
)

func walDamage(t *testing.T, enc bool) {
	seed := durSeed(t)
	rng := rand.New(rand.NewSource(seed))
	path := durArchive(t, enc)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	dir := filepath.Dir(path)
	ps := newDurProcs(t)
	const checkpointed, inWAL = 30, 40
	ledger := filepath.Join(dir, "dmg.ledger")
	base := []string{"SI_DUR_PATH=" + path, "SI_DUR_ID=dmg", "SI_DUR_LEDGER=" + ledger, "SI_DUR_MAXSECS=120"}
	// phase 1: a clean run; its close checkpoints everything into the main file
	p := ps.start("writer", append(base, "SI_DUR_COUNT="+strconv.Itoa(checkpointed), "SI_DUR_SEED=1")...)
	if code, out := ps.wait(p); code != 0 {
		t.Fatalf("phase 1: exit %d: %s", code, out)
	}
	// phase 2: no checkpoints, killed while open
	done := filepath.Join(dir, "done")
	p = ps.start("writer", append(base, "SI_DUR_COUNT="+strconv.Itoa(inWAL), "SI_DUR_SEED=2", "SI_DUR_NOAUTOCKPT=1", "SI_DUR_DONE="+done, "SI_DUR_HOLD=1")...)
	for i := 0; ; i++ {
		if _, err := os.Stat(done); err == nil {
			break
		}
		if i > 4000 {
			t.Fatalf("phase 2 did not finish")
		}
		sleepMs(20)
	}
	ps.kill(p)
	walSize := fileSize(t, path+"-wal")
	if walSize < inWAL*walFrameSize {
		t.Fatalf("the left-over -wal has %d bytes, want at least %d", walSize, inWAL*walFrameSize)
	}
	pristine := filepath.Join(dir, "pristine")
	os.MkdirAll(pristine, 0o700)
	for _, s := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(path + s); err == nil {
			copyFile(t, path+s, filepath.Join(pristine, "archive.sqlite"+s))
		}
	}
	acked := readLedgers(ledger)
	if acked.total() != checkpointed+inWAL {
		t.Fatalf("ledger has %d entries, want %d", acked.total(), checkpointed+inWAL)
	}
	mainSum := fileSum(t, filepath.Join(pristine, "archive.sqlite"))

	kinds := []string{"truncate-anywhere", "truncate-frame-boundary", "zero-last-frame", "flip-last-frame", "flip-random-frame", "zero-header", "delete-wal", "delete-shm"}
	rounds := durScale(6, 40)
	counts := map[string]int{}
	lost := map[string]int{}
	var unalignedFail int
	for round := 0; round < rounds; round++ {
		for _, kind := range kinds {
			work := filepath.Join(t.TempDir(), "w")
			os.MkdirAll(work, 0o700)
			wp := filepath.Join(work, "archive.sqlite")
			for _, s := range []string{"", "-wal", "-shm"} {
				if _, err := os.Stat(filepath.Join(pristine, "archive.sqlite"+s)); err == nil {
					copyFile(t, filepath.Join(pristine, "archive.sqlite"+s), wp+s)
				}
			}
			if enc {
				copyFile(t, keys.Path(path), keys.Path(wp))
			}
			desc, aligned := damageWAL(t, wp+"-wal", kind, rng, walSize)
			if kind == "delete-wal" {
				os.Remove(wp + "-wal")
			}
			if kind == "delete-shm" {
				os.Remove(wp + "-shm")
			}
			label := fmt.Sprintf("%s (%s), seed %d round %d", kind, desc, seed, round)
			st, err := Open(wp)
			if err != nil {
				if enc && !aligned {
					// known limit of the encrypted WAL (see the test comment): nothing may
					// be touched, and the archive opens again once the -wal is removed
					unalignedFail++
					if got := fileSum(t, wp); got != mainSum {
						t.Errorf("%s: a failed open changed the main file", label)
					}
					os.Remove(wp + "-wal")
					os.Remove(wp + "-shm")
					if st2, err2 := Open(wp); err2 != nil {
						t.Errorf("%s: open %v; and after removing the -wal: %v", label, err, err2)
					} else {
						st2.Close()
					}
					continue
				}
				t.Errorf("%s: open: %v", label, err)
				continue
			}
			res, err := checkArchive(st.DB(), nil)
			if err != nil {
				t.Errorf("%s: %d whole batches:\n%v", label, res.Batches, err)
				st.Close()
				continue
			}
			var maxLine int
			st.DB().QueryRow(`SELECT COALESCE(max(line_no), 0) FROM records`).Scan(&maxLine)
			if res.Batches != maxLine/batchRecs {
				t.Errorf("%s: %d whole batches but the newest is %d: the batches are not a prefix", label, res.Batches, maxLine/batchRecs)
			}
			if res.Batches < checkpointed {
				t.Errorf("%s: only %d batches survive, %d were checkpointed before the crash", label, res.Batches, checkpointed)
			}
			if kind == "delete-shm" && res.Batches != checkpointed+inWAL {
				t.Errorf("%s: deleting only the -shm lost %d batches", label, checkpointed+inWAL-res.Batches)
			}
			counts[kind]++
			lost[kind] += checkpointed + inWAL - res.Batches
			w, err := newDurWriter(st.DB(), "dmg", 99)
			if err == nil {
				err = w.commit()
			}
			if err != nil {
				t.Errorf("%s: write after recovery: %v", label, err)
			}
			st.Close()
		}
	}
	for _, kind := range kinds {
		if counts[kind] > 0 {
			t.Logf("%-24s %3d opened and consistent; acknowledged batches lost: %d total (%.1f per run, of %d in the WAL)", kind, counts[kind], lost[kind], float64(lost[kind])/float64(counts[kind]), inWAL)
		}
	}
	if enc {
		t.Logf("encrypted: %d WAL files cut at a byte offset that is not a multiple of 4096 could not be opened (known limit)", unalignedFail)
	}
}

// damageWAL damages the -wal at path and describes it. aligned is false for a
// truncation to a length that is not a multiple of the cipher block.
func damageWAL(t *testing.T, wal, kind string, rng *rand.Rand, size int64) (desc string, aligned bool) {
	t.Helper()
	aligned = true
	switch kind {
	case "truncate-anywhere":
		n := rng.Int63n(size + 1)
		if err := os.Truncate(wal, n); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("to %d of %d bytes", n, size), n%4096 == 0
	case "truncate-frame-boundary":
		frames := (size - walHeader) / walFrameSize
		n := int64(walHeader) + rng.Int63n(frames+1)*walFrameSize
		if err := os.Truncate(wal, n); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("to %d of %d bytes", n, size), n%4096 == 0
	case "zero-last-frame", "flip-last-frame":
		f, err := os.OpenFile(wal, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		start := size - walFrameSize
		n := 1 + rng.Intn(64)
		off := start + rng.Int63n(walFrameSize-int64(n))
		buf := make([]byte, n)
		if kind == "flip-last-frame" {
			f.ReadAt(buf, off)
			for i := range buf {
				buf[i] ^= byte(1 << rng.Intn(8))
			}
		}
		if _, err := f.WriteAt(buf, off); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d bytes at %d", n, off), true
	case "flip-random-frame":
		f, err := os.OpenFile(wal, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		off := rng.Int63n(size)
		b := make([]byte, 1)
		f.ReadAt(b, off)
		b[0] ^= 1 << rng.Intn(8)
		f.WriteAt(b, off)
		return fmt.Sprintf("one byte at %d", off), true
	case "zero-header":
		f, err := os.OpenFile(wal, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		n := 1 + rng.Intn(walHeader)
		f.WriteAt(make([]byte, n), 0)
		return fmt.Sprintf("first %d bytes", n), true
	}
	return "", true
}

func fileSize(t *testing.T, p string) int64 {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func fileSum(t *testing.T, p string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}
