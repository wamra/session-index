package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCloudModelName(t *testing.T) {
	for name, want := range map[string]bool{
		"x:cloud": true, "x:120b-cloud": true, "X:CLOUD": true, "x:120B-Cloud": true,
		" x:cloud ": true, "x: cloud": true, "ns/x:cloud": true, "host:5000/ns/x:cloud": true,
		"x-cloud": true, "x:latest-cloud": true, "host:5000/x-cloud": true,
		"": false, "x": false, "x:latest": false, "cloud": false, "cloud:7b": false,
		"x-cloud:7b": false, "x:cloudy": false, "x:cloud-7b": false, "host:5000/x": false,
		"x:local": false, DefaultEmbedModel: false, DefaultSummarizeModel: false,
		DefaultAnthropicModel: false,
	} {
		if got := CloudModelName(name); got != want {
			t.Errorf("CloudModelName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestCheckModelNameFollowsTheProvider(t *testing.T) {
	for _, c := range []struct {
		prov, base string
		refused    bool
	}{
		{Ollama, DefaultOllamaURL, true},
		{Ollama, "http://192.168.1.20:11434", true},
		{Ollama, "https://ollama.example.com", true},
		{OpenAI, "http://localhost:11434/v1", true},
		{OpenAI, "http://10.0.0.5:11434", true},
		{OpenAI, DefaultOpenAIURL, false}, // already hosted: the provider is the choice
		{Anthropic, DefaultAnthropicURL, false},
		{Bedrock, "", false},
	} {
		err := CheckModelName(c.prov, c.base, "x:cloud")
		if errors.Is(err, ErrRemoteModel) != c.refused {
			t.Errorf("%s at %q: %v, refused want %v", c.prov, c.base, err, c.refused)
		}
	}
}

// A cloud name is refused by every operation without a request. Building the
// driver still works: archiving builds one and sends no text.
func TestCloudNamesAreRefusedWithoutARequest(t *testing.T) {
	var asked atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Add(1) }))
	defer srv.Close()
	ctx := context.Background()
	for _, prov := range []string{Ollama, OpenAI} {
		e, err := NewEmbedder(EmbedConfig{Provider: prov, BaseURL: srv.URL, Model: "x:cloud"})
		if err != nil {
			t.Fatal(err)
		}
		s, err := NewSummarizer(SummarizeConfig{Provider: prov, BaseURL: srv.URL, Model: "x:120b-cloud"})
		if err != nil {
			t.Fatal(err)
		}
		_, eerr := e.Embed(ctx, []string{"source"}, "")
		_, qerr := Query(ctx, e, "source")
		_, serr := s.Summarize(ctx, "system", "source", 5)
		for what, err := range map[string]error{
			"embed": eerr, "query": qerr, "summarize": serr, "verify": Verify(ctx, e),
			"embed health": e.Health(ctx), "summarize health": s.Health(ctx),
		} {
			if !errors.Is(err, ErrRemoteModel) {
				t.Errorf("%s %s: %v", prov, what, err)
			}
		}
	}
	if asked.Load() != 0 {
		t.Errorf("%d request(s)", asked.Load())
	}
}

func TestRemoteModelIsSystemic(t *testing.T) {
	if !IsSystemic(&RemoteModelError{"x", "why"}) {
		t.Fatal("a refusal must stop a drain, not park rows")
	}
}

func TestHealthRefusesAReportedRemoteModel(t *testing.T) {
	var sent atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			sent.Add(1)
		}
		switch r.URL.Path {
		case "/api/tags":
			w.Write([]byte(`{"models":[{"name":"alias:latest","remote_model":"far"}]}`))
		case "/v1/models":
			w.WriteHeader(403) // would make the health check probe with a request
		}
	}))
	defer srv.Close()
	for _, prov := range []string{Ollama, OpenAI} {
		e, _ := NewEmbedder(EmbedConfig{Provider: prov, BaseURL: srv.URL, Model: "alias"})
		s, _ := NewSummarizer(SummarizeConfig{Provider: prov, BaseURL: srv.URL, Model: "alias"})
		for _, err := range []error{e.Health(context.Background()), s.Health(context.Background())} {
			if !errors.Is(err, ErrRemoteModel) {
				t.Errorf("%s: %v", prov, err)
			}
		}
	}
	if sent.Load() != 0 {
		t.Errorf("sent %d request(s)", sent.Load())
	}
}

// A remote entry must not make a bare name count as installed.
func TestOllamaHealthDoesNotCountARemoteTagAsTheModel(t *testing.T) {
	s := server(t, 200, `{"models":[{"name":"big:120b-cloud"}]}`, nil)
	e := ollamaEmb(t, s.URL, "big")
	if err := e.Health(context.Background()); err == nil {
		t.Fatal("healthy")
	}
}

func TestRemoteGuard(t *testing.T) {
	remoteList := `{"models":[{"name":"alias:latest","model":"alias:latest","remote_host":"https://ollama.com:443"},{"name":"near:latest","model":"near:latest"}]}`
	for _, c := range []struct {
		name, prov, model string
		status            int
		body              string
		want              error // nil: the text is sent
	}{
		{"alias", Ollama, "alias", 200, remoteList, ErrRemoteModel},
		{"alias, long spelling", Ollama, "registry.ollama.ai/library/Alias:latest", 200, remoteList, ErrRemoteModel},
		{"alias over openai", OpenAI, "alias:latest", 200, remoteList, ErrRemoteModel},
		{"local next to a remote one", Ollama, "near", 200, remoteList, nil},
		{"another tag of the alias", Ollama, "alias:7b", 200, remoteList, nil},
		{"no list endpoint", Ollama, "near", 404, "", nil},
		{"ollama list fails", Ollama, "near", 500, "", ErrDown},
		{"ollama list forbidden", Ollama, "near", 403, "", ErrAuth},
		{"ollama list rejects the request", Ollama, "near", 400, "", ErrDown},
		{"ollama answer is no list", Ollama, "near", 200, "<html>", nil},
		{"openai server without the list", OpenAI, "near", 401, "", nil},
		{"openai server answers something else", OpenAI, "near", 200, `{"error":"unexpected endpoint"}`, nil},
		{"openai server fails", OpenAI, "near", 503, "", ErrDown},
	} {
		t.Run(c.name, func(t *testing.T) {
			var sent, asked atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					asked.Add(1)
					w.WriteHeader(c.status)
					w.Write([]byte(c.body))
					return
				}
				sent.Add(1)
				if strings.Contains(r.URL.Path, "chat") {
					w.Write([]byte(`{"message":{"content":"ok"},"choices":[{"message":{"content":"ok"}}]}`))
					return
				}
				w.Write([]byte(`{"embeddings":[[1,0]],"data":[{"embedding":[1,0]}]}`))
			}))
			defer srv.Close()
			e, err := NewEmbedder(EmbedConfig{Provider: c.prov, BaseURL: srv.URL, Model: c.model, Dims: 2})
			if err != nil {
				t.Fatal(err)
			}
			s, err := NewSummarizer(SummarizeConfig{Provider: c.prov, BaseURL: srv.URL, Model: c.model})
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				_, eerr := e.Embed(context.Background(), []string{"source"}, "")
				_, serr := s.Summarize(context.Background(), "system", "source", 5)
				for what, err := range map[string]error{"embed": eerr, "summarize": serr} {
					if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
						t.Errorf("%s: %v, want %v", what, err, c.want)
					}
				}
			}
			wantSent := int64(0)
			if c.want == nil {
				wantSent = 4
				if asked.Load() != 2 { // once per driver
					t.Errorf("asked the list %d times", asked.Load())
				}
			}
			if sent.Load() != wantSent {
				t.Errorf("sent %d request(s) with text, want %d", sent.Load(), wantSent)
			}
		})
	}
}
