package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cucumber/godog"
)

// jwBoth holds what two runs at the same time left.
var jwBoth [2]cliResult

func concurrencySteps(sc *godog.ScenarioContext) {
	var child struct {
		code int
		out  string
	}

	sc.Step(`^the model server takes (\d+) seconds for every request$`, func(n int) error {
		d := time.Duration(n) * time.Second
		bw.mu.Lock()
		bw.chatDelay = d
		bw.mu.Unlock()
		jw.mu.Lock()
		jw.embedWait = d
		jw.mu.Unlock()
		return nil
	})
	sc.Step(`^the model server answers at once again$`, func() error {
		bw.mu.Lock()
		bw.chatDelay = 0
		bw.mu.Unlock()
		jw.mu.Lock()
		jw.embedWait = 0
		jw.mu.Unlock()
		return nil
	})
	sc.Step(`^"([^"]+)" runs as its own process and gets (SIGINT|SIGTERM) once the model server has its first request$`, func(line, sig string) error {
		if runtime.GOOS == "windows" {
			fmt.Fprintln(os.Stderr, "SKIP: Windows cannot send SIGINT or SIGTERM to another process")
			return godog.ErrSkip
		}
		kind := map[string]string{"summarize": "chat", "embed": "embed"}[strings.Fields(line)[0]]
		before := bw.oll.count(kind)
		cmd, err := childCmd(childArgs{args: strings.Fields(line)})
		if err != nil {
			return err
		}
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			return err
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		deadline := time.Now().Add(20 * time.Second)
		for bw.oll.count(kind) == before {
			if time.Now().After(deadline) {
				cmd.Process.Kill()
				<-done
				return fmt.Errorf("the model server never got a %s request; the process printed %q", kind, out.String())
			}
			select {
			case err := <-done:
				return fmt.Errorf("the process ended (%v) before the model server got a request: %q", err, out.String())
			case <-time.After(20 * time.Millisecond):
			}
		}
		if err := cmd.Process.Signal(signalNamed(sig)); err != nil {
			return err
		}
		select {
		case err := <-done:
			child.code, child.out = 0, out.String()
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				child.code = ee.ExitCode()
			} else if err != nil {
				return err
			}
		case <-time.After(20 * time.Second):
			cmd.Process.Kill()
			<-done
			return fmt.Errorf("the process did not stop within 20 s of %s: %q", sig, out.String())
		}
		return nil
	})
	sc.Step(`^that process exits with code (\d+)$`, func(want int) error {
		if child.code != want {
			return fmt.Errorf("the process exited %d, want %d: %s", child.code, want, child.out)
		}
		return nil
	})

	sc.Step(`^two sweeps run at the same time$`, func() error {
		return atOnce(childArgs{args: []string{"sweep"}}, childArgs{args: []string{"sweep"}})
	})
	sc.Step(`^the hook ingests it while a sweep runs$`, func() error {
		hook := fmt.Sprintf(`{"session_id":%q,"transcript_path":%q}`, tsid, bw.transcript)
		return atOnce(childArgs{args: []string{"ingest", "--stdin-hook"}, stdin: hook}, childArgs{args: []string{"sweep"}})
	})
	sc.Step(`^both exit with code (\d+)$`, func(want int) error {
		for _, r := range jwBoth {
			if err := r.exitIs(want); err != nil {
				return err
			}
		}
		return nil
	})
}

// childArgs is one command line for a separate process, with its standard input.
type childArgs struct {
	args  []string
	stdin string
}

// childCmd is the test binary set up to run the command line as a stress
// child (stress_main_test.go); the archive must lie inside the scratch folder.
func childCmd(a childArgs) (*exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(self, a.args...)
	cmd.Env = append(os.Environ(), stressChildEnv+"=1", stressScratchEnv+"="+filepath.Dir(filepath.Dir(dbPath())))
	cmd.Stdin = strings.NewReader(a.stdin)
	return cmd, nil
}

// atOnce starts each command line as its own process, all at the same time,
// waits for all of them and keeps what they left in jwBoth.
func atOnce(runs ...childArgs) error {
	var wg sync.WaitGroup
	errs := make([]error, len(runs))
	for i, a := range runs {
		cmd, err := childCmd(a)
		if err != nil {
			return err
		}
		var out, e strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &e
		if err := cmd.Start(); err != nil {
			return err
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := cmd.Wait()
			code := 0
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else if err != nil {
				errs[i] = err
			}
			jwBoth[i] = cliResult{code, out.String(), e.String()}
		}(i)
	}
	wg.Wait()
	return errors.Join(errs...)
}
