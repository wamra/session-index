package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
)

// readyServer answers by path and records every request ("METHOD path").
type readyServer struct {
	*httptest.Server
	mu     sync.Mutex
	calls  []string
	bodies map[string]map[string]any
}

func (r *readyServer) paths() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.calls, " ")
}

func (r *readyServer) count(prefix string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, c := range r.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// newReadyServer: routes maps "METHOD path" to a status and body; an unlisted
// route answers 404.
func newReadyServer(t *testing.T, routes map[string][2]string) *readyServer {
	t.Helper()
	rs := &readyServer{bodies: map[string]map[string]any{}}
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		rs.mu.Lock()
		rs.calls = append(rs.calls, key)
		rs.bodies[key] = body
		rs.mu.Unlock()
		rt, ok := routes[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var code int
		fmt.Sscan(rt[0], &code)
		w.WriteHeader(code)
		fmt.Fprint(w, rt[1])
	}))
	t.Cleanup(rs.Close)
	return rs
}

const (
	tagsGemma = `{"models":[{"name":"gemma4:e4b","model":"gemma4:e4b"}]}`
	psGemma   = `{"models":[{"name":"gemma4:e4b","model":"gemma4:e4b","expires_at":"2030-01-01T00:00:00Z"}]}`
)

func ollamaSum(t *testing.T, url, model string) *OllamaSummarizer {
	t.Helper()
	s, err := NewSummarizer(SummarizeConfig{Provider: Ollama, BaseURL: url, Model: model})
	if err != nil {
		t.Fatal(err)
	}
	return s.(*OllamaSummarizer)
}

func TestOllamaReadyStates(t *testing.T) {
	cases := []struct {
		name   string
		routes map[string][2]string
		want   State
	}{
		{"loaded", map[string][2]string{"GET /api/tags": {"200", tagsGemma}, "GET /api/ps": {"200", psGemma}}, Ready},
		{"installed, not loaded", map[string][2]string{"GET /api/tags": {"200", tagsGemma}, "GET /api/ps": {"200", `{"models":[]}`}}, Cold},
		{"other model loaded", map[string][2]string{"GET /api/tags": {"200", tagsGemma}, "GET /api/ps": {"200", `{"models":[{"name":"x:1","model":"x:1"}]}`}}, Cold},
		{"not installed", map[string][2]string{"GET /api/tags": {"200", `{"models":[]}`}}, Missing},
		{"ps unavailable counts as ready", map[string][2]string{"GET /api/tags": {"200", tagsGemma}, "GET /api/ps": {"500", ""}}, Ready},
		{"ps not a list counts as ready", map[string][2]string{"GET /api/tags": {"200", tagsGemma}, "GET /api/ps": {"200", "nope"}}, Ready},
		{"tags 500 is down", map[string][2]string{"GET /api/tags": {"500", ""}}, Down},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs := newReadyServer(t, tc.routes)
			for name, r := range map[string]Readier{"embedder": ollamaEmb(t, rs.URL, "gemma4:e4b").(Readier), "summarizer": ollamaSum(t, rs.URL, "gemma4:e4b")} {
				st, err := r.Ready(context.Background())
				if err != nil || st != tc.want {
					t.Fatalf("%s: %v %v, want %v", name, st, err, tc.want)
				}
			}
			if n := rs.count("POST"); n != 0 {
				t.Fatalf("Ready sent %d POST requests: %s", n, rs.paths())
			}
		})
	}
}

func TestOllamaReadyUnreachableIsDown(t *testing.T) {
	rs := newReadyServer(t, nil)
	url := rs.URL
	rs.Close()
	st, err := ollamaSum(t, url, "gemma4:e4b").Ready(context.Background())
	if err != nil || st != Down {
		t.Fatalf("%v %v", st, err)
	}
}

func TestOllamaReadyRefusesCloudModel(t *testing.T) {
	rs := newReadyServer(t, map[string][2]string{"GET /api/tags": {"200", `{"models":[{"name":"big:cloud","model":"big:cloud","remote_host":"https://ollama.com"}]}`}})
	for _, model := range []string{"big:cloud", "big:latest"} {
		s := ollamaSum(t, rs.URL, model)
		_, err := s.Ready(context.Background())
		if model == "big:cloud" && !errors.Is(err, ErrRemoteModel) {
			t.Fatalf("%s: %v", model, err)
		}
	}
	// a remote entry the server reports under a plain name
	rs2 := newReadyServer(t, map[string][2]string{"GET /api/tags": {"200", `{"models":[{"name":"plain:1","model":"plain:1","remote_host":"https://x"}]}`}})
	if _, err := ollamaSum(t, rs2.URL, "plain:1").Ready(context.Background()); !errors.Is(err, ErrRemoteModel) {
		t.Fatalf("%v", err)
	}
	if rs2.count("GET /api/ps") != 0 || rs2.count("POST") != 0 {
		t.Fatalf("asked beyond the list: %s", rs2.paths())
	}
}

func TestOllamaWarmBodies(t *testing.T) {
	rs := newReadyServer(t, map[string][2]string{"POST /api/chat": {"200", `{"done":true}`}, "POST /api/embed": {"200", `{}`}})
	if err := ollamaSum(t, rs.URL, "gemma4:e4b").Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	b := rs.bodies["POST /api/chat"]
	msgs, ok := b["messages"].([]any)
	if rs.count("POST") != 1 || b["model"] != "gemma4:e4b" || !ok || len(msgs) != 0 || b["keep_alive"] != "15m" || b["stream"] != false {
		t.Fatalf("%s %+v", rs.paths(), b)
	}
	if _, has := b["options"]; has {
		t.Fatalf("warm-up sent options: %+v", b)
	}
	if err := ollamaEmb(t, rs.URL, "embeddinggemma").(Readier).Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rs.count("POST") != 1 {
		t.Fatalf("the embedder warm-up sent a request: %s", rs.paths())
	}
}

func TestOllamaWarmFailureIsAnError(t *testing.T) {
	rs := newReadyServer(t, map[string][2]string{"POST /api/chat": {"500", ""}})
	if err := ollamaSum(t, rs.URL, "m").Warm(context.Background()); err == nil {
		t.Fatal("want an error")
	}
}

func lmRoutes(listing string) map[string][2]string {
	return map[string][2]string{"GET /api/v1/models": {"200", listing}, "POST /api/v1/models/load": {"200", `{"status":"loaded"}`}, "GET /v1/models": {"200", `{"data":[]}`}}
}

func openaiSum(t *testing.T, url, model, keyEnv string) *OpenAISummarizer {
	t.Helper()
	s, err := NewSummarizer(SummarizeConfig{Provider: OpenAI, BaseURL: url + "/v1", Model: model, APIKeyEnv: keyEnv})
	if err != nil {
		t.Fatal(err)
	}
	return s.(*OpenAISummarizer)
}

func TestLMStudioStatesAndLoad(t *testing.T) {
	cases := []struct {
		name, listing string
		want          State
	}{
		{"loaded (models/key)", `{"models":[{"key":"qwen/q3","loaded_instances":[{"id":"qwen/q3"}]}]}`, Ready},
		{"not loaded (models/key)", `{"models":[{"key":"qwen/q3","loaded_instances":[]}]}`, Cold},
		{"loaded (data/id)", `{"data":[{"id":"qwen/q3","loaded_instances":[{}]}]}`, Ready},
		{"not loaded (data/id)", `{"data":[{"id":"qwen/q3","loaded_instances":[]}]}`, Cold},
		{"absent", `{"models":[{"key":"other","loaded_instances":[]}]}`, Missing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs := newReadyServer(t, lmRoutes(tc.listing))
			for name, r := range map[string]Readier{
				"embedder":   openaiEmb(t, rs.URL+"/v1", EmbedConfig{Model: "qwen/q3"}).(Readier),
				"summarizer": openaiSum(t, rs.URL, "qwen/q3", ""),
			} {
				st, err := r.Ready(context.Background())
				if err != nil || st != tc.want {
					t.Fatalf("%s: %v %v, want %v", name, st, err, tc.want)
				}
			}
			if rs.count("GET /v1/models") != 0 || rs.count("POST") != 0 {
				t.Fatalf("Ready went beyond the LM Studio list: %s", rs.paths())
			}
		})
	}
	rs := newReadyServer(t, lmRoutes(`{"models":[{"key":"qwen/q3","loaded_instances":[]}]}`))
	s := openaiSum(t, rs.URL, "qwen/q3", "")
	if st, _ := s.Ready(context.Background()); st != Cold {
		t.Fatal(st)
	}
	if err := s.Warm(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b := rs.bodies["POST /api/v1/models/load"]; rs.count("POST") != 1 || b["model"] != "qwen/q3" {
		t.Fatalf("%s %+v", rs.paths(), b)
	}
	e := openaiEmb(t, rs.URL+"/v1", EmbedConfig{Model: "qwen/q3"}).(Readier)
	e.Ready(context.Background())
	if err := e.Warm(context.Background()); err != nil || rs.count("POST") != 2 {
		t.Fatalf("%v %s", err, rs.paths())
	}
}

func TestLocalOpenAIWithoutLMStudioListFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name   string
		routes map[string][2]string
		want   State
	}{
		{"404", map[string][2]string{"GET /v1/models": {"200", `{"data":[]}`}}, Ready},
		{"405", map[string][2]string{"GET /api/v1/models": {"405", ""}, "GET /v1/models": {"200", `{"data":[]}`}}, Ready},
		{"not a list", map[string][2]string{"GET /api/v1/models": {"200", `<html>`}, "GET /v1/models": {"200", `{}`}}, Ready},
		{"entry without loaded_instances", map[string][2]string{"GET /api/v1/models": {"200", `{"data":[{"id":"m"}]}`}, "GET /v1/models": {"200", `{}`}}, Ready},
		{"down", map[string][2]string{"GET /v1/models": {"503", ""}}, Down},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rs := newReadyServer(t, tc.routes)
			s := openaiSum(t, rs.URL, "m", "")
			st, err := s.Ready(context.Background())
			if err != nil || st != tc.want {
				t.Fatalf("%v %v", st, err)
			}
			if err := s.Warm(context.Background()); err != nil || rs.count("POST") != 0 {
				t.Fatalf("Warm sent a request without an LM Studio list: %v %s", err, rs.paths())
			}
		})
	}
}

func TestLocalOpenAIUnreachableIsDown(t *testing.T) {
	rs := newReadyServer(t, nil)
	url := rs.URL
	rs.Close()
	st, err := openaiSum(t, url, "m", "").Ready(context.Background())
	if err != nil || st != Down {
		t.Fatalf("%v %v", st, err)
	}
}

func TestHostedOpenAINeverLoadsAndNeverBills(t *testing.T) {
	// A hosted address: the transport maps it to the fake server, so the base URL
	// the driver sees is not local.
	rs := newReadyServer(t, map[string][2]string{"GET /v1/models": {"403", `{"error":"forbidden"}`}, "POST /v1/chat/completions": {"200", ""}, "POST /v1/embeddings": {"200", ""}})
	redirect := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r2 := r.Clone(r.Context())
		r2.URL.Scheme, r2.URL.Host = "http", strings.TrimPrefix(rs.URL, "http://")
		return http.DefaultTransport.RoundTrip(r2)
	})}
	if Hosted(OpenAI, "https://api.example.com") != true {
		t.Fatal("test address must be hosted")
	}
	s := &OpenAISummarizer{BaseURL: "https://api.example.com", Model: "gpt", HTTP: redirect}
	e := &OpenAIEmbedder{BaseURL: "https://api.example.com", Model: "emb", HTTP: redirect}
	for name, r := range map[string]Readier{"summarizer": s, "embedder": e} {
		st, err := r.Ready(context.Background())
		if err != nil || st != Ready {
			t.Fatalf("%s: 403 listing: %v %v", name, st, err)
		}
		if err := r.Warm(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := rs.paths(); got != "GET /v1/models GET /v1/models" {
		t.Fatalf("requests: %s", got)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAnthropicReady(t *testing.T) {
	for _, tc := range []struct {
		code int
		want State
	}{{200, Ready}, {401, Ready}, {403, Ready}, {500, Down}, {529, Down}} {
		rs := newReadyServer(t, map[string][2]string{"GET /v1/models": {fmt.Sprint(tc.code), "{}"}})
		s, err := NewSummarizer(SummarizeConfig{Provider: Anthropic, BaseURL: rs.URL, Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		st, err := s.(Readier).Ready(context.Background())
		if err != nil || st != tc.want {
			t.Fatalf("%d: %v %v", tc.code, st, err)
		}
		if err := s.(Readier).Warm(context.Background()); err != nil || rs.paths() != "GET /v1/models" {
			t.Fatalf("%v %s", err, rs.paths())
		}
	}
	rs := newReadyServer(t, nil)
	url := rs.URL
	rs.Close()
	s, _ := NewSummarizer(SummarizeConfig{Provider: Anthropic, BaseURL: url, Model: "m"})
	if st, err := s.(Readier).Ready(context.Background()); err != nil || st != Down {
		t.Fatalf("%v %v", st, err)
	}
}

func TestBedrockReadyMakesNoCall(t *testing.T) {
	api := &fakeAPI{
		invoke: func(int, *bedrockruntime.InvokeModelInput) (*bedrockruntime.InvokeModelOutput, error) {
			return nil, errors.New("called")
		},
		converse: func(int, *bedrockruntime.ConverseInput) (*bedrockruntime.ConverseOutput, error) {
			return nil, errors.New("called")
		},
	}
	for _, r := range []Readier{bedrockEmb(t, api, EmbedConfig{Model: "amazon.titan-embed-text-v2:0"}), bedrockSum(t, api, "m")} {
		if st, err := r.Ready(context.Background()); err != nil || st != Ready {
			t.Fatalf("%v %v", st, err)
		}
		if err := r.Warm(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(api.invokes) != 0 || len(api.converses) != 0 {
		t.Fatalf("%d invokes, %d converses", len(api.invokes), len(api.converses))
	}
}

// fakeReadier scripts a Readier.
type fakeReadier struct {
	state    State
	err      error
	warm     func(context.Context) error
	readies  int
	warmings int
}

func (f *fakeReadier) Ready(context.Context) (State, error) { f.readies++; return f.state, f.err }
func (f *fakeReadier) Warm(ctx context.Context) error {
	f.warmings++
	if f.warm != nil {
		return f.warm(ctx)
	}
	return nil
}

func TestPrepareModeMatrix(t *testing.T) {
	cases := []struct {
		state      State
		mode       string
		wantWarm   int
		wantReturn State
	}{
		{Ready, WarmupAuto, 0, Ready}, {Ready, WarmupOn, 1, Ready}, {Ready, WarmupOff, 0, Ready},
		{Cold, WarmupAuto, 1, Ready}, {Cold, WarmupOn, 1, Ready}, {Cold, WarmupOff, 0, Cold},
		{Missing, WarmupAuto, 0, Missing}, {Missing, WarmupOn, 0, Missing}, {Missing, WarmupOff, 0, Missing},
		{Down, WarmupAuto, 0, Down}, {Down, WarmupOn, 0, Down}, {Down, WarmupOff, 0, Down},
	}
	for _, tc := range cases {
		f := &fakeReadier{state: tc.state}
		st, err := Prepare(context.Background(), f, tc.mode, time.Second)
		if err != nil || st != tc.wantReturn || f.warmings != tc.wantWarm {
			t.Errorf("%v/%s: state %v err %v warms %d, want %v/%d", tc.state, tc.mode, st, err, f.warmings, tc.wantReturn, tc.wantWarm)
		}
	}
}

func TestPrepareWarmTimeoutAndFailure(t *testing.T) {
	slow := &fakeReadier{state: Cold, warm: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
	t0 := time.Now()
	st, err := Prepare(context.Background(), slow, WarmupAuto, 50*time.Millisecond)
	var we *WarmError
	if !errors.As(err, &we) || st != Cold || time.Since(t0) > 2*time.Second {
		t.Fatalf("%v %v after %v", st, err, time.Since(t0))
	}
	if errors.Is(err, ErrDown) {
		t.Fatal("a load that did not finish is not an unreachable server")
	}
	failing := &fakeReadier{state: Cold, warm: func(context.Context) error { return errors.New("boom") }}
	if _, err := Prepare(context.Background(), failing, WarmupOn, time.Second); !errors.As(err, &we) {
		t.Fatalf("%v", err)
	}
	// the caller's own cancellation is not a warm-up failure
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Prepare(ctx, &fakeReadier{state: Cold, warm: func(c context.Context) error { return c.Err() }}, WarmupAuto, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	// an error from Ready comes back as it is
	refused := &fakeReadier{state: Down, err: &RemoteModelError{"m", "why"}}
	if _, err := Prepare(context.Background(), refused, WarmupOn, time.Second); !errors.Is(err, ErrRemoteModel) || refused.warmings != 0 {
		t.Fatalf("%v", err)
	}
}

func TestGateOutcomesAndCache(t *testing.T) {
	ResetPrepared()
	ctx := context.Background()
	missing := &fakeReadier{state: Missing}
	var me *MissingError
	if err := Gate(ctx, missing, WarmupAuto, time.Second, "m", "http://h"); !errors.As(err, &me) || me.Model != "m" || me.Where != "http://h" {
		t.Fatalf("%v", err)
	}
	if err := Gate(ctx, &fakeReadier{state: Down}, WarmupAuto, time.Second, "m", "http://h"); !errors.Is(err, ErrDown) {
		t.Fatalf("%v", err)
	}
	if err := Gate(ctx, struct{}{}, WarmupAuto, time.Second, "m", "w"); err != nil {
		t.Fatalf("a driver without Ready is let through: %v", err)
	}
	ok := &fakeReadier{state: Cold}
	for i := 0; i < 3; i++ {
		if err := Gate(ctx, ok, WarmupAuto, time.Second, "m2", "http://h"); err != nil {
			t.Fatal(err)
		}
	}
	if ok.readies != 1 || ok.warmings != 1 {
		t.Fatalf("asked %d times, warmed %d times; want once each", ok.readies, ok.warmings)
	}
	slow := &fakeReadier{state: Cold, warm: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
	var we *WarmError
	if err := Gate(ctx, slow, WarmupAuto, 20*time.Millisecond, "m3", "w"); !errors.As(err, &we) || we.Model != "m3" {
		t.Fatalf("%v", err)
	}
}
