package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/metrics"
)

// tokenOllama is fakeOllama that also reports token counts, as Ollama does.
func tokenOllama(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags", "/api/ps": // the models are installed and loaded
			fmt.Fprint(w, `{"models":[{"name":"embeddinggemma:latest","model":"embeddinggemma:latest"},{"name":"gemma4:e4b","model":"gemma4:e4b"}]}`)
		case "/api/embed":
			var req struct {
				Input []string `json:"input"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			vs := make([][]float32, len(req.Input))
			for i := range vs {
				v := make([]float32, 768)
				v[i%768] = 1
				vs[i] = v
			}
			json.NewEncoder(w).Encode(map[string]any{"embeddings": vs, "prompt_eval_count": 7 * len(req.Input)})
		case "/api/chat":
			io.Copy(io.Discard, r.Body)
			fmt.Fprint(w, `{"message":{"content":"Build output listing zorblax lines."},"prompt_eval_count":120,"eval_count":9}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The models and search parts of status: what each model made comes from the
// archive, how fast it ran and what search did come from the metrics log that
// embed, summarize, search and show write beside the archive.
func TestStatusModelsAndSearchMetrics(t *testing.T) {
	seedAssetsFixture(t)
	t.Setenv("SESSION_INDEX_OLLAMA", tokenOllama(t).URL)
	for _, args := range [][]string{{"sweep", "--embed"}, {"summarize"}, {"embed"}} {
		if code, out, e := runCLI(t, args...); code != 0 {
			t.Fatalf("%v: %d %s %s", args, code, out, e)
		}
	}
	// Three searches: one that finds nothing, one answered by full text, one that runs both legs.
	if code, _, e := runCLI(t, "search", "nosuchtokenanywhere", "--mode", "fts"); code != 0 {
		t.Fatalf("search: %d %s", code, e)
	}
	code, out, e := runCLI(t, "search", "zebrafish", "--mode", "fts", "--json")
	var js struct {
		Hits []struct {
			SessionID string `json:"session_id"`
		} `json:"hits"`
	}
	if err := json.Unmarshal([]byte(out), &js); code != 0 || err != nil || len(js.Hits) == 0 {
		t.Fatalf("search: %d %v %s %s", code, err, out, e)
	}
	if code, _, e := runCLI(t, "search", "zebrafish migration", "--mode", "hybrid"); code != 0 {
		t.Fatalf("hybrid search: %d %s", code, e)
	}
	if code, _, e := runCLI(t, "show", js.Hits[0].SessionID); code != 0 {
		t.Fatalf("show: %d %s", code, e)
	}

	logFile := filepath.Join(filepath.Dir(os.Getenv("SESSION_INDEX_DB")), metrics.FileName)
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("no metrics log: %v", err)
	}
	for _, private := range []string{"zebrafish", "nosuchtoken", js.Hits[0].SessionID} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("the log must hold no query text and no plain ids, found %q in:\n%s", private, raw)
		}
	}

	code, out, e = runCLI(t, "status", "--json")
	if code != 0 {
		t.Fatalf("status: %d %s", code, e)
	}
	var doc statusDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	ix := doc.Indexes[0]
	by := map[string]statusModel{}
	for _, m := range ix.Models {
		if m.Current {
			by[m.Stage] = m
		}
	}
	emb, sum := by[metrics.StageEmbed], by[metrics.StageSummarize]
	if emb.Items.Done == 0 || emb.Items.Done != emb.Items.Total || emb.Unit != "chunks" || !strings.HasPrefix(emb.Model, "ollama|") || len(emb.ByDay) == 0 {
		t.Fatalf("embed model: %+v", emb)
	}
	if emb.Speed == nil || emb.Speed.Items != emb.Items.Done || emb.Speed.TokIn != 7*emb.Items.Done || emb.Speed.CharsIn == 0 || emb.Speed.Calls == 0 {
		t.Fatalf("embed speed: %+v", emb.Speed)
	}
	if sum.Items.Done != 3 || !strings.HasPrefix(sum.Model, "ollama:") {
		t.Fatalf("summarize model: %+v", sum)
	}
	if sum.Speed == nil || sum.Speed.Items != 3 || sum.Speed.TokIn != 360 || sum.Speed.TokOut != 27 || sum.Speed.CharsOut == 0 {
		t.Fatalf("summarize speed: %+v", sum.Speed)
	}
	s := ix.Search
	if s == nil || s.Searches != 3 || s.Zero != 1 || s.Opened != 1 || s.Opens != 1 || s.EmbedCount != 1 {
		t.Fatalf("search: %+v", s)
	}
	routes := map[string]metrics.RouteStats{}
	for _, r := range s.Routes {
		routes[r.Route] = r
	}
	if routes["fts"].Searches != 2 || routes["hybrid"].Searches != 1 || len(s.Legs) == 0 {
		t.Fatalf("routes %+v legs %+v", s.Routes, s.Legs)
	}

	// status itself measures nothing.
	after, _ := os.ReadFile(logFile)
	if string(after) != string(raw) {
		t.Fatal("status wrote to the metrics log")
	}
}

func TestMetricsOffWritesNoLog(t *testing.T) {
	_, db := seedRoot(t)
	t.Setenv("SESSION_INDEX_METRICS", "off")
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	if code, _, e := runCLI(t, "search", "zebrafish", "--mode", "fts"); code != 0 {
		t.Fatalf("search %d %s", code, e)
	}
	if code, _, e := runCLI(t, "show", tsid); code != 0 {
		t.Fatalf("show %d %s", code, e)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(db), metrics.FileName)); err == nil {
		t.Fatal("a metrics log was written with SESSION_INDEX_METRICS=off")
	}
	code, out, _ := runCLI(t, "status", "--json")
	if code != 0 || strings.Contains(out, `"search"`) || strings.Contains(out, `"speed": {`) {
		t.Fatalf("status reports measurements that were never taken: %s", out)
	}
}
