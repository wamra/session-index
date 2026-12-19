package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/catchup"
)

func givenSignals(t *testing.T, s catchup.Signals) {
	t.Helper()
	old := catchupSignals
	catchupSignals = func() catchup.Signals { return s }
	t.Cleanup(func() { catchupSignals = old })
}

func openGate() catchup.Signals {
	return catchup.Signals{
		Battery: func() (bool, bool) { return false, true },
		Load:    func() (float64, bool) { return 0.1, true },
		IdleFor: func() (time.Duration, bool) { return time.Hour, true },
	}
}

func givenCatchupFixture(t *testing.T, preset string) (db string) {
	t.Helper()
	useConfig(t, "")
	usePreset(t, preset)
	onMachine(t, 64, 8)
	_, db = func() (string, string) { r := seedAssetsFixture(t); return r, dbPath() }()
	t.Setenv("SESSION_INDEX_OLLAMA", fakeOllama(t).URL)
	return db
}

func lastOf(t *testing.T, db string) catchup.Outcome {
	t.Helper()
	o, ok := catchup.ReadLast(filepath.Dir(db))
	if !ok {
		t.Fatal("no catchup.last")
	}
	return o
}

func TestCatchUpEmbedsThenSummarizesUnderStandard(t *testing.T) {
	db := givenCatchupFixture(t, "standard")
	givenSignals(t, openGate())
	code, out, e := runCLI(t, "catch-up")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, e)
	}
	t.Logf("catch-up output:\n%s", out)
	ie, is := strings.Index(out, "embedded "), strings.Index(out, "summarized 2 items")
	if ie < 0 || is < 0 || ie > is {
		t.Fatalf("embed must come first, then summarize:\n%s", out)
	}
	o := lastOf(t, db)
	if o.Result != "ran" || o.Embedded == 0 || o.Summarized != 2 || o.Errors != "" {
		t.Fatalf("%+v", o)
	}
	log, _ := os.ReadFile(filepath.Join(filepath.Dir(db), "catchup.log"))
	if !strings.Contains(string(log), "\tran\t") {
		t.Fatalf("log: %q", log)
	}
	// the new summaries are embedded too: a second run has nothing to do
	code, out, _ = runCLI(t, "catch-up")
	if code != 0 || !strings.Contains(out, "nothing to do") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestCatchUpLiteSkipsSummarize(t *testing.T) {
	db := givenCatchupFixture(t, "lite")
	givenSignals(t, openGate())
	code, out, e := runCLI(t, "catch-up")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, e)
	}
	t.Logf("catch-up output:\n%s", out)
	if strings.Contains(out, "summarized") || !strings.Contains(out, "summaries are off (lite preset)") {
		t.Fatalf("%s", out)
	}
	if o := lastOf(t, db); o.Embedded == 0 || o.Summarized != 0 || o.Result != "ran" {
		t.Fatalf("%+v", o)
	}
}

func TestCatchUpGateRefusesAndRecords(t *testing.T) {
	db := givenCatchupFixture(t, "standard")
	s := openGate()
	s.Battery = func() (bool, bool) { return true, true }
	givenSignals(t, s)
	code, out, _ := runCLI(t, "catch-up")
	if code != 0 || !strings.Contains(out, "skipped: on battery power") || strings.Count(out, "\n") != 1 {
		t.Fatalf("%d %q", code, out)
	}
	if o := lastOf(t, db); o.Result != "skipped" || !strings.Contains(o.Detail, "battery") {
		t.Fatalf("%+v", o)
	}
	if _, err := os.Stat(db); err == nil {
		t.Fatal("a skipped run must not open or create the archive")
	}
	// --force goes through
	if code, out, e := runCLI(t, "catch-up", "--force"); code != 0 || !strings.Contains(out, "embedded") {
		t.Fatalf("%d %s %s", code, out, e)
	}
}

func TestCatchUpGateLoadAndActivity(t *testing.T) {
	givenCatchupFixture(t, "standard")
	s := openGate()
	s.Load = func() (float64, bool) { return 0.9, true }
	givenSignals(t, s)
	if _, out, _ := runCLI(t, "catch-up"); !strings.Contains(out, "load 0.90 per CPU is above 0.70") {
		t.Fatal(out)
	}
	if _, out, _ := runCLI(t, "catch-up", "--max-load", "1.5"); strings.Contains(out, "catch-up: skipped") {
		t.Fatal(out)
	}
	s = openGate()
	s.IdleFor = func() (time.Duration, bool) { return 30 * time.Second, true }
	givenSignals(t, s)
	if _, out, _ := runCLI(t, "catch-up"); !strings.Contains(out, "user active") {
		t.Fatal(out)
	}
}

func TestCatchUpDryRunChangesNothing(t *testing.T) {
	db := givenCatchupFixture(t, "standard")
	givenSignals(t, openGate())
	runCLI(t, "sweep") // an archive with pending chunks
	names := func() (n []string) {
		es, _ := os.ReadDir(filepath.Dir(db))
		for _, e := range es {
			if !strings.HasSuffix(e.Name(), "-wal") && !strings.HasSuffix(e.Name(), "-shm") { // opening read-only makes these
				n = append(n, e.Name())
			}
		}
		return
	}
	before := names()
	code, out, e := runCLI(t, "catch-up", "--dry-run")
	if code != 0 || !strings.Contains(out, "dry run") || !strings.Contains(out, "chunks waiting to be embedded") || !strings.Contains(out, "summarize: would run") {
		t.Fatalf("%d %s %s", code, out, e)
	}
	after := names()
	if strings.Join(before, ",") != strings.Join(after, ",") {
		t.Fatalf("dry run wrote files: %v -> %v", before, after)
	}
	if _, ok := catchup.ReadLast(filepath.Dir(db)); ok {
		t.Fatal("dry run must not record")
	}
}

func TestCatchUpDryRunSaysGateWouldRefuse(t *testing.T) {
	givenCatchupFixture(t, "lite")
	s := openGate()
	s.Battery = func() (bool, bool) { return true, true }
	givenSignals(t, s)
	_, out, _ := runCLI(t, "catch-up", "--dry-run")
	if !strings.Contains(out, "gate: would skip, on battery power") {
		t.Fatal(out)
	}
}

func TestCatchUpUsageErrors(t *testing.T) {
	givenCatchupFixture(t, "standard")
	if code, _, _ := runCLI(t, "catch-up", "extra"); code != 2 {
		t.Fatal(code)
	}
	if code, _, _ := runCLI(t, "catch-up", "--max-load", "-1"); code != 2 {
		t.Fatal(code)
	}
}

func TestCatchUpBudgetStopsCleanly(t *testing.T) {
	db := givenCatchupFixture(t, "standard")
	givenSignals(t, openGate())
	code, out, e := runCLI(t, "catch-up", "--budget", "1ns")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, e)
	}
	if o := lastOf(t, db); o.Result != "ran" || o.Errors != "" {
		t.Fatalf("%+v", o)
	}
}
