package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/ingest"
	"github.com/wamra/session-index/internal/store"
)

const (
	sidFish = "11111111-1111-1111-1111-111111111111"
	sidCode = "22222222-2222-2222-2222-222222222222"
)

func TestAggScores(t *testing.T) {
	a := &agg{}
	// Ranks 1, 2, 5, 6 and one miss: reciprocal ranks 1 + 1/2 + 1/5 + 1/6,
	// three of five in the first five.
	for i, rank := range []int{1, 2, 5, 6, 0} {
		a.add(rank, time.Duration(i+1)*time.Millisecond)
	}
	if a.n != 5 || a.rec5 != 3 {
		t.Errorf("n=%d rec5=%v", a.n, a.rec5)
	}
	if want := 1 + 0.5 + 0.2 + 1.0/6; a.rr < want-1e-12 || a.rr > want+1e-12 {
		t.Errorf("rr=%v, want %v", a.rr, want)
	}
}

// p95 is the smallest latency that at least 95% of the queries stay at or
// below (nearest rank).
func TestAggP95(t *testing.T) {
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	for _, tc := range []struct {
		n    int // latencies n, n-1, ..., 1 ms, added in descending order
		want time.Duration
	}{{0, 0}, {1, ms(1)}, {2, ms(2)}, {19, ms(19)}, {20, ms(19)}, {21, ms(20)}, {100, ms(95)}, {101, ms(96)}} {
		a := &agg{}
		for i := tc.n; i >= 1; i-- {
			a.add(1, ms(i))
		}
		if got := a.p95(); got != tc.want {
			t.Errorf("p95 of 1..%d ms = %v, want %v", tc.n, got, tc.want)
		}
		if tc.n > 1 && a.latencies[0] != ms(tc.n) {
			t.Errorf("p95 reordered the recorded latencies")
		}
	}
}

// givenArchive ingests two sessions: one about zebrafish, one that ran a
// command naming a file.
func givenArchive(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(sid, ts, text string) {
		p := filepath.Join(root, "proj", sid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		lines := fmt.Sprintf(`{"type":"user","uuid":"u-%s","sessionId":%q,"timestamp":%q,"cwd":"/w","message":{"role":"user","content":%q}}`, sid[:4], sid, ts, text) + "\n" +
			fmt.Sprintf(`{"type":"assistant","uuid":"a-%s","sessionId":%q,"timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`, sid[:4], sid, ts, "Understood: "+text) + "\n"
		if err := os.WriteFile(p, []byte(lines), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(sidFish, "2026-01-01T00:00:01Z", "Please investigate the zebrafish migration problem in detail")
	write(sidCode, "2026-02-01T00:00:01Z", "The parser in tokenizer_state.go drops the final newline of every file")
	db := filepath.Join(t.TempDir(), "archive.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sum, err := ingest.Sweep(context.Background(), st, root, "p")
	if err != nil || sum.Files != 2 || sum.Failed != 0 {
		t.Fatalf("sweep: %+v %v", sum, err)
	}
	return db
}

// whenRun runs the program with args and returns what it printed.
func whenRun(t *testing.T, args ...string) string {
	t.Helper()
	oldArgs, oldFlags, oldOut := os.Args, flag.CommandLine, os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Args = append([]string{"labeled_eval"}, args...)
	flag.CommandLine = flag.NewFlagSet("labeled_eval", flag.ContinueOnError)
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	defer func() {
		os.Args, flag.CommandLine, os.Stdout = oldArgs, oldFlags, oldOut
	}()
	main()
	w.Close()
	out := <-done
	r.Close()
	return out
}

// thenLine fails unless out has a line that starts with name and holds every
// wanted field.
func thenLine(t *testing.T, out, name string, fields ...string) {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if !strings.HasPrefix(l, name+" ") {
			continue
		}
		for _, f := range fields {
			if !strings.Contains(l, f) {
				t.Errorf("line %q lacks %q", l, f)
			}
		}
		return
	}
	t.Errorf("no line for %s in:\n%s", name, out)
}

func TestEvalReportsQualityPerCategory(t *testing.T) {
	db := givenArchive(t)
	// An embedding service that has no model: the run measures full text.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"model not found"}`, http.StatusNotFound)
	}))
	defer srv.Close()
	queries := filepath.Join(t.TempDir(), "queries.json")
	// Two queries find their session first, one names a session that no hit
	// can be, so MRR and Recall@5 are 2/3 overall, 1/2 for "natural" and 1
	// for "identifier".
	if err := os.WriteFile(queries, []byte(`[
		{"q": "zebrafish migration", "cat": "natural", "sid": "`+sidFish+`"},
		{"q": "zebrafish migration", "cat": "natural", "sid": "99999999-9999-9999-9999-999999999999"},
		{"q": "tokenizer_state.go", "cat": "identifier", "sid": "`+sidCode+`"}]`), 0o644); err != nil {
		t.Fatal(err)
	}

	out := whenRun(t, "--queries", queries, "--db", db, "--ollama", srv.URL)
	thenLine(t, out, "OVERALL", "n=3 ", "MRR=0.667", "R@5=0.667", "p95=")
	thenLine(t, out, "natural", "n=2 ", "MRR=0.500", "R@5=0.500")
	thenLine(t, out, "identifier", "n=1 ", "MRR=1.000", "R@5=1.000")
	// The identifier query is routed to full text and its top hit is found
	// without the tool-output index too.
	thenLine(t, out, "identifier fts-routed queries with hits:", "hits: 1;", "(tool_fts-only): 0 ")
	if !strings.Contains(out, "routes: map[") || !strings.Contains(out, "fts:") {
		t.Errorf("routes line: %s", out)
	}
	if strings.Contains(out, "excluded:") {
		t.Errorf("nothing is excluded without --before:\n%s", out)
	}
	if strings.Index(out, "OVERALL") > strings.Index(out, "\nidentifier ") || strings.Index(out, "\nidentifier ") > strings.Index(out, "\nnatural ") {
		t.Errorf("OVERALL comes first, then the categories by name:\n%s", out)
	}

	// --before drops the sessions started on or after the date: the code
	// session of February is no longer a hit, and --no-tool-fts leaves the
	// tool-output line out.
	out = whenRun(t, "--queries", queries, "--db", db, "--ollama", srv.URL, "--before", "2026-01-15T00:00:00Z", "--no-tool-fts")
	thenLine(t, out, "excluded:", "1 sessions", "(started >= 2026-01-15T00:00:00Z)")
	thenLine(t, out, "OVERALL", "n=3 ", "MRR=0.333", "R@5=0.333")
	thenLine(t, out, "natural", "n=2 ", "MRR=0.500")
	thenLine(t, out, "identifier", "n=1 ", "MRR=0.000", "R@5=0.000")
	if strings.Contains(out, "tool_fts-only") {
		t.Errorf("--no-tool-fts still prints the tool-output line:\n%s", out)
	}
}
