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

	"github.com/wamra/session-index/internal/store"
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

	sc.Step(`^another connection holds the archive's write lock$`, func() error {
		rel, err := holdWriteLock()
		if err == nil {
			bw.release = append(bw.release, rel)
		}
		return err
	})
	sc.Step(`^(two sweeps|the hook and a sweep|a sweep and an embed) start while another connection holds the archive's write lock, and it is let go once both wait$`, func(which string) error {
		hook := fmt.Sprintf(`{"session_id":%q,"transcript_path":%q}`, tsid, bw.transcript)
		runs := map[string][]childArgs{
			"two sweeps":           {{args: []string{"sweep"}}, {args: []string{"sweep"}}},
			"the hook and a sweep": {{args: []string{"ingest", "--stdin-hook"}, stdin: hook}, {args: []string{"sweep"}}},
			"a sweep and an embed": {{args: []string{"sweep"}}, {args: []string{"embed"}}},
		}[which]
		return overlapOnLock(runs...)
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

// holdWriteLock opens a writer connection and keeps a write transaction open
// on it, as a writer of another process would, until the returned function
// lets it go.
func holdWriteLock() (func(), error) {
	st, err := store.Open(dbPath())
	if err != nil {
		return nil, err
	}
	tx, err := st.DB().Begin()
	if err != nil {
		st.Close()
		return nil, err
	}
	if _, err := tx.Exec(`INSERT INTO meta(key,value) VALUES('lock-holder','1')`); err != nil {
		tx.Rollback()
		st.Close()
		return nil, err
	}
	var once sync.Once
	return func() { once.Do(func() { tx.Rollback(); st.Close() }) }, nil
}

// overlapOnLock makes the runs overlap for certain: it holds the archive's
// write lock, starts every run as its own process, checks a second later that
// each is still running and that none has archived anything, lets the lock
// go and waits for all of them. Their results are kept in jwBoth.
func overlapOnLock(runs ...childArgs) error {
	before, err := bw.count(`SELECT count(*) FROM records`)
	if err != nil {
		return err
	}
	release, err := holdWriteLock()
	if err != nil {
		return err
	}
	defer release()
	type running struct {
		done     chan struct{}
		out, err strings.Builder
		code     int
		waitErr  error
	}
	rs := make([]*running, len(runs))
	for i, a := range runs {
		cmd, err := childCmd(a)
		if err != nil {
			return err
		}
		r := &running{done: make(chan struct{})}
		cmd.Stdout, cmd.Stderr = &r.out, &r.err
		if err := cmd.Start(); err != nil {
			return err
		}
		rs[i] = r
		go func() {
			defer close(r.done)
			err := cmd.Wait()
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				r.code = ee.ExitCode()
			} else {
				r.waitErr = err
			}
		}()
	}
	time.Sleep(time.Second)
	var early []string
	for i, r := range rs {
		select {
		case <-r.done:
			early = append(early, fmt.Sprintf("%v ended before the lock was let go: exit %d %s %s", runs[i].args, r.code, r.out.String(), r.err.String()))
		default:
		}
	}
	n, err := bw.count(`SELECT count(*) FROM records`)
	if err == nil && n != before {
		err = fmt.Errorf("%d lines were archived while the write lock was held", n-before)
	}
	release()
	for _, r := range rs {
		<-r.done
	}
	if len(early) > 0 {
		return errors.New(strings.Join(early, "; "))
	}
	if err != nil {
		return err
	}
	for i, r := range rs {
		if r.waitErr != nil {
			return r.waitErr
		}
		jwBoth[i] = cliResult{r.code, r.out.String(), r.err.String()}
	}
	return nil
}
