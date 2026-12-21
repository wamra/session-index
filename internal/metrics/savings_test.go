package metrics

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sav(by string, out, base int64, c int) Savings {
	return Savings{OutB: out, BaseB: base, BaseC: c, By: by}
}

func TestCallerTag(t *testing.T) {
	t.Setenv("CLAUDECODE", "")
	t.Setenv("X_CALLER", "")
	if got := Caller("X_CALLER", true); got != "human" {
		t.Fatalf("terminal: %q", got)
	}
	if got := Caller("X_CALLER", false); got != "other" {
		t.Fatalf("neither: %q", got)
	}
	t.Setenv("CLAUDECODE", "1")
	if got := Caller("X_CALLER", true); got != "agent" {
		t.Fatalf("CLAUDECODE: %q", got)
	}
	t.Setenv("X_CALLER", "lab")
	if got := Caller("X_CALLER", false); got != "lab" {
		t.Fatalf("env override: %q", got)
	}
	t.Setenv("X_CALLER", "bogus")
	if got := Caller("X_CALLER", false); got != "agent" {
		t.Fatalf("invalid override is ignored: %q", got)
	}
}

func TestBaseline(t *testing.T) {
	big := int64(ReadCap * 10)
	cases := []struct {
		name  string
		greps int
		sizes []int64
		bytes int64
		calls int
	}{
		{"no results", 1, nil, 0, 1},
		{"no results, several greps", 3, nil, 0, 3},
		{"greps below 1 is 1", 0, []int64{100}, GrepBytes + 100, 2},
		{"negative greps is 1", -4, []int64{100}, GrepBytes + 100, 2},
		{"one grep reads one file", 1, []int64{100, 200}, GrepBytes + 100, 2},
		{"read is capped", 1, []int64{big}, GrepBytes + ReadCap, 2},
		{"two greps read two files", 2, []int64{10, 20, 30}, 2*GrepBytes + 30, 4},
		{"fewer files than allowed", 3, []int64{10}, 3*GrepBytes + 10, 4},
	}
	for _, c := range cases {
		b, n := Baseline(c.greps, c.sizes)
		if b != c.bytes || n != c.calls {
			t.Errorf("%s: got %d,%d want %d,%d", c.name, b, n, c.bytes, c.calls)
		}
	}
}

func TestBaselineLines(t *testing.T) {
	cases := []struct {
		name  string
		lines []int64
		bytes int64
	}{
		{"none", nil, 0},
		{"sum", []int64{100, 250}, 350},
		{"capped", []int64{ToolOutputCap, 5}, ToolOutputCap},
	}
	for _, c := range cases {
		b, n := BaselineLines(c.lines)
		wantCalls := 1
		if b != c.bytes || n != wantCalls {
			t.Errorf("%s: got %d,%d want %d,%d", c.name, b, n, c.bytes, wantCalls)
		}
	}
}

func TestCountingWriterCountsExactly(t *testing.T) {
	var buf bytes.Buffer
	w := NewCountingWriter(&buf)
	fmt.Fprint(w, "hello")
	w.Write([]byte{1, 2, 3})
	fmt.Fprintf(w, "%d-%s", 42, "é")
	if w.N() != int64(buf.Len()) || w.N() != 5+3+2+1+2 {
		t.Fatalf("counted %d, buffer %d", w.N(), buf.Len())
	}
}

func TestParamsJSON(t *testing.T) {
	b, _ := json.Marshal(CurrentParams())
	want := `{"grep_bytes":2298,"read_cap":3513,"read_files":1,"tool_output_cap":30000}`
	if string(b) != want {
		t.Fatalf("%s", b)
	}
}

func TestOldLinesGiveNoSavings(t *testing.T) {
	dir := t.TempDir()
	r := New(dir, "")
	r.Search(Search{Mode: "auto", Route: "fts", IDs: []string{"a"}})
	r.Opened("a")
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	if strings.Contains(string(raw), `"rv"`) {
		t.Fatalf("an event without savings data must not carry rv: %s", raw)
	}
	s, err := ReadSavings(dir)
	if err != nil || s != nil {
		t.Fatalf("got %+v, %v", s, err)
	}
	if s, err := ReadSavings(t.TempDir()); err != nil || s != nil {
		t.Fatalf("missing log: %+v %v", s, err)
	}
}

func TestSavingsRowsAndDeterminism(t *testing.T) {
	dir := t.TempDir()
	now, step := clock(time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC))
	r := New(dir, "")
	r.Now = now
	r.Search(Search{Mode: "auto", Route: "fts", IDs: []string{"a"}, Saving: &Savings{OutB: 100, BaseB: 5000, BaseC: 2, By: "agent"}})
	step(time.Second)
	r.Search(Search{Mode: "auto", Route: "fts", Saving: &Savings{OutB: 10, BaseB: 0, BaseC: 1, By: "agent"}})
	step(time.Second)
	r.OpenedSaving(Savings{OutB: 300, By: "agent"}, "a")
	step(time.Second)
	r.Command(Cmd{Op: "callers", N: 3, Dur: 5 * time.Millisecond, Saving: Savings{OutB: 50, BaseB: 4000, BaseC: 3, By: "human"}})
	step(24 * time.Hour)
	r.Command(Cmd{Op: "callers", N: 0, Saving: Savings{OutB: 5, BaseB: 0, BaseC: 1, By: "human"}})

	a, err := ReadSavings(dir)
	if err != nil || a == nil {
		t.Fatalf("%+v %v", a, err)
	}
	b, _ := ReadSavings(dir)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if !bytes.Equal(ja, jb) {
		t.Fatal("two reads differ")
	}
	if a.Rule != RuleVersion || a.Since != "2026-12-21T10:00:00Z" || a.Last != "2026-12-22T10:00:03Z" {
		t.Fatalf("header %+v", a)
	}
	want := []SavingsRow{
		{Day: "2026-12-21", Rule: 1, By: "agent", Kind: "open", Op: "open", Calls: 1, OutB: 300},
		{Day: "2026-12-21", Rule: 1, By: "agent", Kind: "search", Op: "search", Calls: 2, Zero: 1, OutB: 110, BaseB: 5000, BaseC: 3},
		{Day: "2026-12-21", Rule: 1, By: "human", Kind: "call", Op: "callers", Calls: 1, OutB: 50, BaseB: 4000, BaseC: 3},
		{Day: "2026-12-22", Rule: 1, By: "human", Kind: "call", Op: "callers", Calls: 1, Zero: 1, OutB: 5, BaseC: 1},
	}
	if len(a.Rows) != len(want) {
		t.Fatalf("rows %+v", a.Rows)
	}
	for i := range want {
		if a.Rows[i] != want[i] {
			t.Errorf("row %d: got %+v want %+v", i, a.Rows[i], want[i])
		}
	}
	if !strings.Contains(string(ja), `"tool_output_cap":30000`) || !strings.Contains(string(ja), `"zero":1`) {
		t.Fatalf("json tags: %s", ja)
	}
}

func TestCallEventsLeaveSearchStatsAlone(t *testing.T) {
	dir := t.TempDir()
	now, step := clock(time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC))
	r := New(dir, "")
	r.Now = now
	r.Search(Search{Mode: "auto", Route: "fts", K: 10, IDs: []string{"a"}})
	step(time.Second)
	before, _ := Read(dir)
	for i := 0; i < 5; i++ {
		r.Command(Cmd{Op: "graph", N: i, Saving: Savings{OutB: 1, BaseB: 2, BaseC: 1, By: "agent"}})
	}
	after, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	jb, _ := json.Marshal(before)
	ja, _ := json.Marshal(after)
	if !bytes.Equal(jb, ja) {
		t.Fatalf("search stats changed:\n%s\n%s", jb, ja)
	}
}

func TestNilRecorderNewMethods(t *testing.T) {
	var r *Recorder
	r.Command(Cmd{Op: "x"})
	r.OpenedSaving(Savings{}, "a")
}

func fill(t *testing.T, dir string, n int) {
	t.Helper()
	now, step := clock(time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC))
	r := New(dir, "")
	r.Now = now
	for i := 0; i < n; i++ {
		if i%2 == 0 {
			r.Search(Search{Mode: "auto", Route: "fts", IDs: []string{"a"}, Saving: &Savings{OutB: 10, BaseB: 100, BaseC: 2, By: "agent"}})
		} else {
			r.Command(Cmd{Op: "impact", N: 1, Saving: Savings{OutB: 10, BaseB: 100, BaseC: 2, By: "agent"}})
		}
		step(time.Second)
	}
}

func totals(s *SavingsStats) (calls, out, base, bc int64) {
	for _, r := range s.Rows {
		calls += r.Calls
		out += r.OutB
		base += r.BaseB
		bc += int64(r.BaseC)
	}
	return
}

func logLines(t *testing.T, dir string) int {
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	return strings.Count(string(raw), "\n")
}

func TestTotalsSurviveTrim(t *testing.T) {
	old := maxBytes
	maxBytes = 3000
	defer func() { maxBytes = old }()
	dir := t.TempDir()
	fill(t, dir, 100)
	if logLines(t, dir) >= 100 {
		t.Fatal("the log was not trimmed")
	}
	if _, err := os.Stat(rollupPath(filepath.Join(dir, FileName))); err != nil {
		t.Fatalf("no rollup: %v", err)
	}
	s, err := ReadSavings(dir)
	if err != nil || s == nil {
		t.Fatalf("%+v %v", s, err)
	}
	c, o, b, bc := totals(s)
	if c != 100 || o != 1000 || b != 10000 || bc != 200 {
		t.Fatalf("totals %d %d %d %d", c, o, b, bc)
	}
	first, _ := json.Marshal(s)

	// a second trim, forced, does not count anything twice
	if err := trim(filepath.Join(dir, FileName)); err != nil {
		t.Fatal(err)
	}
	s2, _ := ReadSavings(dir)
	if c2, o2, b2, _ := totals(s2); c2 != 100 || o2 != 1000 || b2 != 10000 {
		t.Fatalf("after second trim: %d %d %d", c2, o2, b2)
	}
	_ = first
}

func TestCrashBetweenRollupAndRewriteDoesNotDoubleCount(t *testing.T) {
	dir := t.TempDir()
	fill(t, dir, 40)
	path := filepath.Join(dir, FileName)
	raw, _ := os.ReadFile(path)
	lines := strings.SplitAfter(string(raw), "\n")
	dropped := strings.Join(lines[:20], "")
	// rollup written, log never rewritten
	if err := foldRollup(path, []byte(dropped)); err != nil {
		t.Fatal(err)
	}
	s, _ := ReadSavings(dir)
	if c, o, _, _ := totals(s); c != 40 || o != 400 {
		t.Fatalf("after crash: %d %d", c, o)
	}
	// the next trim folds the same lines again: still 40
	old := maxBytes
	maxBytes = 10
	defer func() { maxBytes = old }()
	if err := trim(path); err != nil {
		t.Fatal(err)
	}
	s, _ = ReadSavings(dir)
	if c, o, _, _ := totals(s); c != 40 || o != 400 {
		t.Fatalf("after re-trim: %d %d", c, o)
	}
}

func TestTrimMovesToChangeOfT(t *testing.T) {
	old := maxBytes
	maxBytes = 10
	defer func() { maxBytes = old }()
	dir := t.TempDir()
	r := New(dir, "")
	r.Now = func() time.Time { return time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC) } // every event the same second
	for i := 0; i < 3; i++ {
		r.Search(Search{Saving: &Savings{OutB: 1, By: "agent"}})
	}
	r.Now = func() time.Time { return time.Date(2026, 12, 21, 1, 0, 5, 0, time.UTC) }
	r.Search(Search{Saving: &Savings{OutB: 1, By: "agent"}})
	s, _ := ReadSavings(dir)
	if c, _, _, _ := totals(s); c != 4 {
		t.Fatalf("calls %d", c)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.Contains(l, "01:00:00Z") && strings.Contains(string(raw), "01:00:05Z") {
			t.Fatalf("trim split a second: %s", raw)
		}
	}
}

func TestTrimLock(t *testing.T) {
	old := maxBytes
	maxBytes = 10
	defer func() { maxBytes = old }()
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	fill(t, dir, 0)
	lock := path + ".lock"
	// held lock: trim is skipped
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(path, []byte(strings.Repeat(`{"t":"2026-12-21T00:00:00Z","e":"open"}`+"\n", 4)+strings.Repeat(`{"t":"2026-12-21T00:00:09Z","e":"open"}`+"\n", 4)), 0o600)
	if err := trim(path); err != nil {
		t.Fatal(err)
	}
	if logLines(t, dir) != 8 {
		t.Fatal("trim ran while the lock was held")
	}
	// stale lock: taken over
	past := time.Now().Add(-2 * time.Minute)
	os.Chtimes(lock, past, past)
	if err := trim(path); err != nil {
		t.Fatal(err)
	}
	if logLines(t, dir) != 3 {
		t.Fatalf("lines %d", logLines(t, dir))
	}
	if _, err := os.Stat(lock); err == nil {
		t.Fatal("lock not removed")
	}
}
