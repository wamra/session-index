package summarize

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/cucumber/godog"

	"github.com/wamra/session-index/internal/bddtest"
	"github.com/wamra/session-index/internal/metrics"
	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
)

// Scenarios of what a run does with an item that does not come out as a
// summary (features_behaviour). The steps use the fixture and the stub
// summarizer of the other tests of this package.

type sumWorld struct {
	t         *testing.T
	st        *store.Store
	sum       *stubSummarizer
	last      runResult
	metricDir string
}

var sw *sumWorld

func TestBehaviourScenarios(t *testing.T) {
	runner := bddtest.NewRunner()
	suite := godog.TestSuite{
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			runner.Install(sc)
			sc.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
				sw = &sumWorld{t: t}
				return ctx, nil
			})
			sc.After(func(ctx context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
				sw = nil
				return ctx, nil
			})
			sumSteps(sc)
		},
		Options: &godog.Options{Format: "pretty", Paths: []string{"features_behaviour"}, TestingT: t, Strict: true},
	}
	if suite.Run() != 0 {
		t.Fatal("scenarios failed")
	}
	runner.Check(t, "features_behaviour")
}

func sumSteps(sc *godog.ScenarioContext) {
	sc.Step(`^the archive of one item of each kind$`, func() error {
		sw.st, _ = fixture(sw.t)
		return nil
	})
	sc.Step(`^a summarizer that gives "([a-z]+)"$`, func(reply string) error {
		sw.sum = givenSummarizer(reply)
		return nil
	})
	sc.Step(`^(?:a )?run summarizes the (tool|change|asset) items$`, func(kind string) error {
		stats, err := Run(context.Background(), sw.st, sw.sum, Opts{Kinds: []string{kind}, Now: stepClock})
		sw.last = runResult{stats, err}
		return nil
	})
	sc.Step(`^the run reports (\d+) failed and no error$`, func(n int) error {
		if sw.last.err != nil || sw.last.stats.Failed != n {
			return fmt.Errorf("stats %+v, error %v; want %d failed and no error", sw.last.stats, sw.last.err, n)
		}
		return nil
	})
	sc.Step(`^the run stops because the provider keeps timing out, with (\d+) failed$`, func(n int) error {
		if !errors.Is(sw.last.err, ErrTimeouts) || sw.last.stats.Failed != n {
			return fmt.Errorf("stats %+v, error %v; want ErrTimeouts and %d failed", sw.last.stats, sw.last.err, n)
		}
		return nil
	})
	sc.Step(`^the run stops with the server being down$`, func() error {
		if !errors.Is(sw.last.err, provider.ErrDown) {
			return fmt.Errorf("the run ended with %v, want ErrDown", sw.last.err)
		}
		return nil
	})
	sc.Step(`^the (tool|change|asset) item has a failed row with reason "([^"]*)" and the model "([^"]*)" and no text$`, func(kind, reason, model string) error {
		r, err := row(kind)
		if err != nil {
			return err
		}
		if !r.found || r.status != StatusFailed || r.reason != reason || r.model != model || r.text != "" {
			return fmt.Errorf("the %s row is %+v", kind, r)
		}
		return nil
	})
	sc.Step(`^the (tool|change|asset) item has an ok row with the summary text$`, func(kind string) error {
		r, err := row(kind)
		if err != nil {
			return err
		}
		if !r.found || r.status != StatusOK || r.text != stepSummaryText {
			return fmt.Errorf("the %s row is %+v", kind, r)
		}
		return nil
	})
	sc.Step(`^the (tool|change|asset) item has no summary row$`, func(kind string) error {
		r, err := row(kind)
		if err == nil && r.found {
			err = fmt.Errorf("the %s item has a row: %+v", kind, r)
		}
		return err
	})
	sc.Step(`^(?:(\d+)|no) (tool|change|asset) items? (?:are|is) waiting for a summary$`, func(n, kind string) error {
		want := 0
		fmt.Sscan(n, &want)
		ts, err := Pending(context.Background(), sw.st.DB(), kind, 100)
		if err != nil {
			return err
		}
		if len(ts) != want {
			return fmt.Errorf("%d %s items pending, want %d", len(ts), kind, want)
		}
		return nil
	})
	sc.Step(`^the summarizer was asked (\d+) times$`, func(n int) error {
		if got := int(sw.sum.calls.Load()); got != n {
			return fmt.Errorf("the summarizer was asked %d times, want %d", got, n)
		}
		return nil
	})
	sc.Step(`^the parked failures are released$`, func() error {
		_, err := RetryFailed(context.Background(), sw.st.DB(), "")
		return err
	})
	sc.Step(`^a call is cut off by the end of the run and another is refused by the model$`, func() error {
		dir := sw.t.TempDir()
		rec := metrics.New(dir, "")
		ctx, cancel := context.WithCancel(metrics.With(context.Background(), rec))
		defer cancel()
		generate(ctx, &cancelling{cancel: cancel}, "system", "user", 100)
		generate(metrics.With(context.Background(), rec), givenSummarizer(replyRefused), "system", "user", 100)
		rec.Flush()
		sum, err := metrics.Read(dir)
		if err != nil {
			return err
		}
		sw.metricDir = dir
		_ = sum
		return nil
	})
	sc.Step(`^the metrics log holds (\d+) summarize calls of which (\d+) failed$`, func(calls, failed int) error {
		sum, err := metrics.Read(sw.metricDir)
		if err != nil {
			return err
		}
		var c, f int64
		for _, m := range sum.Models {
			if m.Stage == metrics.StageSummarize {
				c, f = c+m.Calls, f+m.Failed
			}
		}
		if c != int64(calls) || f != int64(failed) {
			return fmt.Errorf("%d calls, %d failed; want %d and %d", c, f, calls, failed)
		}
		return nil
	})
}

// row reads the summaries row of the fixture's item of a kind.
func row(kind string) (summaryRow, error) {
	col := map[string]string{KindTool: "record_id", KindAsset: "asset_id", KindChange: "change_id"}[kind]
	var r summaryRow
	err := sw.st.DB().QueryRow(`SELECT COALESCE(text,''), COALESCE(model,''), status, COALESCE(fail_reason,'') FROM summaries WHERE `+col+` IS NOT NULL`).Scan(&r.text, &r.model, &r.status, &r.reason)
	switch {
	case err == nil:
		r.found = true
	case err.Error() == "sql: no rows in result set":
		err = nil
	}
	return r, err
}
