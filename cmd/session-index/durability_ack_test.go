package main

import (
	"context"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/keys"
	"github.com/wamra/session-index/internal/store"
)

// TestIngestExitZeroIsDurable: the stress tests (stress_test.go) kill ingest
// processes at random and then run a catch-up ingest, which re-reads the
// transcripts, so an acknowledged ingest whose data was lost would be repaired
// and go unnoticed. Here the acknowledgement is the exit status: an
// `ingest --transcript` process that exits 0 has told its caller (a hook,
// a sweep) that the transcript is archived up to the line count the file had
// when the process started. After the run, and before any catch-up, the
// archive must hold at least that many records for every file, in plaintext
// and encrypted form, with other ingests killed around it.
func TestIngestExitZeroIsDurable(t *testing.T) {
	if testing.Short() {
		t.Skip("-short; the stress tests start many processes")
	}
	for _, encrypted := range []bool{false, true} {
		name := "plain"
		if encrypted {
			name = "encrypted"
		}
		t.Run(name, func(t *testing.T) { ackedIngests(t, encrypted) })
	}
}

func ackedIngests(t *testing.T, encrypted bool) {
	window := 6 * time.Second
	if os.Getenv("SI_STRESS_LONG") != "" {
		window = 60 * time.Second
	}
	r := newStressRun(t, 6, 768)
	r.tolerateCkptIO = runtime.GOOS == "windows"
	old := kdfParams
	kdfParams = keys.Params{Time: 1, MemoryKiB: 64, Threads: 1}
	defer func() { kdfParams = old; stdin = os.Stdin }()
	if encrypted {
		if code, _, e := runWith(t, testPass+"\n", "encrypt"); code != 0 {
			t.Fatalf("encrypt: %d %s", code, e)
		}
		st, err := store.Open(r.db)
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
		if s, err := store.Sniff(r.db); err != nil || s != store.FileOpaque {
			t.Fatalf("the archive is not encrypted: %v %v", s, err)
		}
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	stopped := func() bool {
		select {
		case <-stop:
			return true
		default:
			return false
		}
	}
	var amu sync.Mutex
	acked := map[*fixtureFile]int{} // lines the archive owes per file
	var exits0, killedN int
	wg.Add(1)
	go func() { // transcripts grow
		defer wg.Done()
		for !stopped() {
			time.Sleep(time.Duration(5+r.intn(25)) * time.Millisecond)
			f := r.files[r.intn(len(r.files))]
			if err := f.grow(r, 1+r.intn(3), true); err != nil {
				r.fail("grow: %v", err)
			}
		}
	}()
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stopped() {
				f := r.files[r.intn(len(r.files))]
				f.mu.Lock()
				n := len(f.lines) // complete lines on disk when the process starts
				f.mu.Unlock()
				p, err := r.spawn("ingest", "", "ingest", "--transcript", f.path)
				if err != nil {
					r.fail("start ingest: %v", err)
					return
				}
				if r.intn(2) == 0 {
					time.AfterFunc(time.Duration(5+r.intn(120))*time.Millisecond, func() {
						r.mu.Lock()
						if !p.killed && p.cmd.Process.Kill() == nil {
							p.killed = true
							r.kills.Add(1)
						}
						r.mu.Unlock()
					})
				}
				code, _ := r.wait(p)
				if code == 0 {
					amu.Lock()
					exits0++
					if n > acked[f] {
						acked[f] = n
					}
					amu.Unlock()
				} else if code < 0 {
					amu.Lock()
					killedN++
					amu.Unlock()
				}
			}
		}()
	}
	time.Sleep(window)
	close(stop)
	wg.Wait()
	r.killDetached()

	st, err := store.OpenReadOnly(r.db)
	if err != nil {
		t.Fatalf("open the archive after the run: %v", err)
	}
	owed, held := 0, 0
	for _, f := range r.files {
		var have int
		if err := st.DB().QueryRow(`SELECT count(*) FROM records r JOIN files f ON f.id = r.file_id WHERE f.path = ?`, f.path).Scan(&have); err != nil {
			t.Fatal(err)
		}
		owed += acked[f]
		held += have
		if have < acked[f] {
			r.fail("%s: an ingest that exited 0 owed %d lines, the archive holds %d", f.path, acked[f], have)
		}
	}
	st.Close()
	t.Logf("encrypted=%v: %d ingests exited 0, %d were killed; %d lines owed by acknowledged ingests, %d archived before any catch-up (seed %d)", encrypted, exits0, killedN, owed, held, r.seed)
	if exits0 < 5 || owed == 0 {
		r.fail("too little work was acknowledged: %d exits with 0, %d lines owed", exits0, owed)
	}
	// integrity_check and the FTS checks of what is there (no catch-up ran, so
	// lines that were never acknowledged may be missing)
	if s2, err := store.Open(r.db); err != nil {
		r.fail("open the archive: %v", err)
	} else {
		var ic string
		if err := s2.DB().QueryRow(`PRAGMA integrity_check`).Scan(&ic); err != nil || ic != "ok" {
			r.fail("integrity_check: %q %v", ic, err)
		}
		tables, _ := store.FTSTables(context.Background(), s2.DB())
		for _, tbl := range tables {
			if err := store.FTSCommand(context.Background(), s2.DB(), tbl, "integrity-check"); err != nil {
				r.fail("FTS integrity-check %s: %v", tbl, err)
			}
		}
		s2.Close()
	}
	r.report()
}
