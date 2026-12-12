package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/wamra/session-index/internal/keys"
)

// The scenarios in features/ run in parallel (godog Concurrency). Each owns
// its archive folder; they share one key folder (set once for the whole run,
// because the environment is process-wide) and tell their keys apart by id.

type bddWorld struct {
	path, ledger, id string
	key              []byte
	batches          int
	before           map[string]string
	errs             []error
}

type bddKey struct{}

func world(ctx context.Context) *bddWorld { return ctx.Value(bddKey{}).(*bddWorld) }

// guard runs a step body that may call t.Fatal (the durability helpers do) on
// its own goroutine, so a Goexit cannot take the godog runner down with it,
// and turns a failed t into the step's error.
func guard(_ context.Context, fn func(t *testing.T)) error {
	t := bddT
	before := t.Failed()
	done := make(chan struct{})
	go func() { defer close(done); fn(t) }()
	<-done
	if !before && t.Failed() {
		return errors.New("failed, see the test log")
	}
	return nil
}

// bddT is the test that runs the suite. godog hands each scenario a wrapper
// that is not a *testing.T, which the durability helpers need (TempDir,
// Cleanup, Fatal), so the helpers use this one: temporary folders and
// cleanups are safe to share between scenarios, and a failure fails the run.
var bddT *testing.T

func TestWrongKeyScenarios(t *testing.T) {
	bddT = t
	durSharedKeyDir = filepath.Join(t.TempDir(), "keys")
	t.Setenv("SESSION_INDEX_KEY_DIR", durSharedKeyDir)
	defer func() { durSharedKeyDir = "" }()
	suite := godog.TestSuite{
		ScenarioInitializer: initWrongKeySteps,
		Options: &godog.Options{
			Format:      "pretty",
			Paths:       []string{"features"},
			TestingT:    t,
			Concurrency: 4,
			Strict:      true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("scenarios failed")
	}
}

func initWrongKeySteps(sc *godog.ScenarioContext) {
	sc.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
		return context.WithValue(ctx, bddKey{}, &bddWorld{}), nil
	})
	sc.Step(`^an encrypted archive holding (\d+) acknowledged batches (and a clean shutdown|left in a WAL by a killed writer)$`, anEncryptedArchive)
	sc.Step(`^the key cached on this machine is wrong$`, theCachedKeyIsWrong)
	sc.Step(`^(\d+) opens are attempted (one after another|at the same time), read-write and read-only$`, opensAreAttempted)
	sc.Step(`^every open fails with a wrong-key error$`, everyOpenFailsWrongKey)
	sc.Step(`^the archive folder is byte for byte unchanged$`, folderUnchanged)
	sc.Step(`^the right key is cached again$`, rightKeyCachedAgain)
	sc.Step(`^the archive opens and holds all (\d+) acknowledged batches$`, archiveHoldsAll)
}

func anEncryptedArchive(ctx context.Context, batches int, how string) (context.Context, error) {
	w := world(ctx)
	leave := strings.HasPrefix(how, "left")
	if leave && testing.Short() {
		return ctx, godog.ErrSkip
	}
	w.batches = batches
	err := guard(ctx, func(t *testing.T) {
		w.path, w.ledger, w.id, w.key = encryptedWithData(t, batches, leave)
	})
	return ctx, err
}

func theCachedKeyIsWrong(ctx context.Context) (context.Context, error) {
	w := world(ctx)
	wrong := make([]byte, len(w.key))
	rand.Read(wrong)
	if err := keys.Store(w.id, wrong); err != nil {
		return ctx, err
	}
	err := guard(ctx, func(t *testing.T) { w.before = dirDigest(t, w.path) })
	return ctx, err
}

func opensAreAttempted(ctx context.Context, n int, how string) (context.Context, error) {
	w := world(ctx)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		for _, readOnly := range []bool{false, true} {
			wg.Add(1)
			attempt := func() {
				defer wg.Done()
				open := Open
				if readOnly {
					open = OpenReadOnly
				}
				st, err := open(w.path)
				if err == nil {
					st.Close()
					err = errors.New("the open succeeded")
					mu.Lock()
					w.errs = append(w.errs, fmt.Errorf("unexpected success: %w", err))
					mu.Unlock()
					return
				}
				mu.Lock()
				w.errs = append(w.errs, err)
				mu.Unlock()
			}
			if how == "at the same time" {
				go attempt()
			} else {
				attempt() // the last connection closes before the next open
			}
		}
	}
	wg.Wait()
	return ctx, nil
}

func everyOpenFailsWrongKey(ctx context.Context) error {
	w := world(ctx)
	if len(w.errs) == 0 {
		return errors.New("no open was attempted")
	}
	for _, err := range w.errs {
		if !errors.Is(err, ErrWrongKey) {
			return fmt.Errorf("want ErrWrongKey, got: %v", err)
		}
	}
	return nil
}

func folderUnchanged(ctx context.Context) error {
	w := world(ctx)
	var diff string
	if err := guard(ctx, func(t *testing.T) { diff = sameDigest(w.before, dirDigest(t, w.path)) }); err != nil {
		return err
	}
	if diff != "" {
		return fmt.Errorf("the archive folder changed: %s", diff)
	}
	return nil
}

func rightKeyCachedAgain(ctx context.Context) error {
	w := world(ctx)
	return keys.Store(w.id, w.key)
}

func archiveHoldsAll(ctx context.Context, batches int) error {
	w := world(ctx)
	return guard(ctx, func(t *testing.T) {
		st, err := Open(w.path)
		if err != nil {
			t.Errorf("open with the right key: %v", err)
			return
		}
		defer st.Close()
		acked := readLedgers(w.ledger)
		if acked.total() != batches {
			t.Errorf("ledger holds %d batches, want %d", acked.total(), batches)
			return
		}
		if res, err := checkArchive(st.DB(), acked); err != nil {
			t.Errorf("after the wrong-key attempts (%d batches):\n%v", res.Batches, err)
		}
	})
}

var _ = os.Getenv
