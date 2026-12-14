package filelock

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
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
	if runtime.GOOS == "windows" {
		t.Skip("a Windows handle is not a small number that is given out again, so a handle left open cannot be seen this way")
	}
	// The system gives a new file the lowest descriptor that is free: when
	// the refused attempts left nothing open, the next file gets the same
	// descriptor as a file opened and closed before them.
	nextDescriptor := func() uintptr {
		f, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		return f.Fd()
	}
	p := filepath.Join(t.TempDir(), "job.lock")
	held, err := Try(p)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	before := nextDescriptor()
	for i := 0; i < 20; i++ {
		if _, err := Try(p); !errors.Is(err, ErrLocked) {
			t.Fatalf("Try %d: %v", i, err)
		}
	}
	if after := nextDescriptor(); after != before {
		t.Errorf("the next free descriptor is %d after 20 refused attempts, %d before: files were left open", after, before)
	}
}

func TestTryReportsAFileItCannotCreate(t *testing.T) {
	l, err := Try(filepath.Join(t.TempDir(), "no-such-folder", "job.lock"))
	if l != nil || !errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrLocked) {
		t.Errorf("lock %v, error %v; want a not-exist error", l, err)
	}
}
