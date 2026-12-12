package store

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// Process-kill durability. The stress tests of cmd/session-index kill hook
// processes at random, but then run a catch-up ingest that re-reads the
// transcripts, so an acknowledged write that was lost would be written
// again and go unnoticed. Here nothing re-creates data: a writer appends
// "writer seq" to its ledger file only after its commit returned, and after
// the kill every ledger entry must be in the archive.
//
// A killed process is a process crash, not a power cut: the operating system
// keeps what the process had written, so these tests do not exercise fsync
// (the crash-image tests, durability_image_test.go, do).

// durRoundsBudget is how long a ledger test keeps starting rounds.
func durRoundsBudget() time.Duration {
	return time.Duration(durScale(5, 90)) * time.Second
}

// TestAckedWritesSurviveKill: writer processes insert batches and are
// SIGKILLed at random times, in rounds on one growing archive.
func TestAckedWritesSurviveKill(t *testing.T) {
	if testing.Short() {
		t.Skip("-short; starts processes")
	}
	forEncryption(t, func(t *testing.T, enc bool) {
		runKillRounds(t, enc, killRoundsCfg{writers: 3, readers: 1})
	})
}

// TestAckedWritesSurviveKillDuringCheckpoints is the same with processes that
// run PRAGMA wal_checkpoint(TRUNCATE) in a loop and readers that scan the
// newest rows (checking their hashes), all killed at random.
func TestAckedWritesSurviveKillDuringCheckpoints(t *testing.T) {
	if testing.Short() {
		t.Skip("-short; starts processes")
	}
	forEncryption(t, func(t *testing.T, enc bool) {
		runKillRounds(t, enc, killRoundsCfg{writers: 2, readers: 2, checkpointers: 2, noAutoCkpt: true})
	})
}

type killRoundsCfg struct {
	writers, readers, checkpointers int
	noAutoCkpt                      bool // writers never checkpoint themselves
}

func runKillRounds(t *testing.T, enc bool, cfg killRoundsCfg) {
	seed := durSeed(t)
	rng := rand.New(rand.NewSource(seed))
	path := durArchive(t, enc)
	ledgers := filepath.Join(filepath.Dir(path), "ledgers")
	os.MkdirAll(ledgers, 0o700)
	// create the archive (and the files rows) once, so every child opens an existing one
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if s, _ := Sniff(path); enc != (s == FileOpaque) {
		t.Fatalf("archive state %v, encrypted=%v", s, enc)
	}
	ps := newDurProcs(t)
	end := time.Now().Add(durRoundsBudget())
	kills, round, lastCommitted := 0, 0, 0
	for ; round < 4 || time.Now().Before(end); round++ {
		var procs, writers []*durProc
		for i := 0; i < cfg.writers; i++ {
			id := fmt.Sprintf("r%dw%d", round, i)
			env := []string{"SI_DUR_PATH=" + path, "SI_DUR_ID=" + id, "SI_DUR_LEDGER=" + filepath.Join(ledgers, id+".ledger"),
				"SI_DUR_SEED=" + strconv.FormatInt(seed+int64(round*100+i), 10), "SI_DUR_MAXSECS=60"}
			if cfg.noAutoCkpt {
				env = append(env, "SI_DUR_NOAUTOCKPT=1")
			}
			p := ps.start("writer", env...)
			writers = append(writers, p)
			procs = append(procs, p)
		}
		for i := 0; i < cfg.readers; i++ {
			procs = append(procs, ps.start("reader", "SI_DUR_PATH="+path, "SI_DUR_MAXSECS=60"))
		}
		for i := 0; i < cfg.checkpointers; i++ {
			procs = append(procs, ps.start("checkpointer", "SI_DUR_PATH="+path, "SI_DUR_MAXSECS=60", "SI_DUR_SEED="+strconv.Itoa(i)))
		}
		// kill at random times, 150 ms to 750 ms after start
		for range procs {
			sleepMs(rng.Intn(150))
		}
		sleepMs(150 + rng.Intn(600))
		for _, i := range rng.Perm(len(procs)) {
			ps.kill(procs[i])
			kills++
			sleepMs(rng.Intn(30))
		}
		for _, p := range procs {
			if code, out := ps.wait(p); code > 0 {
				t.Errorf("round %d: a helper process exited %d on its own: %s", round, code, tailStr(out, 500))
			}
		}
		for _, w := range writers {
			if code, out := ps.wait(w); code > 0 {
				t.Errorf("round %d: writer exited %d: %s", round, code, tailStr(out, 500))
			}
		}
		// verify with the production open
		st, err := Open(path)
		if err != nil {
			t.Fatalf("round %d: open after the kills: %v", round, err)
		}
		acked := readLedgers(ledgerPaths(ledgers)...)
		res, err := checkArchive(st.DB(), acked)
		st.Close()
		if err != nil {
			t.Fatalf("round %d (seed %d): %d acknowledged batches in ledgers, %d whole batches in the archive:\n%v", round, seed, acked.total(), res.Batches, err)
		}
		lastCommitted = acked.total()
		if t.Failed() {
			break
		}
	}
	if lastCommitted == 0 {
		t.Fatalf("no batch was acknowledged in %d rounds: the writers did no work", round)
	}
	t.Logf("%d rounds, %d processes killed, %d acknowledged batches all present, integrity_check and FTS checks clean after every round", round, kills, lastCommitted)
}

func tailStr(s string, n int) string {
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

// TestLeftoverLargeWALReplayedThenCheckpointed: a writer with automatic
// checkpoints off leaves a large -wal when it is killed. The next open
// replays it (every acknowledged batch present), a checkpoint folds it into
// the main file and leaves the -wal empty or gone, and the data is still
// there afterwards. Two processes open the left-over state at the same time.
func TestLeftoverLargeWALReplayedThenCheckpointed(t *testing.T) {
	if testing.Short() {
		t.Skip("-short; starts processes")
	}
	forEncryption(t, func(t *testing.T, enc bool) {
		seed := durSeed(t)
		path := durArchive(t, enc)
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
		dir := filepath.Dir(path)
		ps := newDurProcs(t)
		done := filepath.Join(dir, "done")
		batches := durScale(400, 2000)
		p := ps.start("writer", "SI_DUR_PATH="+path, "SI_DUR_ID=big", "SI_DUR_LEDGER="+filepath.Join(dir, "big.ledger"),
			"SI_DUR_SEED="+strconv.FormatInt(seed, 10), "SI_DUR_NOAUTOCKPT=1", "SI_DUR_COUNT="+strconv.Itoa(batches),
			"SI_DUR_DONE="+done, "SI_DUR_HOLD=1", "SI_DUR_MAXSECS=120")
		deadline := time.Now().Add(100 * time.Second)
		for {
			if _, err := os.Stat(done); err == nil {
				break
			}
			if time.Now().After(deadline) {
				_, out := ps.wait(p)
				t.Fatalf("the writer did not finish %d batches in time: %s", batches, tailStr(out, 400))
			}
			sleepMs(20)
		}
		ps.kill(p)
		fi, err := os.Stat(path + "-wal")
		if err != nil {
			t.Fatalf("no -wal left by the killed writer: %v", err)
		}
		if fi.Size() < 1<<20 {
			t.Fatalf("left-over -wal is only %d bytes; the test needs a large one", fi.Size())
		}
		t.Logf("left-over -wal: %d bytes for %d batches", fi.Size(), batches)

		// two processes open the hot state at once
		ledger := filepath.Join(dir, "big.ledger")
		a := ps.start("open", "SI_DUR_PATH="+path, "SI_DUR_LEDGERS="+ledger, "SI_DUR_MAXSECS=60")
		b := ps.start("open", "SI_DUR_PATH="+path, "SI_DUR_LEDGERS="+ledger, "SI_DUR_MAXSECS=60")
		for _, p := range []*durProc{a, b} {
			if code, out := ps.wait(p); code != 0 {
				t.Fatalf("concurrent open of the left-over WAL: exit %d: %s", code, tailStr(out, 600))
			}
		}
		// and in this process: replay, checkpoint, check again
		st, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		acked := readLedgers(ledger)
		if acked.total() != batches {
			t.Fatalf("ledger has %d entries, want %d", acked.total(), batches)
		}
		if _, err := checkArchive(st.DB(), acked); err != nil {
			t.Fatalf("after replay:\n%v", err)
		}
		if err := st.Checkpoint(); err != nil {
			t.Fatalf("checkpoint: %v", err)
		}
		if fi, err := os.Stat(path + "-wal"); err == nil && fi.Size() != 0 {
			t.Fatalf("-wal is %d bytes after wal_checkpoint(TRUNCATE)", fi.Size())
		}
		if _, err := checkArchive(st.DB(), acked); err != nil {
			t.Fatalf("after the checkpoint:\n%v", err)
		}
		st.Close()
		// with the -wal gone the main file alone holds everything
		os.Remove(path + "-wal")
		os.Remove(path + "-shm")
		st, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close() // Windows cannot remove the temp folder while it is open
		if res, err := checkArchive(st.DB(), acked); err != nil || res.Batches != batches {
			t.Fatalf("main file alone after the checkpoint: %d batches, %v", res.Batches, err)
		}
	})
}
