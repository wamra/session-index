package filelock

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestTryIsExclusiveUntilReleased(t *testing.T) {
	p := filepath.Join(t.TempDir(), "job.lock")
	first, err := Try(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("Try must create the file: %v", err)
	}
	// A second holder is refused at once, with the error callers test for.
	if second, err := Try(p); !errors.Is(err, ErrLocked) {
		if second != nil {
			second.Release()
		}
		first.Release()
		t.Fatalf("second Try: %v, want ErrLocked", err)
	}
	// Another file is another lock.
	other, err := Try(filepath.Join(filepath.Dir(p), "other.lock"))
	if err != nil {
		t.Fatalf("a different file: %v", err)
	}
	other.Release()

	first.Release()
	again, err := Try(p)
	if err != nil {
		t.Fatalf("Try after Release: %v", err)
	}
	again.Release()
}

// The holder can keep state in the locked file; it survives the lock.
func TestFileKeepsTheHoldersState(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.lock")
	l, err := Try(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.File().WriteString("pid 42"); err != nil {
		t.Fatal(err)
	}
	l.Release()

	l, err = Try(p)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	b, err := io.ReadAll(l.File())
	if err != nil || string(b) != "pid 42" {
		t.Errorf("state %q, %v", b, err)
	}
}

// A refused Try keeps nothing open: a process that polls a held lock must
// not run out of file descriptors.
func TestRefusedTryLeavesNoFileOpen(t *testing.T) {
	openFiles := func() int {
		entries, err := os.ReadDir("/dev/fd")
		if err != nil {
			t.Skip("this system does not list a process's open files under /dev/fd")
		}
		return len(entries)
	}
	p := filepath.Join(t.TempDir(), "job.lock")
	held, err := Try(p)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	before := openFiles()
	for i := 0; i < 20; i++ {
		if _, err := Try(p); !errors.Is(err, ErrLocked) {
			t.Fatalf("Try %d: %v", i, err)
		}
	}
	if after := openFiles(); after != before {
		t.Errorf("%d files open after 20 refused attempts, %d before", after, before)
	}
}

func TestTryReportsAFileItCannotCreate(t *testing.T) {
	l, err := Try(filepath.Join(t.TempDir(), "no-such-folder", "job.lock"))
	if l != nil || !errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrLocked) {
		t.Errorf("lock %v, error %v; want a not-exist error", l, err)
	}
}
