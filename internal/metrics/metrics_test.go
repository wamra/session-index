package metrics

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func clock(start time.Time) (func() time.Time, func(time.Duration)) {
	t := start
	return func() time.Time { return t }, func(d time.Duration) { t = t.Add(d) }
}

func TestNilRecorderRecordsNothing(t *testing.T) {
	var r *Recorder
	r.Model(Call{Stage: StageEmbed})
	r.Search(Search{})
	r.Opened("x")
	r.Flush()
	if From(With(context.Background(), nil)) != nil {
		t.Fatal("a nil recorder must not travel in a context")
	}
}

func TestOffSwitch(t *testing.T) {
	t.Setenv("X_METRICS", "off")
	if New(t.TempDir(), "X_METRICS") != nil {
		t.Fatal("off must give no recorder")
	}
	t.Setenv("X_METRICS", "")
	if New(t.TempDir(), "X_METRICS") == nil || New("", "X_METRICS") != nil {
		t.Fatal("on by default, and none without a folder")
	}
}

func TestModelCallsAddUp(t *testing.T) {
	dir := t.TempDir()
	now, step := clock(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	r := New(dir, "")
	r.Now = now
	start := now()
	r.Model(Call{Stage: StageEmbed, Model: "ollama|m|768", Items: 32, CharsIn: 6400, TokIn: 1600, Start: start, Dur: 2 * time.Second})
	r.Model(Call{Stage: StageEmbed, Model: "ollama|m|768", Items: 32, Failed: 2, CharsIn: 6400, TokIn: 1600, Start: start.Add(2 * time.Second), Dur: 2 * time.Second})
	r.Model(Call{Stage: StageSummarize, Model: "ollama:q", Items: 1, CharsIn: 900, CharsOut: 80, TokIn: 300, TokOut: 20, Start: start, Dur: time.Second})
	if _, err := os.Stat(filepath.Join(dir, FileName)); err == nil {
		t.Fatal("nothing is written before Flush or 30 s")
	}
	step(31 * time.Second)
	r.Model(Call{Stage: StageSummarize, Model: "ollama:q", Items: 1, Start: now(), Dur: time.Second}) // 30 s passed: written
	sum, err := Read(dir)
	if err != nil || len(sum.Models) != 2 {
		t.Fatalf("models = %+v, err %v", sum.Models, err)
	}
	e := sum.Models[0]
	if e.Stage != StageEmbed || e.Calls != 2 || e.Items != 64 || e.Failed != 2 || e.TokIn != 3200 || e.Ms != 4000 || e.WallMs != 4000 {
		t.Fatalf("embed = %+v", e)
	}
	if s := sum.Models[1]; s.Items != 2 || s.CharsOut != 80 || s.TokOut != 20 {
		t.Fatalf("summarize = %+v", s)
	}
	if len(e.ByDay) != 1 || e.ByDay[0][0] != "2026-12-18" {
		t.Fatalf("by day = %v", e.ByDay)
	}
	if sum.Search != nil {
		t.Fatal("no search was logged")
	}
}

func TestSearchAndOpen(t *testing.T) {
	dir := t.TempDir()
	now, step := clock(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
	r := New(dir, "")
	r.Now = now
	r.Search(Search{Mode: "auto", Route: "vector", K: 10, Dur: 120 * time.Millisecond, Embedded: true, EmbedDur: 40 * time.Millisecond, IDs: []string{"a", "b"}})
	step(time.Minute)
	r.Search(Search{Mode: "auto", Route: "fts", K: 10, Dur: 20 * time.Millisecond})
	step(time.Minute)
	r.Search(Search{Mode: "hybrid", Route: "hybrid", K: 10, Dur: 200 * time.Millisecond, Embedded: true, EmbedDur: 60 * time.Millisecond,
		IDs: []string{"c", "d", "e"}, Legs: map[string][]string{"c": {"vector", "fts"}, "d": {"vector"}, "e": {"fts"}}})
	step(time.Minute)
	r.Opened("d") // from the hybrid search, found by the vector leg alone
	r.Opened("a") // from the first search
	r.Opened("zzz")
	step(time.Hour)
	r.Opened("b") // too late to count

	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	for _, id := range []string{`"a"`, `"zzz"`} {
		if strings.Contains(string(raw), id) {
			t.Fatalf("ids must be logged hashed: %s", raw)
		}
	}
	sum, err := Read(dir)
	if err != nil || sum.Search == nil {
		t.Fatalf("search = %+v, err %v", sum.Search, err)
	}
	s := sum.Search
	if s.Searches != 3 || s.Zero != 1 || s.Opened != 2 || s.Opens != 4 || s.EmbedCount != 2 || s.EmbedMsP50 != 40 || s.EmbedMsP95 != 60 {
		t.Fatalf("search = %+v", s)
	}
	by := map[string]RouteStats{}
	for _, x := range s.Routes {
		by[x.Route] = x
	}
	if by["vector"].Opened != 1 || by["fts"].Zero != 1 || by["hybrid"].Opened != 1 || by["hybrid"].MsP50 != 200 {
		t.Fatalf("routes = %+v", s.Routes)
	}
	legs := map[string]LegStats{}
	for _, x := range s.Legs {
		legs[x.Leg] = x
	}
	if legs["vector"] != (LegStats{"vector", 1, 1}) || legs["fts+vector"] != (LegStats{"fts+vector", 1, 0}) || legs["fts"].Results != 1 {
		t.Fatalf("legs = %+v", s.Legs)
	}
	if len(s.ByDay) != 1 || s.ByDay[0][1] != int64(3) || s.ByDay[0][2] != int64(2) {
		t.Fatalf("by day = %v", s.ByDay)
	}
}

func TestMissingFolderIsQuietOtherErrorsWarnOnce(t *testing.T) {
	var warns []string
	r := New(filepath.Join(t.TempDir(), "absent"), "")
	r.Warn = func(m string) { warns = append(warns, m) }
	r.Opened("x")
	if len(warns) != 0 {
		t.Fatalf("a missing index folder is not a problem: %v", warns)
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, FileName), 0o700); err != nil { // the log's name is taken by a folder
		t.Fatal(err)
	}
	r = New(dir, "")
	r.Warn = func(m string) { warns = append(warns, m) }
	r.Opened("x")
	r.Opened("y")
	if len(warns) != 1 {
		t.Fatalf("want one warning, got %v", warns)
	}
}

func TestLogIsTrimmedAndConcurrentWritersKeepWholeLines(t *testing.T) {
	old := maxBytes
	maxBytes = 8 << 10
	defer func() { maxBytes = old }()
	dir := t.TempDir()
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := New(dir, "")
			for i := 0; i < 200; i++ {
				r.Search(Search{Mode: "auto", Route: "fts", IDs: []string{"a", "b", "c"}})
			}
		}()
	}
	wg.Wait()
	st, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil || st.Size() > 2*maxBytes {
		t.Fatalf("log size %v, err %v", st, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if !strings.HasPrefix(line, `{"t":`) || !strings.HasSuffix(line, "}") {
			t.Fatalf("broken line %q", line)
		}
	}
	if sum, err := Read(dir); err != nil || sum.Search == nil || sum.Search.Searches == 0 {
		t.Fatalf("read after trim: %+v %v", sum.Search, err)
	}
}
