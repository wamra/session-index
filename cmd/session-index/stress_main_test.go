package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/filelock"
)

// The stress tests (stress_test.go) start real OS processes: they re-execute
// this test binary with stressChildEnv set, and TestMain then runs the
// session-index command line (run) instead of the tests. A child that a
// child starts (the detached `embed` of a hook) inherits the environment and
// runs the command line too.
const (
	stressChildEnv   = "SI_STRESS_CHILD"   // "1" in a stress child
	stressScratchEnv = "SI_STRESS_SCRATCH" // the scratch folder; the archive must be inside it
	stressPidsEnv    = "SI_STRESS_PIDS"    // folder of <pid>.pid files, each locked while its process lives
)

// stressChildSetup runs in a stress child before the command line, for
// scenario-specific test seams (registered by init functions).
var stressChildSetup []func()

// TestMain pins the capacity preset to custom for the whole test binary
// (stress children inherit it), so no test depends on how much RAM the host
// has: auto would pick lite on a small machine and switch summaries off. A test
// that wants a preset sets SESSION_INDEX_PRESET itself (see presets_cli_test.go).
func TestMain(m *testing.M) {
	os.Setenv("SESSION_INDEX_PRESET", "custom")
	if os.Getenv(stressChildEnv) == "1" {
		os.Exit(stressChild(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func stressChild(args []string) int {
	scratch, db := os.Getenv(stressScratchEnv), os.Getenv("SESSION_INDEX_DB")
	if scratch == "" || db == "" || !pathWithin(scratch, db) {
		fmt.Fprintf(os.Stderr, "stress child: refusing to run: SESSION_INDEX_DB %q is not inside the scratch folder %q\n", db, scratch)
		return 3
	}
	if d := os.Getenv(stressPidsEnv); d != "" {
		// The lock tells the parent this process is alive (the OS drops it
		// when the process dies, however it dies), so the parent can find
		// and kill detached processes without risking a reused pid.
		// The parent may hold it for a moment while it checks a new file.
		p := filepath.Join(d, fmt.Sprintf("%d.pid", os.Getpid()))
		for i := 0; i < 100; i++ {
			lk, err := filelock.Try(p)
			if err == nil {
				lk.File().WriteString(strings.Join(args, " "))
				defer func() { lk.Release(); os.Remove(p) }()
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	for _, f := range stressChildSetup {
		f()
	}
	return run(args, os.Stdout, os.Stderr)
}

// pathWithin reports whether p is inside dir.
func pathWithin(dir, p string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(p))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
