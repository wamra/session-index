package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/store"
)

// modelServer is a fake local model server that records every request. The
// models named in remote are listed with a remote_host.
type modelServer struct {
	*httptest.Server
	mu          sync.Mutex
	lists, text int
}

func newModelServer(t *testing.T, remote ...string) *modelServer {
	t.Helper()
	m := &modelServer{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		switch r.URL.Path {
		case "/api/tags":
			m.lists++
			entries := []string{`{"name":"embeddinggemma:latest"}`, `{"name":"gemma4:e4b"}`}
			for _, n := range remote {
				entries = append(entries, fmt.Sprintf(`{"name":%q,"remote_model":"far","remote_host":"https://hosted.invalid:443"}`, n))
			}
			if len(remote) > 0 {
				entries = entries[len(entries)-len(remote):]
			}
			fmt.Fprintf(w, `{"models":[%s]}`, strings.Join(entries, ","))
		default:
			b, _ := io.ReadAll(r.Body)
			if len(b) > 0 {
				m.text++
			}
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *modelServer) counts() (lists, text int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lists, m.text
}

// sweptArchive archives the seed transcript with the default configuration.
func sweptArchive(t *testing.T) {
	t.Helper()
	seedRoot(t)
	useConfig(t, "")
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
}

func useModels(t *testing.T, m *modelServer, config string) {
	t.Helper()
	useConfig(t, strings.ReplaceAll(config, "URL", m.URL))
	t.Setenv("SESSION_INDEX_OLLAMA", m.URL)
}

// untouched fails when a chunk left the pending state or an item was counted
// as sent to a provider.
func untouched(t *testing.T) {
	t.Helper()
	st, err := store.OpenReadOnly(dbPath())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var chunks, pending, used int
	if err := st.DB().QueryRow(`SELECT count(*), count(*) FILTER (WHERE embedded_at IS NULL) FROM chunks`).Scan(&chunks, &pending); err != nil {
		t.Fatal(err)
	}
	if chunks == 0 || pending != chunks {
		t.Fatalf("%d of %d chunks pending", pending, chunks)
	}
	for _, kind := range []string{store.UsageEmbed, store.UsageSummarize} {
		n, err := store.UsageToday(t.Context(), st.DB(), kind, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		used += n
	}
	if used != 0 {
		t.Fatalf("%d item(s) counted as sent", used)
	}
}

// refusedCases are the ways a local server can be asked to run a hosted model.
var refusedCases = []struct {
	name, config string
	remote       []string
	listed       bool // the refusal needs the server's model list
}{
	{name: "ollama cloud name", config: `{"embed":{"model":"x:cloud"},"summarize":{"model":"y:120b-cloud"}}`},
	{name: "openai local cloud name", config: `{"embed":{"provider":"openai","base_url":"URL","model":"x:cloud","dims":768},"summarize":{"provider":"openai","base_url":"URL","model":"y:120b-cloud"}}`},
	{name: "ollama remote alias", config: `{}`, remote: []string{"embeddinggemma:latest", "gemma4:e4b"}, listed: true},
	{name: "openai local remote alias", config: `{"embed":{"provider":"openai","base_url":"URL","model":"embeddinggemma","dims":768},"summarize":{"provider":"openai","base_url":"URL","model":"gemma4:e4b"}}`, remote: []string{"embeddinggemma:latest", "gemma4:e4b"}, listed: true},
}

func TestCLIRefusesHostedModelsBehindALocalServer(t *testing.T) {
	for _, c := range refusedCases {
		t.Run(c.name, func(t *testing.T) {
			sweptArchive(t)
			m := newModelServer(t, c.remote...)
			useModels(t, m, c.config)
			for _, args := range [][]string{
				{"embed"},
				{"embed", "--summarize-budget", "5s"},
				{"summarize"},
				{"open"},
				{"open", "--brief"},
				{"search", "zebrafish migration problem", "--mode", "vector"},
				{"search", "zebrafish migration problem", "--mode", "hybrid"},
			} {
				code, out, e := runCLI(t, args...)
				if code == 0 || !strings.Contains(out+e, "refused") {
					t.Errorf("%v: exit %d\n%s%s", args, code, out, e)
				}
			}
			// auto search answers from full text and says why, on the prose
			// route and on the identifier route that fell through to vectors
			for q, hit := range map[string]bool{"zebrafish migration problem": true, "no_such_identifier_here": false} {
				code, out, e := runCLI(t, "search", q)
				if code != 0 || strings.Count(e, "refused") != 1 || strings.Contains(out, tsid[:8]) != hit {
					t.Errorf("search %q: exit %d\n%s%s", q, code, out, e)
				}
			}
			code, out, e := runCLI(t, "doctor")
			for _, want := range []string{"embed health: FAILED", "summarize health: FAILED"} {
				if code == 0 || !strings.Contains(out, want) {
					t.Errorf("doctor: exit %d, lacks %q\n%s%s", code, want, out, e)
				}
			}
			if n := strings.Count(out, "refused"); n < 2 {
				t.Errorf("doctor names the refusal %d time(s)\n%s", n, out)
			}
			lists, text := m.counts()
			if text != 0 {
				t.Errorf("%d request(s) carried a body", text)
			}
			if !c.listed && lists != 0 {
				t.Errorf("a name refusal asked the server %d time(s)", lists)
			}
			untouched(t)
		})
	}
}

func TestCLIModelFlagCannotSelectAHostedModel(t *testing.T) {
	sweptArchive(t)
	m := newModelServer(t)
	useModels(t, m, `{}`)
	for _, cmd := range []string{"summarize", "open"} {
		code, out, e := runCLI(t, cmd, "--model", "y:cloud")
		if code == 0 || !strings.Contains(out+e, "refused") {
			t.Errorf("%s: exit %d\n%s%s", cmd, code, out, e)
		}
	}
	if lists, text := m.counts(); lists+text != 0 {
		t.Errorf("%d list and %d text request(s)", lists, text)
	}
	untouched(t)
}

// Archiving sends no text to a model, so a refused model must not stop it.
func TestCLIArchivesWithARefusedModelConfigured(t *testing.T) {
	seedRoot(t)
	m := newModelServer(t)
	useModels(t, m, `{"embed":{"model":"x:cloud"},"summarize":{"model":"y:cloud"}}`)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	if code, out, e := runCLI(t, "search", "zebrafish", "--mode", "fts"); code != 0 || !strings.Contains(out, tsid[:8]) {
		t.Fatalf("search %d %s%s", code, out, e)
	}
	if lists, text := m.counts(); lists+text != 0 {
		t.Errorf("%d list and %d text request(s)", lists, text)
	}
	untouched(t)
}

func TestCLIRebuildDerivedRefusesBeforeDroppingAnything(t *testing.T) {
	sweptArchive(t)
	m := newModelServer(t, "embeddinggemma:latest")
	useModels(t, m, `{}`)
	code, out, e := runCLI(t, "rebuild-derived")
	if code == 0 || !strings.Contains(e, "refused") || strings.Contains(out, "re-derived") {
		t.Fatalf("exit %d\n%s%s", code, out, e)
	}
}
