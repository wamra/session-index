package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// embeddedCount reads N of the "embedded N chunks" line.
func embeddedCount(t *testing.T, out string) int {
	t.Helper()
	m := regexp.MustCompile(`(?m)^embedded (\d+) chunks`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no 'embedded N chunks' line:\n%s", out)
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// `embed` embeds every pending chunk and says how many are left; --max stops
// after about N; an embedder that cannot be reached exits 1 and leaves the
// chunks pending.
func TestCLIEmbedDrainsPendingChunks(t *testing.T) {
	givenWorkArchive(t)
	chunks := countOf(t, `SELECT count(*) FROM chunks`)
	if chunks < 3 {
		t.Fatalf("the fixture has %d chunks; the test needs a few", chunks)
	}
	thenExit(t, whenRun(t, "embed", "--batch", "many"), 2)
	thenExit(t, whenRun(t, "embed", "--no-such-flag"), 2)

	r := whenRun(t, "embed")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "warning: ollama unreachable at http://127.0.0.1:1; embedded 0 chunks, rest stay pending")
	thenStdoutLacks(t, r, "chunks pending")
	if n := countOf(t, `SELECT count(*) FROM chunk_vec`); n != 0 {
		t.Fatalf("%d vectors stored by a failed run", n)
	}

	// --max 1 sends one chunk per request and stops once one is embedded.
	// The embedder answers its first request and holds every later one until
	// the command gives it up, so the bound does not depend on timing: a run
	// that respects --max embeds exactly one chunk. (A run that ignored it
	// would get its held requests answered after heldFor and embed them all.)
	const heldFor = 3 * time.Second
	var requests atomic.Int32
	plain := fakeOllama(t)
	held := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read the request first: the server only notices that the client
		// gave up once the body has been consumed.
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if r.URL.Path == "/api/embed" && requests.Add(1) > 1 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(heldFor):
			}
		}
		plain.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(held.Close)
	t.Setenv("SESSION_INDEX_OLLAMA", held.URL)
	r = whenRun(t, "embed", "--max", "1", "--batch", "0")
	thenExit(t, r, 0)
	first := embeddedCount(t, r.out)
	stored := countOf(t, `SELECT count(*) FROM chunk_vec`)
	if first != 1 || stored != 1 {
		t.Fatalf("--max 1 embedded %d of %d chunks, %d vectors stored:\n%s", first, chunks, stored, r.out)
	}
	thenStdoutHas(t, r, "embedded 1 chunks (stopped early)", fmt.Sprintf("\n%d chunks pending\n", chunks-1))

	t.Setenv("SESSION_INDEX_OLLAMA", plain.URL)
	r = whenRun(t, "embed", "--max", "1000")
	thenExit(t, r, 0)
	if rest := embeddedCount(t, r.out); rest != chunks-first {
		t.Fatalf("the second run embedded %d chunks, want the remaining %d:\n%s", rest, chunks-first, r.out)
	}
	thenStdoutHas(t, r, "\n0 chunks pending\n")
	if n := countOf(t, `SELECT count(*) FROM chunk_vec`); n != chunks {
		t.Fatalf("%d vectors for %d chunks", n, chunks)
	}

	// Nothing left: a run embeds nothing.
	r = whenRun(t, "embed")
	thenExit(t, r, 0)
	if r.out != "embedded 0 chunks\n0 chunks pending\n" {
		t.Fatalf("an idle run printed %q", r.out)
	}
}

// Changing the embedding model of an archive that has vectors is refused
// until the derived data is rebuilt.
func TestCLIEmbedRefusesAnotherModelUntilRebuilt(t *testing.T) {
	givenWorkArchive(t)
	srv := fakeOllama(t)
	t.Setenv("SESSION_INDEX_OLLAMA", srv.URL)
	thenExit(t, whenRun(t, "embed"), 0)
	before := countOf(t, `SELECT count(*) FROM chunk_vec`)

	givenConfig(t, `{"embed": {"model": "another-embedding-model", "dims": 768}}`)
	r := whenRun(t, "embed")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "rebuild-derived")
	if n := countOf(t, `SELECT count(*) FROM chunk_vec`); n != before {
		t.Fatalf("vectors changed from %d to %d under a refused model", before, n)
	}

	// A config that does not validate stops embed and summarize at the open.
	givenConfig(t, `{"embed": {"provider": "no-such-provider"}}`)
	for _, cmd := range []string{"embed", "summarize"} {
		r = whenRun(t, cmd)
		thenExit(t, r, 1)
		thenStderrHas(t, r, "open archive: config "+configPath())
	}
}

// `embed --summarize-budget` summarizes pending items after the drain and
// embeds the summaries it wrote.
func TestCLIEmbedThenSummarizeWithinTheBudget(t *testing.T) {
	seedAssetsFixture(t)
	t.Setenv("SESSION_INDEX_OLLAMA", fakeOllama(t).URL)
	thenExit(t, whenRun(t, "sweep"), 0)
	r := whenRun(t, "embed", "--summarize-budget", "1m")
	thenExit(t, r, 0)
	done := countOf(t, `SELECT count(*) FROM summaries WHERE text<>'' AND model NOT LIKE 'failed:%'`)
	if done == 0 {
		t.Fatalf("no summary was written:\n%s\n%s", r.out, r.err)
	}
	thenStdoutHas(t, r, fmt.Sprintf("summarized %d items (0 failed)", done), "\n0 chunks pending\n")
	// Every chunk, the summaries' included, has its vector.
	if c, v := countOf(t, `SELECT count(*) FROM chunks`), countOf(t, `SELECT count(*) FROM chunk_vec`); c != v {
		t.Fatalf("%d chunks, %d vectors", c, v)
	}
	if n := countOf(t, `SELECT count(*) FROM chunks WHERE kind='summary'`); n == 0 {
		t.Fatal("the summaries were not indexed as chunks")
	}
}

// summarize: what its flags refuse, --kind narrows what is summarized, and a
// summarizer that cannot be reached exits 1 with the items left pending.
func TestCLISummarizeFlagsKindsAndUnreachable(t *testing.T) {
	seedAssetsFixture(t)
	srv := fakeOllama(t)
	t.Setenv("SESSION_INDEX_OLLAMA", srv.URL)
	thenExit(t, whenRun(t, "sweep"), 0)

	for _, args := range [][]string{{"summarize", "a", "b", "--retry-failed"}, {"summarize", "timeout"}} {
		r := whenRun(t, args...)
		thenExit(t, r, 2)
		thenStderrHas(t, r, "summarize: usage: summarize [flags] [--retry-failed [REASON]]")
	}
	r := whenRun(t, "summarize", "--ignore-backlog", "--kind", "tool,bogus")
	thenExit(t, r, 2)
	thenStderrHas(t, r, `summarize: unknown --kind "bogus" (tool, change, asset)`)
	thenExit(t, whenRun(t, "summarize", "--ignore-backlog", "--max", "x"), 2)
	if n := countOf(t, `SELECT count(*) FROM summaries`); n != 0 {
		t.Fatalf("%d summaries written by refused runs", n)
	}

	t.Setenv("SESSION_INDEX_OLLAMA", "http://127.0.0.1:1")
	r = whenRun(t, "summarize", "--ignore-backlog", "--kind", "change")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "summarize: ollama unreachable at http://127.0.0.1:1", "remaining items stay pending")
	if n := countOf(t, `SELECT count(*) FROM summaries`); n != 0 {
		t.Fatalf("%d summaries written without a summarizer", n)
	}

	t.Setenv("SESSION_INDEX_OLLAMA", srv.URL)
	r = whenRun(t, "summarize", "--ignore-backlog", "--kind", " change , ", "--budget", "1m", "--parallel", "2")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "summarized 1 items (0 failed)", "(parallel 2, model ollama:")
	// The file change is summarized (the fake answers a file change with this
	// text); the tool output is left for a run that includes its kind.
	var text string
	st, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.DB().QueryRow(`SELECT text FROM summaries WHERE change_id IS NOT NULL`).Scan(&text); err != nil || text != "Replaced foo with bar in main.go quasarflux handler." {
		t.Fatalf("change summary %q (%v)", text, err)
	}
	if n := countOf(t, `SELECT count(*) FROM summaries WHERE change_id IS NULL`); n != 0 {
		t.Fatalf("%d summaries of other kinds under --kind change", n)
	}
}

// Embedding comes before summarizing: while transcript chunks wait for their
// vectors, summarize writes nothing and says why; after the drain it runs, and
// the chunks its own summaries add do not stop it.
func TestCLISummarizeWaitsForTheEmbedBacklog(t *testing.T) {
	seedAssetsFixture(t)
	t.Setenv("SESSION_INDEX_OLLAMA", fakeOllama(t).URL)
	thenExit(t, whenRun(t, "sweep"), 0)
	waiting := countOf(t, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`)
	if waiting == 0 {
		t.Fatal("the fixture left nothing to embed")
	}

	r := whenRun(t, "summarize")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "summarized 0 items (0 failed)",
		fmt.Sprintf("summarize: stopped, %d chunks are waiting to be embedded; embedding comes first (run `session-index embed`, or pass --ignore-backlog)", waiting))
	if n := countOf(t, `SELECT count(*) FROM summaries`); n != 0 {
		t.Fatalf("%d summaries written ahead of the embed backlog", n)
	}

	thenExit(t, whenRun(t, "embed"), 0)
	r = whenRun(t, "summarize")
	thenExit(t, r, 0)
	done := countOf(t, `SELECT count(*) FROM summaries WHERE text<>'' AND model NOT LIKE 'failed:%'`)
	if done < 2 {
		t.Fatalf("%d summaries after the drain; the run stopped at its own summary chunks:\n%s\n%s", done, r.out, r.err)
	}
	thenStdoutHas(t, r, fmt.Sprintf("summarized %d items (0 failed)", done))
}

// A summarize run is bounded: ten minutes unless --budget says otherwise, and
// a run that stops at its budget says so.
func TestCLISummarizeBudgetStopsAndSaysSo(t *testing.T) {
	if defaultSummarizeBudget != 10*time.Minute {
		t.Fatalf("default budget %s", defaultSummarizeBudget)
	}
	seedAssetsFixture(t)
	t.Setenv("SESSION_INDEX_OLLAMA", fakeOllama(t).URL)
	thenExit(t, whenRun(t, "sweep", "--embed"), 0)
	r := whenRun(t, "summarize", "--budget", "1ns")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "summarize: stopped at the budget of 1ns; remaining items stay pending (run again, or --budget 0 for no limit)")
}
