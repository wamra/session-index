package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Scenarios of the command line (features_cli/*.feature). Every scenario runs
// commands against one archive that the suite prepares once: the scenarios
// only read it (the backfill scenario rewrites the same usage rows).

type cliWorld struct {
	db   string    // the archive
	last cliResult // the latest run
	file string    // the file the latest step named
}

type cliWorldKey struct{}

func cliW(ctx context.Context) *cliWorld { return ctx.Value(cliWorldKey{}).(*cliWorld) }

// usageReport is the JSON of `usage --json`.
type usageReport struct {
	Groups []usageReportTotals
	Total  usageReportTotals
}

type usageReportTotals struct {
	Key      string
	Requests int
	Sessions int
	Cost     float64 `json:"cost_usd"`
}

func (w *cliWorld) report() (usageReport, error) {
	var rep usageReport
	if err := json.Unmarshal([]byte(w.last.out), &rep); err != nil {
		return rep, fmt.Errorf("standard output is not a JSON report (%v):\n%s\nstderr: %s", err, w.last.out, w.last.err)
	}
	return rep, nil
}

func TestCLIUsageScenarios(t *testing.T) {
	// The report's day, week and month keys and the --since and --until dates
	// are local: fix the zone so the dates of the feature hold everywhere.
	// time.Local belongs to the whole process: this test must not call t.Parallel.
	oldLocal := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = oldLocal })

	root, db := givenArchive(t, archiveAbsent)
	givenWorkSession(t, root)
	givenSideSession(t, root)
	thenExit(t, whenRun(t, "sweep"), 0)

	suite := godog.TestSuite{
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			sc.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
				return context.WithValue(ctx, cliWorldKey{}, &cliWorld{db: db}), nil
			})
			sc.Step(`^I run "(.*)"$`, iRun)
			sc.Step(`^the exit code is (\d+)$`, theExitCodeIs)
			sc.Step(`^standard output (contains|does not hold) "(.*)"$`, standardOutput)
			sc.Step(`^standard output is empty$`, standardOutputIsEmpty)
			sc.Step(`^standard error contains "(.*)"$`, standardErrorContains)
			sc.Step(`^the report has (\d+) groups$`, theReportHasGroups)
			sc.Step(`^group (\d+) is "(.*)" with (\d+) requests costing \$(\d+)$`, groupIs)
			sc.Step(`^the total is (\d+) requests in (\d+) sessions costing \$(\d+)$`, theTotalIs)
			sc.Step(`^standard output names the file "([^"]*)" next to the archive$`, standardOutputNamesTheFile)
			sc.Step(`^that file contains "(.*)"$`, thatFileContains)
		},
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"features_cli"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("scenarios failed")
	}
}

// iRun runs the command line; the arguments are separated by spaces.
func iRun(ctx context.Context, line string) {
	w := cliW(ctx)
	code, out, e := run2(strings.Fields(line))
	w.last = cliResult{code, out, e}
}

// run2 is runCLI for a step that has no *testing.T.
func run2(args []string) (int, string, string) {
	var o, e strings.Builder
	code := run(args, &o, &e)
	return code, o.String(), e.String()
}

func theExitCodeIs(ctx context.Context, want int) error { return cliW(ctx).last.exitIs(want) }

func standardOutput(ctx context.Context, how, text string) error {
	r := cliW(ctx).last
	if how == "contains" {
		return r.stdoutHas(text)
	}
	if strings.Contains(r.out, text) {
		return fmt.Errorf("stdout must not hold %q:\n%s", text, r.out)
	}
	return nil
}

func standardOutputIsEmpty(ctx context.Context) error {
	if out := cliW(ctx).last.out; out != "" {
		return fmt.Errorf("standard output must be empty, got:\n%s", out)
	}
	return nil
}

func standardErrorContains(ctx context.Context, text string) error {
	return cliW(ctx).last.stderrHas(text)
}

func theReportHasGroups(ctx context.Context, n int) error {
	rep, err := cliW(ctx).report()
	if err != nil {
		return err
	}
	if len(rep.Groups) != n {
		return fmt.Errorf("%d groups, want %d:\n%s", len(rep.Groups), n, cliW(ctx).last.out)
	}
	return nil
}

func groupIs(ctx context.Context, nth int, key string, requests, cost int) error {
	rep, err := cliW(ctx).report()
	if err != nil {
		return err
	}
	if nth < 1 || nth > len(rep.Groups) {
		return fmt.Errorf("there is no group %d:\n%s", nth, cliW(ctx).last.out)
	}
	g := rep.Groups[nth-1]
	if g.Key != key || g.Requests != requests || g.Cost != float64(cost) {
		return fmt.Errorf("group %d is %q with %d requests costing $%v, want %q, %d, $%d", nth, g.Key, g.Requests, g.Cost, key, requests, cost)
	}
	return nil
}

func theTotalIs(ctx context.Context, requests, sessions, cost int) error {
	rep, err := cliW(ctx).report()
	if err != nil {
		return err
	}
	if tt := rep.Total; tt.Requests != requests || tt.Sessions != sessions || tt.Cost != float64(cost) {
		return fmt.Errorf("total is %d requests in %d sessions costing $%v, want %d, %d, $%d", tt.Requests, tt.Sessions, tt.Cost, requests, sessions, cost)
	}
	return nil
}

func standardOutputNamesTheFile(ctx context.Context, name string) error {
	w := cliW(ctx)
	got := strings.TrimSpace(w.last.out)
	want := filepath.Join(filepath.Dir(w.db), name)
	if !sameFile(got, want) {
		return fmt.Errorf("standard output names %q, want %q", got, want)
	}
	w.file = got
	return nil
}

func thatFileContains(ctx context.Context, text string) error {
	b, err := os.ReadFile(cliW(ctx).file)
	if err != nil {
		return err
	}
	if !strings.Contains(string(b), text) {
		return fmt.Errorf("%s lacks %q", cliW(ctx).file, text)
	}
	return nil
}
