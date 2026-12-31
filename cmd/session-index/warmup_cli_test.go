package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/provider"
)

// warmOllama is a local Ollama that knows which models are installed and
// loaded, loads a model when a chat request has no messages (after loadDelay),
// and records every request in order.
type warmOllama struct {
	*httptest.Server
	mu        sync.Mutex
	installed map[string]bool
	loaded    map[string]bool
	loadDelay time.Duration
	// chat, when set, may answer a chat request that carries messages: it
	// returns true once it has written the reply. It runs without the lock held.
	chat func(rw http.ResponseWriter, r *http.Request, body []byte) bool
	// embed, when set, may answer an embed request the same way.
	embed func(rw http.ResponseWriter, r *http.Request, body []byte) bool
	calls []string // "tags", "ps", "warm", "chat", "embed"
}

func newWarmOllama(t *testing.T) *warmOllama {
	t.Helper()
	provider.ResetPrepared()
	t.Cleanup(provider.ResetPrepared)
	w := &warmOllama{
		installed: map[string]bool{"embeddinggemma:latest": true, "gemma4:e4b": true},
		loaded:    map[string]bool{"embeddinggemma:latest": true, "gemma4:e4b": true},
	}
	list := func(set map[string]bool) string {
		var es []string
		for n, ok := range set {
			if ok {
				es = append(es, fmt.Sprintf(`{"name":%q,"model":%q}`, n, n))
			}
		}
		return `{"models":[` + strings.Join(es, ",") + `]}`
	}
	w.Server = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.mu.Lock()
		defer w.mu.Unlock()
		switch r.URL.Path {
		case "/api/tags":
			w.calls = append(w.calls, "tags")
			fmt.Fprint(rw, list(w.installed))
		case "/api/ps":
			w.calls = append(w.calls, "ps")
			fmt.Fprint(rw, list(w.loaded))
		case "/api/embed":
			w.calls = append(w.calls, "embed")
			if hook := w.embed; hook != nil {
				w.mu.Unlock()
				// Locked again on the way out even when the hook panics, so the
				// deferred Unlock of the handler never unlocks an unlocked mutex.
				handled := func() bool { defer w.mu.Lock(); return hook(rw, r, body) }()
				if handled {
					return
				}
			}
			var req struct {
				Input []string `json:"input"`
			}
			json.Unmarshal(body, &req)
			vs := make([][]float32, len(req.Input))
			for i := range vs {
				v := make([]float32, 768)
				v[i%768] = 1
				vs[i] = v
			}
			json.NewEncoder(rw).Encode(map[string]any{"embeddings": vs})
		case "/api/chat":
			var req struct {
				Model    string `json:"model"`
				Messages []any  `json:"messages"`
			}
			json.Unmarshal(body, &req)
			if len(req.Messages) == 0 {
				w.calls = append(w.calls, "warm")
				w.mu.Unlock()
				time.Sleep(w.loadDelay)
				w.mu.Lock()
				w.loaded[req.Model] = true
				fmt.Fprint(rw, `{"done":true}`)
				return
			}
			w.calls = append(w.calls, "chat")
			if hook := w.chat; hook != nil {
				w.mu.Unlock()
				// Locked again on the way out even when the hook panics, so the
				// deferred Unlock of the handler never unlocks an unlocked mutex.
				handled := func() bool { defer w.mu.Lock(); return hook(rw, r, body) }()
				if handled {
					return
				}
			}
			fmt.Fprint(rw, `{"message":{"content":"Build output listing zorblax lines."}}`)
		default:
			rw.WriteHeader(404)
		}
	}))
	t.Cleanup(w.Close)
	return w
}

func (w *warmOllama) count(kind string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, c := range w.calls {
		if c == kind {
			n++
		}
	}
	return n
}

func (w *warmOllama) order() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Join(w.calls, ",")
}

func (w *warmOllama) reset() {
	w.mu.Lock()
	w.calls = nil
	w.mu.Unlock()
}

func (w *warmOllama) set(model string, installed, loaded bool) {
	w.mu.Lock()
	w.installed[model], w.loaded[model] = installed, loaded
	w.mu.Unlock()
}

// swept archives the asset fixture with its chunks embedded, so the summarizer
// has items and nothing waits in front of it.
func sweptAndEmbedded(t *testing.T, w *warmOllama, config string) {
	t.Helper()
	seedAssetsFixture(t)
	useConfig(t, config)
	t.Setenv("SESSION_INDEX_OLLAMA", w.URL)
	thenExit(t, whenRun(t, "sweep", "--embed"), 0)
	w.reset()
	provider.ResetPrepared()
}

func TestSummarizeColdModelIsLoadedOnceBeforeTheFirstSummary(t *testing.T) {
	w := newWarmOllama(t)
	sweptAndEmbedded(t, w, "")
	w.set("gemma4:e4b", true, false)
	r := whenRun(t, "summarize")
	thenExit(t, r, 0)
	if w.count("warm") != 1 || w.count("chat") == 0 {
		t.Fatalf("calls: %s", w.order())
	}
	order := w.order()
	if i, j := strings.Index(order, "warm"), strings.Index(order, "chat"); i < 0 || j < i {
		t.Fatalf("the load did not come before the first summary: %s", order)
	}
}

func TestSummarizeBudgetStartsAfterTheWarmUp(t *testing.T) {
	w := newWarmOllama(t)
	sweptAndEmbedded(t, w, "")
	w.set("gemma4:e4b", true, false)
	w.loadDelay = 2500 * time.Millisecond // longer than the budget below
	r := whenRun(t, "summarize", "--budget", "2s")
	thenExit(t, r, 0)
	if strings.Contains(r.out, "stopped at the budget") || strings.Contains(r.out, "summarized 0 items") || w.count("chat") == 0 {
		t.Fatalf("the warm-up was charged to the budget:\n%s\n%s\n%s", r.out, r.err, w.order())
	}
}

func TestSummarizeWarmUpModes(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		loaded       bool
		wantWarm     int
	}{
		{"auto, loaded: nothing to load", "", true, 0},
		{"auto, cold", "", false, 1},
		{"off, cold: no load", `{"warmup":{"mode":"off"}}`, false, 0},
		{"on, loaded: asks anyway", `{"warmup":{"mode":"on"}}`, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWarmOllama(t)
			sweptAndEmbedded(t, w, tc.config)
			w.set("gemma4:e4b", true, tc.loaded)
			thenExit(t, whenRun(t, "summarize"), 0)
			if w.count("warm") != tc.wantWarm || w.count("chat") == 0 {
				t.Fatalf("calls: %s", w.order())
			}
		})
	}
}

func TestSummarizeMissingModelSendsNothingAndSaysSoOnce(t *testing.T) {
	w := newWarmOllama(t)
	sweptAndEmbedded(t, w, "")
	w.set("gemma4:e4b", false, false)
	before := countOf(t, `SELECT count(*) FROM summaries`)
	r := whenRun(t, "summarize")
	thenExit(t, r, 1)
	want := fmt.Sprintf("summarize: model gemma4:e4b is not installed at %s; remaining items stay pending", w.URL)
	if strings.Count(r.err, want) != 1 {
		t.Fatalf("stderr: %q", r.err)
	}
	if w.count("chat") != 0 || w.count("warm") != 0 || countOf(t, `SELECT count(*) FROM summaries`) != before {
		t.Fatalf("calls: %s", w.order())
	}
}

func TestSummarizeLoadThatDoesNotFinishLeavesItemsPending(t *testing.T) {
	w := newWarmOllama(t)
	sweptAndEmbedded(t, w, `{"warmup":{"timeout_s":10}}`)
	w.set("gemma4:e4b", true, false)
	w.loadDelay = 12 * time.Second
	t0 := time.Now()
	r := whenRun(t, "summarize")
	thenExit(t, r, 1)
	if !strings.Contains(r.err, "did not finish loading in 10s") || strings.Count(r.err, "did not finish loading") != 1 || w.count("chat") != 0 {
		t.Fatalf("stderr %q calls %s", r.err, w.order())
	}
	if time.Since(t0) > 11500*time.Millisecond {
		t.Fatalf("waited %v for a 10 s limit", time.Since(t0))
	}
}

func TestSummarizeEmptyQueueAsksTheServerNothing(t *testing.T) {
	w := newWarmOllama(t)
	sweptAndEmbedded(t, w, "")
	thenExit(t, whenRun(t, "summarize"), 0)
	thenExit(t, whenRun(t, "embed"), 0) // the summaries' own chunks
	w.reset()
	provider.ResetPrepared()
	w.set("gemma4:e4b", true, false)
	r := whenRun(t, "summarize")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "summarized 0 items")
	w.assertIdle(t)
}

func TestEmbedMissingModelSendsNothingAndIsKept(t *testing.T) {
	w := newWarmOllama(t)
	seedAssetsFixture(t)
	useConfig(t, "")
	t.Setenv("SESSION_INDEX_OLLAMA", w.URL)
	thenExit(t, whenRun(t, "sweep"), 0)
	w.set("embeddinggemma:latest", false, false)
	w.reset()
	pending := countOf(t, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`)
	r := whenRun(t, "embed")
	want := fmt.Sprintf("embed: model embeddinggemma is not installed at %s; %d chunks stay pending", w.URL, pending)
	if r.code != 1 || strings.Count(r.err, want) != 1 {
		t.Fatalf("exit %d stderr %q, want %q", r.code, r.err, want)
	}
	if w.count("embed") != 0 || countOf(t, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`) != pending {
		t.Fatalf("calls: %s", w.order())
	}
	if _, what, ok := lastEmbedComplaint(dbPath()); !ok || !strings.Contains(what, "is not installed at") {
		t.Fatalf("embed.last: %q %v", what, ok)
	}
}

func TestEmbedNothingPendingAsksTheServerNothing(t *testing.T) {
	w := newWarmOllama(t)
	sweptAndEmbedded(t, w, "")
	thenExit(t, whenRun(t, "embed"), 0)
	w.reset()
	provider.ResetPrepared()
	thenExit(t, whenRun(t, "embed"), 0)
	w.assertIdle(t)
}

// assertIdle fails when the run asked the server anything but the model list
// the remote-model guard has always read before a run: no loaded-models check,
// no load, no text.
func (w *warmOllama) assertIdle(t *testing.T) {
	t.Helper()
	for _, k := range []string{"ps", "warm", "chat", "embed"} {
		if w.count(k) != 0 {
			t.Fatalf("an empty queue sent %q: %s", k, w.order())
		}
	}
	if w.count("tags") > 1 {
		t.Fatalf("an empty queue listed the models more than once: %s", w.order())
	}
}

func TestConfigSetWarmup(t *testing.T) {
	p := useConfig(t, "")
	if code, _, e := runCLI(t, "config", "set", "warmup.mode=off", "warmup.timeout_s=30"); code != 0 {
		t.Fatalf("set: %d %q", code, e)
	}
	cfg, err := loadConfig()
	if err != nil || cfg.Warmup.Mode != "off" || cfg.Warmup.TimeoutS != 30 {
		t.Fatalf("%+v %v (%s)", cfg.Warmup, err, p)
	}
	if code, out, _ := runCLI(t, "config"); code != 0 || !strings.Contains(out, `"mode": "off"`) || !strings.Contains(out, `"timeout_s": 30`) {
		t.Fatalf("config shows %q", out)
	}
	for _, bad := range []string{"warmup.mode=sometimes", "warmup.timeout_s=5", "warmup.timeout_s=901"} {
		if code, _, _ := runCLI(t, "config", "set", bad); code == 0 {
			t.Fatalf("%s was accepted", bad)
		}
	}
	// an empty mode and a zero limit restore the defaults
	if code, _, e := runCLI(t, "config", "set", "warmup.mode=", "warmup.timeout_s=0"); code != 0 {
		t.Fatalf("reset: %d %q", code, e)
	}
	if cfg, _ := loadConfig(); cfg.Warmup.Mode != "auto" || cfg.Warmup.TimeoutS != 120 {
		t.Fatalf("defaults: %+v", cfg.Warmup)
	}
}
