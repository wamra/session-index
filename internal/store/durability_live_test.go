package store

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/keys"
)

// TestLiveFileSnapshots copies the archive files of a running writer
// (the production Open, default pragmas) at arbitrary instants, as a file
// copy, a backup tool or a disk image would see them, opens every copy in a
// scratch folder and requires that it opens, passes the full check and holds
// every batch the writer acknowledged before the copy began.
//
// A file copy is not atomic: a checkpoint that runs during the copy leaves a
// main file and a -wal from different moments, which is damage the copier
// caused. Those copies are told apart (the main file's size and mtime, or the
// first block of the -wal, changed while copying) and counted as inconclusive;
// no claim is made about them, and the test fails if more than a quarter are.
// Copies made while only appends to the -wal happened (the normal case: the
// copy sees a valid prefix, possibly with a half-written last frame) are
// conclusive, with and without the -shm copied along (a copied -shm is a
// stale hint SQLite must validate). The strict power-loss claims are in
// TestCrashImages, which does not depend on copy timing.
func TestLiveFileSnapshots(t *testing.T) {
	if testing.Short() {
		t.Skip("-short; starts a process")
	}
	if runtime.GOOS == "windows" {
		t.Skip("open database files are not copied in this test on Windows (the copy is not portable there)")
	}
	forEncryption(t, func(t *testing.T, enc bool) {
		seed := durSeed(t)
		rng := rand.New(rand.NewSource(seed))
		path := durArchive(t, enc)
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
		dir := filepath.Dir(path)
		ledger := filepath.Join(dir, "live.ledger")
		secs := durScale(6, 60)
		ps := newDurProcs(t)
		w := ps.start("writer", "SI_DUR_PATH="+path, "SI_DUR_ID=live", "SI_DUR_LEDGER="+ledger,
			"SI_DUR_SEED="+strconv.FormatInt(seed, 10), "SI_DUR_MAXSECS="+strconv.Itoa(secs+30), "SI_DUR_PAUSEMS=15")
		defer ps.kill(w)
		// wait for the first acknowledged batches
		for i := 0; readLedgers(ledger).total() < 5; i++ {
			if i > 1000 {
				t.Fatal("the writer acknowledged nothing")
			}
			sleepMs(10)
		}
		blockLen := 4096
		fingerprint := func() (string, error) {
			fi, err := os.Stat(path)
			if err != nil {
				return "", err
			}
			f, err := os.Open(path + "-wal")
			if err != nil {
				return fmt.Sprintf("%d/%d/nowal", fi.Size(), fi.ModTime().UnixNano()), nil
			}
			defer f.Close()
			b := make([]byte, blockLen)
			n, _ := f.ReadAt(b, 0)
			return fmt.Sprintf("%d/%d/%x", fi.Size(), fi.ModTime().UnixNano(), b[:n]), nil
		}
		end := time.Now().Add(time.Duration(secs) * time.Second)
		var attempts, raced, conclusive, withSHM, maxAcked int
		for time.Now().Before(end) {
			attempts++
			acked := readLedgers(ledger)
			pre, err := fingerprint()
			if err != nil {
				t.Fatal(err)
			}
			snap := filepath.Join(t.TempDir(), "s")
			os.MkdirAll(snap, 0o700)
			sp := filepath.Join(snap, "archive.sqlite")
			useSHM := rng.Intn(3) == 0
			copyLive(t, path, sp)
			if useSHM {
				copyLive(t, path+"-shm", sp+"-shm")
			}
			copyLive(t, path+"-wal", sp+"-wal")
			post, _ := fingerprint()
			if pre != post {
				raced++
				sleepMs(rng.Intn(40))
				continue
			}
			if enc {
				copyFile(t, keys.Path(path), keys.Path(sp))
			}
			conclusive++
			if useSHM {
				withSHM++
			}
			if acked.total() > maxAcked {
				maxAcked = acked.total()
			}
			desc := fmt.Sprintf("snapshot %d (%d acknowledged before it, shm=%v, seed %d)", attempts, acked.total(), useSHM, seed)
			s2, err := Open(sp)
			if err != nil {
				t.Errorf("%s: open: %v", desc, err)
				continue
			}
			if res, err := checkArchive(s2.DB(), acked); err != nil {
				t.Errorf("%s: %d whole batches:\n%v", desc, res.Batches, err)
			}
			s2.Close()
			if t.Failed() {
				break
			}
			sleepMs(rng.Intn(60))
		}
		t.Logf("%d copies: %d conclusive (%d with the -shm), %d inconclusive because a checkpoint overlapped the copy; up to %d acknowledged batches checked", attempts, conclusive, withSHM, raced, maxAcked)
		if conclusive < 10 {
			t.Errorf("only %d conclusive copies", conclusive)
		}
		if raced*4 > attempts {
			t.Errorf("%d of %d copies were inconclusive (more than a quarter)", raced, attempts)
		}
	})
}

// copyLive copies a file that another process may be writing; a file that
// does not exist is skipped.
func copyLive(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, bytes.Clone(b), 0o600); err != nil {
		t.Fatal(err)
	}
}
