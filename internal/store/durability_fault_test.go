package store

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3"
)

// Fault injection through the recording VFS (durability_vfs_test.go): the
// driver allows registering a VFS that wraps the OS one, so write errors,
// short (torn) writes, ENOSPC and fsync failures can be injected at the exact
// file operation, below the Adiantum layer for an encrypted archive.
//
// For every scenario:
//   - a commit during which a fault fired must return an error (an I/O error
//     is never swallowed into an acknowledgement); nothing panics or hangs;
//   - after the connection is closed and the archive is opened again without
//     the injector, it passes integrity_check and the FTS checks, holds only
//     whole batches, and holds every batch whose commit returned success.
//
// Not claimed: that the failed batches are absent (a commit that failed at the
// fsync may well be on the disk), or what the connection that saw the fault
// does afterwards (it is logged).

type faultScenario struct {
	name       string
	target     string // "commit" or "checkpoint"
	match      func(op *ioOp) bool
	after      int // matching operations that succeed before the faults start
	persistent bool
	fault      func(op *ioOp, k int) *ioFault // k counts the faults so far
}

var errInjectedIO = errors.New("injected I/O error")

func walWrite(op *ioOp) bool { return op.file == "-wal" && op.kind == opWrite }

var faultScenarios = []faultScenario{
	{name: "write-errors-after-8-wal-writes", target: "commit", match: walWrite, after: 8, persistent: true,
		fault: func(op *ioOp, k int) *ioFault { return &ioFault{err: errInjectedIO} }},
	{name: "short-write-then-errors", target: "commit", match: walWrite, after: 8, persistent: true,
		fault: func(op *ioOp, k int) *ioFault {
			if k == 0 {
				return &ioFault{err: errInjectedIO, n: len(op.data) / 2} // half a page reaches the disk
			}
			return &ioFault{err: errInjectedIO}
		}},
	{name: "single-torn-write", target: "commit", match: walWrite, after: 5, persistent: false,
		fault: func(op *ioOp, k int) *ioFault { return &ioFault{err: errInjectedIO, n: len(op.data) / 3} }},
	{name: "enospc-on-wal", target: "commit", match: walWrite, after: 12, persistent: true,
		fault: func(op *ioOp, k int) *ioFault { return &ioFault{err: sqlite3.FULL} }},
	{name: "enospc-on-wal-and-main", target: "commit", persistent: true, after: 12,
		match: func(op *ioOp) bool { return op.kind == opWrite && (op.file == "-wal" || op.file == "") },
		fault: func(op *ioOp, k int) *ioFault { return &ioFault{err: sqlite3.FULL} }},
	{name: "wal-fsync-failure", target: "commit", persistent: true, after: 3,
		match: func(op *ioOp) bool { return op.file == "-wal" && op.kind == opSync },
		fault: func(op *ioOp, k int) *ioFault { return &ioFault{err: errInjectedIO} }},
	{name: "main-file-fsync-failure-during-checkpoint", target: "checkpoint", persistent: true,
		match: func(op *ioOp) bool { return op.file == "" && op.kind == opSync },
		fault: func(op *ioOp, k int) *ioFault { return &ioFault{err: errInjectedIO} }},
	{name: "main-file-write-failure-during-checkpoint", target: "checkpoint", persistent: true,
		match: func(op *ioOp) bool { return op.file == "" && op.kind == opWrite },
		fault: func(op *ioOp, k int) *ioFault { return &ioFault{err: errInjectedIO, n: 100} }},
}

func TestFaultInjection(t *testing.T) {
	forEncryption(t, func(t *testing.T, enc bool) {
		for _, sc := range faultScenarios {
			t.Run(sc.name, func(t *testing.T) { runFault(t, enc, sc) })
		}
	})
}

// within runs fn and fails the test when it panics or takes longer than 30 s.
func within(t *testing.T, what string, fn func() error) error {
	t.Helper()
	res := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				res <- fmt.Errorf("panic: %v", r)
			}
		}()
		res <- fn()
	}()
	select {
	case err := <-res:
		if err != nil && len(err.Error()) >= 6 && err.Error()[:6] == "panic:" {
			t.Fatalf("%s: %v", what, err)
		}
		return err
	case <-time.After(30 * time.Second):
		t.Fatalf("%s: still running after 30 s (hang)", what)
		return nil
	}
}

func runFault(t *testing.T, enc bool, sc faultScenario) {
	seed := durSeed(t)
	path := durArchive(t, enc)
	ctl := &ioCtl{}
	db, err := openRecorded(path, ctl, "WAL", enc)
	if err != nil {
		t.Fatal(err)
	}
	w, err := newDurWriter(db, "flt", seed)
	if err != nil {
		t.Fatal(err)
	}
	acked := durAck{}
	commit := func() (seq int, err error) {
		seq = w.seq
		err = within(t, fmt.Sprintf("commit of batch %d", seq), w.commit)
		if err == nil {
			acked["flt"] = append(acked["flt"], seq)
		}
		return
	}
	for i := 0; i < 20; i++ {
		if _, err := commit(); err != nil {
			t.Fatalf("clean batch %d: %v", i, err)
		}
	}
	// arm the injector
	var seen, faults int
	fired := false
	ctl.mu.Lock()
	ctl.hook = func(op *ioOp) *ioFault {
		if !sc.match(op) {
			return nil
		}
		seen++
		if seen <= sc.after || (faults > 0 && !sc.persistent) {
			return nil
		}
		fired = true
		f := sc.fault(op, faults)
		faults++
		return f
	}
	ctl.mu.Unlock()
	armed := func() bool { ctl.mu.Lock(); defer ctl.mu.Unlock(); return fired }
	failed := 0
	switch sc.target {
	case "commit":
		for i := 0; i < 12; i++ {
			before := armed()
			seq, err := commit()
			now := armed()
			if err != nil {
				failed++
				if err.Error() == "" {
					t.Errorf("batch %d: empty error", seq)
				}
			}
			if now && err == nil && !(sc.persistent == false && before) {
				// A fault fired while this batch committed and it still
				// reports success. (With a one-shot fault, batches after the
				// fault legitimately succeed.)
				if !before || sc.persistent {
					t.Errorf("batch %d: commit returned nil although an injected fault fired during or before it", seq)
				}
			}
			if before && sc.persistent && err == nil {
				t.Errorf("batch %d: commit succeeded with the fault still in force", seq)
			}
		}
	case "checkpoint":
		// grow the WAL first (no automatic checkpoint has happened with 20 small batches)
		err := within(t, "checkpoint", func() error {
			_, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
			return err
		})
		if !armed() {
			t.Fatalf("the fault never fired: the checkpoint did not reach the file operation")
		}
		if err == nil {
			t.Errorf("wal_checkpoint(TRUNCATE) returned nil although %d injected faults hit it", faults)
		}
		failed++
		// the committed batches must still be readable on the same connection
		for i := 0; i < 3; i++ {
			commit()
		}
	}
	if !armed() {
		t.Fatalf("the injected fault never fired (%d matching operations seen)", seen)
	}
	if failed == 0 {
		t.Fatalf("no statement failed although %d faults were injected", faults)
	}
	// the injector is removed: the same connection may recover or not (logged)
	ctl.mu.Lock()
	ctl.hook = nil
	ctl.mu.Unlock()
	recovered := 0
	for i := 0; i < 5; i++ {
		if _, err := commit(); err == nil {
			recovered++
		}
	}
	cerr := within(t, "close", db.Close)
	t.Logf("%d faults injected after %d matching operations, %d statements failed; %d of 5 later batches succeeded on the same connection; close: %v; %d batches acknowledged",
		faults, sc.after, failed, recovered, cerr, len(acked["flt"]))

	// reopen without the injector
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open after the faults: %v", err)
	}
	defer st.Close()
	res, err := checkArchive(st.DB(), acked)
	if err != nil {
		t.Fatalf("after the faults (%d whole batches, %d acknowledged):\n%v", res.Batches, len(acked["flt"]), err)
	}
	if res.Batches < len(acked["flt"]) || res.Batches > w.seq {
		t.Errorf("%d whole batches present, %d acknowledged, %d attempted", res.Batches, len(acked["flt"]), w.seq)
	}
	// and it takes writes again
	w2, err := newDurWriter(st.DB(), "flt2", seed)
	if err == nil {
		err = w2.commit()
	}
	if err != nil {
		t.Errorf("write after reopening: %v", err)
	}
}
