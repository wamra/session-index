package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/cucumber/godog"

	"github.com/wamra/session-index/internal/bddtest"
)

// Scenarios of what each driver says about its model (features_behaviour).
// The steps use the helpers of ready_test.go and cloud_test.go. One world
// exists at a time; the suite runs one scenario after another.

type provWorld struct {
	t        *testing.T
	srv      *readyServer
	kind     string // ollama, lmstudio, local, hosted, anthropic, bedrock
	model    string
	api      *fakeAPI
	targets  map[string]Readier // "embedder", "summarizer"
	states   map[string]State
	answers  map[string]error
	driver   *fakeReadier
	noReady  bool
	gateErr  error
	prepared State
	prepErr  error
}

var pw *provWorld

func TestBehaviourScenarios(t *testing.T) {
	runner := bddtest.NewRunner()
	suite := godog.TestSuite{
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			runner.Install(sc)
			sc.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
				ResetPrepared()
				pw = &provWorld{t: t, targets: map[string]Readier{}, states: map[string]State{}, answers: map[string]error{}}
				return ctx, nil
			})
			sc.After(func(ctx context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
				ResetPrepared()
				pw = nil
				return ctx, nil
			})
			providerSteps(sc)
		},
		Options: &godog.Options{Format: "pretty", Paths: []string{"features_behaviour"}, TestingT: t, Strict: true},
	}
	if suite.Run() != 0 {
		t.Fatal("scenarios failed")
	}
	runner.Check(t, "features_behaviour")
}

const (
	lmListing = `{"models":[{"key":"qwen/q3","loaded_instances":%s}]}`
)

func providerSteps(sc *godog.ScenarioContext) {
	sc.Step(`^an Ollama server where the model "([^"]+)" is (loaded|installed but not loaded|loaded under another name|not installed|answering 500|not running|unable to say what is loaded)$`, func(model, cond string) error {
		tags := fmt.Sprintf(`{"models":[{"name":%q,"model":%q}]}`, model, model)
		ps := fmt.Sprintf(`{"models":[{"name":%q,"model":%q,"expires_at":"2030-01-01T00:00:00Z"}]}`, model, model)
		routes := map[string][2]string{"POST /api/chat": {"200", `{"done":true}`}, "POST /api/embed": {"200", `{}`}}
		switch cond {
		case "loaded":
			routes["GET /api/tags"], routes["GET /api/ps"] = [2]string{"200", tags}, [2]string{"200", ps}
		case "installed but not loaded":
			routes["GET /api/tags"], routes["GET /api/ps"] = [2]string{"200", tags}, [2]string{"200", `{"models":[]}`}
		case "loaded under another name":
			routes["GET /api/tags"], routes["GET /api/ps"] = [2]string{"200", tags}, [2]string{"200", `{"models":[{"name":"x:1","model":"x:1"}]}`}
		case "not installed":
			routes["GET /api/tags"] = [2]string{"200", `{"models":[]}`}
		case "answering 500":
			routes["GET /api/tags"] = [2]string{"500", ""}
		case "unable to say what is loaded":
			routes["GET /api/tags"], routes["GET /api/ps"] = [2]string{"200", tags}, [2]string{"500", ""}
		}
		pw.srv = newReadyServer(pw.t, routes)
		if cond == "not running" {
			pw.srv.Close()
		}
		pw.kind, pw.model = "ollama", model
		return nil
	})
	sc.Step(`^an Ollama server that lists "([^"]+)" with a remote host$`, func(model string) error {
		pw.srv = newReadyServer(pw.t, map[string][2]string{"GET /api/tags": {"200", fmt.Sprintf(`{"models":[{"name":%q,"model":%q,"remote_host":"https://ollama.com"}]}`, model, model)}})
		pw.kind, pw.model = "ollama", model
		return nil
	})
	sc.Step(`^an LM Studio server where the model "([^"]+)" is (loaded|not loaded|not installed)$`, func(model, cond string) error {
		listing := map[string]string{
			"loaded":        fmt.Sprintf(lmListing, `[{"id":"qwen/q3"}]`),
			"not loaded":    fmt.Sprintf(lmListing, `[]`),
			"not installed": `{"models":[{"key":"other","loaded_instances":[]}]}`,
		}[cond]
		pw.srv = newReadyServer(pw.t, lmRoutes(listing))
		pw.kind, pw.model = "lmstudio", model
		return nil
	})
	sc.Step(`^a local OpenAI-compatible server that (has no LM Studio model list|refuses the LM Studio model list|answers the LM Studio list with a page|is not running)$`, func(cond string) error {
		routes := map[string][2]string{"GET /v1/models": {"200", `{"data":[]}`}}
		switch cond {
		case "refuses the LM Studio model list":
			routes["GET /api/v1/models"] = [2]string{"405", ""}
		case "answers the LM Studio list with a page":
			routes["GET /api/v1/models"] = [2]string{"200", `<html>`}
		}
		pw.srv = newReadyServer(pw.t, routes)
		if cond == "is not running" {
			pw.srv.Close()
		}
		pw.kind, pw.model = "local", "m"
		return nil
	})
	sc.Step(`^hosted OpenAI whose model list answers 403 and whose chat and embedding endpoints would bill$`, func() error {
		pw.srv = newReadyServer(pw.t, map[string][2]string{"GET /v1/models": {"403", `{"error":"forbidden"}`}, "POST /v1/chat/completions": {"200", ""}, "POST /v1/embeddings": {"200", ""}})
		pw.kind, pw.model = "hosted", "gpt"
		return nil
	})
	sc.Step(`^an Anthropic server answering (\d+) to its model list$`, func(code int) error {
		pw.srv = newReadyServer(pw.t, map[string][2]string{"GET /v1/models": {fmt.Sprint(code), "{}"}})
		pw.kind, pw.model = "anthropic", "m"
		return nil
	})
	sc.Step(`^an Anthropic server that is not running$`, func() error {
		pw.srv = newReadyServer(pw.t, nil)
		pw.srv.Close()
		pw.kind, pw.model = "anthropic", "m"
		return nil
	})
	sc.Step(`^a Bedrock client that fails any call$`, func() error {
		pw.api = &fakeAPI{
			invoke: func(int, *bedrockruntime.InvokeModelInput) (*bedrockruntime.InvokeModelOutput, error) {
				return nil, errors.New("called")
			},
			converse: func(int, *bedrockruntime.ConverseInput) (*bedrockruntime.ConverseOutput, error) {
				return nil, errors.New("called")
			},
		}
		pw.kind, pw.model = "bedrock", "m"
		return nil
	})

	sc.Step(`^I ask the embedder and the summarizer of that model whether it is ready$`, func() error { return askReady("embedder", "summarizer") })
	sc.Step(`^I ask the summarizer of that model whether it is ready$`, func() error { return askReady("summarizer") })
	sc.Step(`^I ask the summarizer of "([^"]+)" whether it is ready$`, func(model string) error {
		pw.model = model
		return askReady("summarizer")
	})
	sc.Step(`^both say "([a-z]+)"$`, func(want string) error {
		for _, name := range []string{"embedder", "summarizer"} {
			if err := said(name, want); err != nil {
				return err
			}
		}
		return nil
	})
	sc.Step(`^it says "([a-z]+)"$`, func(want string) error { return said("summarizer", want) })
	sc.Step(`^the answer is a refusal of a hosted model$`, func() error {
		if err := pw.answers["summarizer"]; !errors.Is(err, ErrRemoteModel) {
			return fmt.Errorf("the answer is %v, want ErrRemoteModel", err)
		}
		return nil
	})
	sc.Step(`^no request with a body was sent$`, func() error {
		if n := pw.srv.count("POST"); n != 0 {
			return fmt.Errorf("%d POST requests: %s", n, pw.srv.paths())
		}
		return nil
	})
	sc.Step(`^only the LM Studio model list was read$`, func() error {
		if pw.srv.count("GET /v1/models") != 0 || pw.srv.count("POST") != 0 {
			return fmt.Errorf("went beyond the LM Studio list: %s", pw.srv.paths())
		}
		return nil
	})
	sc.Step(`^I ask (?:the )?(embedder and the summarizer|summarizer|embedder) of that model to load it$`, func(who string) error {
		return load(who)
	})
	sc.Step(`^I ask them to load the model$`, func() error { return load("embedder and the summarizer") })
	sc.Step(`^the server received one load request naming "([^"]+)"$`, func(model string) error {
		b := pw.srv.bodies["POST /api/v1/models/load"]
		if pw.srv.count("POST") != 1 || b["model"] != model {
			return fmt.Errorf("%s %+v", pw.srv.paths(), b)
		}
		return nil
	})
	sc.Step(`^the server received (\d+) load requests$`, func(n int) error {
		if got := pw.srv.count("POST /api/v1/models/load"); got != n {
			return fmt.Errorf("%d load requests, want %d (%s)", got, n, pw.srv.paths())
		}
		return nil
	})
	sc.Step(`^the server received (\d+) POST requests$`, func(n int) error {
		if got := pw.srv.count("POST"); got != n {
			return fmt.Errorf("%d POST requests, want %d (%s)", got, n, pw.srv.paths())
		}
		return nil
	})
	sc.Step(`^the server received only "([^"]+)" requests, (once|twice)$`, func(req, times string) error {
		want := strings.TrimSpace(strings.Repeat(req+" ", map[string]int{"once": 1, "twice": 2}[times]))
		if got := pw.srv.paths(); got != want {
			return fmt.Errorf("requests %q, want %q", got, want)
		}
		return nil
	})
	sc.Step(`^the server received one chat request without messages for "([^"]+)" that keeps the model loaded and sets no options$`, func(model string) error {
		b := pw.srv.bodies["POST /api/chat"]
		msgs, ok := b["messages"].([]any)
		if pw.srv.count("POST") != 1 || b["model"] != model || !ok || len(msgs) != 0 || b["keep_alive"] != "15m" || b["stream"] != false {
			return fmt.Errorf("%s %+v", pw.srv.paths(), b)
		}
		if _, has := b["options"]; has {
			return fmt.Errorf("the load sent options: %+v", b)
		}
		return nil
	})
	sc.Step(`^the Bedrock client was not called$`, func() error {
		if len(pw.api.invokes) != 0 || len(pw.api.converses) != 0 {
			return fmt.Errorf("%d invokes, %d converses", len(pw.api.invokes), len(pw.api.converses))
		}
		return nil
	})

	// --- Prepare and Gate ---
	sc.Step(`^a driver that is (ready|cold|missing|down)$`, func(state string) error {
		pw.driver = &fakeReadier{state: map[string]State{"ready": Ready, "cold": Cold, "missing": Missing, "down": Down}[state]}
		return nil
	})
	sc.Step(`^a driver that is cold and never finishes loading$`, func() error {
		pw.driver = &fakeReadier{state: Cold, warm: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}
		return nil
	})
	sc.Step(`^a driver that is cold and fails to load$`, func() error {
		pw.driver = &fakeReadier{state: Cold, warm: func(context.Context) error { return errors.New("boom") }}
		return nil
	})
	sc.Step(`^a driver without a readiness check$`, func() error { pw.noReady = true; return nil })
	sc.Step(`^the run prepares it with warm-up mode "([a-z]+)"$`, func(mode string) error {
		pw.prepared, pw.prepErr = Prepare(context.Background(), pw.driver, mode, time.Second)
		return nil
	})
	sc.Step(`^the run prepares it with warm-up mode "([a-z]+)" and a time limit of (\d+) ms$`, func(mode string, ms int) error {
		pw.prepared, pw.prepErr = Prepare(context.Background(), pw.driver, mode, time.Duration(ms)*time.Millisecond)
		return nil
	})
	sc.Step(`^the driver was asked to load (\d+) times?$`, func(n int) error {
		if pw.driver.warmings != n {
			return fmt.Errorf("the driver was asked to load %d times, want %d", pw.driver.warmings, n)
		}
		return nil
	})
	sc.Step(`^the driver was asked whether it is ready (\d+) times?$`, func(n int) error {
		if pw.driver.readies != n {
			return fmt.Errorf("the driver was asked %d times, want %d", pw.driver.readies, n)
		}
		return nil
	})
	sc.Step(`^the run goes on with "([a-z]+)"$`, func(want string) error {
		if pw.prepErr != nil || pw.prepared.String() != want {
			return fmt.Errorf("prepare returned %v, %v; want %s", pw.prepared, pw.prepErr, want)
		}
		return nil
	})
	sc.Step(`^the outcome is a load that did not finish$`, func() error {
		var we *WarmError
		if !errors.As(pw.prepErr, &we) || pw.prepared != Cold {
			return fmt.Errorf("prepare returned %v, %v; want a WarmError with the model still cold", pw.prepared, pw.prepErr)
		}
		return nil
	})
	sc.Step(`^it is not reported as an unreachable server$`, func() error {
		if errors.Is(pw.prepErr, ErrDown) {
			return fmt.Errorf("a load that did not finish was reported as ErrDown")
		}
		return nil
	})
	sc.Step(`^the run gates it for model "([^"]+)" at "([^"]+)"$`, func(model, where string) error {
		ResetPrepared()
		var x any = pw.driver
		if pw.noReady {
			x = struct{}{}
		}
		pw.gateErr = Gate(context.Background(), x, WarmupAuto, time.Second, model, where)
		return nil
	})
	sc.Step(`^the run gates it (\d+) times for model "([^"]+)" at "([^"]+)"$`, func(n int, model, where string) error {
		ResetPrepared()
		for i := 0; i < n; i++ {
			if err := Gate(context.Background(), pw.driver, WarmupAuto, time.Second, model, where); err != nil {
				return err
			}
		}
		return nil
	})
	sc.Step(`^the outcome names the missing model "([^"]+)" at "([^"]+)"$`, func(model, where string) error {
		var me *MissingError
		if !errors.As(pw.gateErr, &me) || me.Model != model || me.Where != where {
			return fmt.Errorf("gate returned %v", pw.gateErr)
		}
		return nil
	})
	sc.Step(`^the outcome is an unreachable server$`, func() error {
		if !errors.Is(pw.gateErr, ErrDown) {
			return fmt.Errorf("gate returned %v", pw.gateErr)
		}
		return nil
	})
	sc.Step(`^the outcome is that the run goes on$`, func() error { return pw.gateErr })
}

// askReady builds the named drivers for the model of the world and asks each.
func askReady(who ...string) error {
	for _, name := range who {
		r, err := driverFor(name)
		if err != nil {
			return err
		}
		pw.targets[name] = r
		st, aerr := r.Ready(context.Background())
		pw.states[name], pw.answers[name] = st, aerr
	}
	return nil
}

func said(name, want string) error {
	if pw.answers[name] != nil || pw.states[name].String() != want {
		return fmt.Errorf("the %s says %v (%v), want %s", name, pw.states[name], pw.answers[name], want)
	}
	return nil
}

func load(who string) error {
	var names []string
	if strings.Contains(who, "embedder") {
		names = append(names, "embedder")
	}
	if strings.Contains(who, "summarizer") {
		names = append(names, "summarizer")
	}
	for _, name := range names {
		r := pw.targets[name]
		if r == nil {
			var err error
			if r, err = driverFor(name); err != nil {
				return err
			}
			pw.targets[name] = r
			r.Ready(context.Background()) // a run asks before it loads
		}
		if err := r.Warm(context.Background()); err != nil {
			return fmt.Errorf("the %s could not load: %v", name, err)
		}
	}
	return nil
}

// driverFor builds the embedder or summarizer of the world's kind and model.
func driverFor(name string) (Readier, error) {
	t := pw.t
	emb := name == "embedder"
	switch pw.kind {
	case "ollama":
		if emb {
			return ollamaEmb(t, pw.srv.URL, pw.model).(Readier), nil
		}
		return ollamaSum(t, pw.srv.URL, pw.model), nil
	case "lmstudio", "local":
		if emb {
			return openaiEmb(t, pw.srv.URL+"/v1", EmbedConfig{Model: pw.model}).(Readier), nil
		}
		return openaiSum(t, pw.srv.URL, pw.model, ""), nil
	case "hosted":
		redirect := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			r2 := r.Clone(r.Context())
			r2.URL.Scheme, r2.URL.Host = "http", strings.TrimPrefix(pw.srv.URL, "http://")
			return http.DefaultTransport.RoundTrip(r2)
		})}
		if !Hosted(OpenAI, "https://api.example.com") {
			return nil, fmt.Errorf("the test address must count as hosted")
		}
		if emb {
			return &OpenAIEmbedder{BaseURL: "https://api.example.com", Model: "emb", HTTP: redirect}, nil
		}
		return &OpenAISummarizer{BaseURL: "https://api.example.com", Model: pw.model, HTTP: redirect}, nil
	case "anthropic":
		s, err := NewSummarizer(SummarizeConfig{Provider: Anthropic, BaseURL: pw.srv.URL, Model: pw.model})
		if err != nil {
			return nil, err
		}
		return s.(Readier), nil
	case "bedrock":
		if emb {
			return bedrockEmb(t, pw.api, EmbedConfig{Model: "amazon.titan-embed-text-v2:0"}), nil
		}
		return bedrockSum(t, pw.api, pw.model), nil
	}
	return nil, fmt.Errorf("unknown kind %q", pw.kind)
}
