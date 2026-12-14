package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// plainEmbedder is an embedder that knows no prefixes and returns out, err.
type plainEmbedder struct {
	out [][]float32
	err error
}

func (p plainEmbedder) Embed(context.Context, []string, string) ([][]float32, error) {
	return p.out, p.err
}
func (plainEmbedder) Dims() int                    { return 2 }
func (plainEmbedder) Fingerprint() string          { return "plain" }
func (plainEmbedder) Health(context.Context) error { return nil }

func TestErrorTexts(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
		is   error
	}{
		{&ItemError{"timeout"}, "item: timeout", ErrItem},
		{&AuthError{Code: 403}, "authentication failed (HTTP 403)", ErrAuth},
		{&AuthError{}, "authentication failed", ErrAuth},
		{ErrMalformed, "bad response", ErrBroken},
		{&timeoutError{}, "request timed out", ErrDown},
		{&RemoteModelError{Model: "big:cloud", Why: "its name selects an Ollama cloud model"},
			`model "big:cloud" refused: its name selects an Ollama cloud model, so the local server would forward the text off this machine; session-index has no opt-in for that, choose a model that runs locally`, ErrRemoteModel},
	} {
		if got := tc.err.Error(); got != tc.want {
			t.Errorf("%T: text %q, want %q", tc.err, got, tc.want)
		}
		if !errors.Is(tc.err, tc.is) {
			t.Errorf("%T must be %v", tc.err, tc.is)
		}
		for _, other := range []error{ErrItem, ErrAuth, ErrDown, ErrRemoteModel} {
			if other != tc.is && errors.Is(tc.err, other) {
				t.Errorf("%T must not be %v", tc.err, other)
			}
		}
	}
	if AuthCode(errors.New("x")) != 0 || AuthCode(fmt.Errorf("wrapped: %w", &AuthError{Code: 401})) != 401 {
		t.Error("AuthCode reads the status of a wrapped AuthError and is 0 for any other error")
	}
}

func TestKeyState(t *testing.T) {
	t.Setenv("STEP_KEY_SET", "secret-value")
	t.Setenv("STEP_KEY_EMPTY", "")
	for name, want := range map[string]string{
		"":               "(none configured)",
		"STEP_KEY_SET":   "STEP_KEY_SET: set",
		"STEP_KEY_EMPTY": "STEP_KEY_EMPTY: unset",
	} {
		if got := KeyState(name); got != want {
			t.Errorf("KeyState(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestPrefixesAndQueryOfAPlainEmbedder(t *testing.T) {
	e := plainEmbedder{out: [][]float32{{1, 2}}}
	if DocPrefixOf(e) != "" || QueryPrefixOf(e) != "" {
		t.Fatal("an embedder without prefixes has empty ones")
	}
	if v, err := Query(context.Background(), e, "q"); err != nil || len(v) != 2 || v[0] != 1 || v[1] != 2 {
		t.Fatalf("query: %v %v", v, err)
	}
	if _, err := Query(context.Background(), plainEmbedder{out: [][]float32{{1}, {2}}}, "q"); !errors.Is(err, ErrMalformed) {
		t.Fatalf("two vectors for one query: %v", err)
	}
	boom := errors.New("boom")
	if _, err := Query(context.Background(), plainEmbedder{err: boom}, "q"); err != boom {
		t.Fatalf("the embedder's error is returned as is: %v", err)
	}
	if err := Verify(context.Background(), e); err != nil {
		t.Fatalf("a driver that cannot verify passes: %v", err)
	}
}

func TestCapRunesCountsRunesNotBytes(t *testing.T) {
	for _, tc := range []struct {
		in   string
		n    int
		want string
	}{
		{"abc", 3, "abc"},
		{"abcd", 3, "abc"},
		{"ééé", 3, "ééé"}, // six bytes, three runes
		{"éééé", 3, "ééé"},
		{"", 0, ""},
	} {
		if got := CapRunes(tc.in, tc.n); got != tc.want {
			t.Errorf("CapRunes(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
		}
	}
}

func TestLocalHost(t *testing.T) {
	for base, want := range map[string]bool{
		"http://localhost:11434":   true,
		"localhost:1234":           true, // no scheme
		"http://mac.local":         true,
		"http://dev.localhost":     true,
		"http://127.0.0.1:8080":    true,
		"http://10.1.2.3":          true,
		"http://192.168.1.20:1234": true,
		"http://[::1]:1234":        true,
		"http://169.254.10.10":     true,
		"http://studio:1234":       true, // dotless name: a LAN or container name
		"https://api.openai.com":   false,
		"http://8.8.8.8":           false,
		"http://[::1":              false, // not a URL
		"http://":                  false,
	} {
		if got := localHost(base); got != want {
			t.Errorf("localHost(%q) = %v, want %v", base, got, want)
		}
	}
	if Hosted(OpenAI, "http://localhost:1234") || !Hosted(OpenAI, "https://api.openai.com") || !Hosted(Anthropic, "") || !Hosted(Bedrock, "") || Hosted(Ollama, "https://example.com") {
		t.Error("hosted: anthropic and bedrock always, openai off this network, ollama never")
	}
}

func TestConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"unknown embed provider", EmbedConfig{Provider: "cohere", Model: "m"}.Resolved().Validate(), `embed.provider "cohere"`},
		{"anthropic cannot embed", EmbedConfig{Provider: Anthropic, Model: "m"}.Resolved().Validate(), "Anthropic has no embeddings endpoint"},
		{"embed model required", EmbedConfig{Provider: OpenAI}.Resolved().Validate(), `embed.model is required for provider "openai"`},
		{"negative dims", EmbedConfig{Dims: -1}.Resolved().Validate(), "embed.dims -1"},
		{"unknown summarize provider", SummarizeConfig{Provider: "cohere", Model: "m"}.Resolved().Validate(), `summarize.provider "cohere"`},
		{"summarize model required", SummarizeConfig{Provider: Bedrock}.Resolved().Validate(), `summarize.model is required for provider "bedrock"`},
		{"negative input clip", SummarizeConfig{MaxInputChars: -5}.Resolved().Validate(), "summarize.max_input_chars -5"},
		{"unknown kind", SummarizeConfig{Kinds: []string{"asset", "diff"}}.Resolved().Validate(), `unknown kind "diff"`},
	} {
		if tc.err == nil || !strings.Contains(tc.err.Error(), tc.want) {
			t.Errorf("%s: error %v, want one holding %q", tc.name, tc.err, tc.want)
		}
	}
	if _, err := NewSummarizer(SummarizeConfig{Provider: "cohere", Model: "m"}); err == nil {
		t.Error("NewSummarizer must refuse an invalid config")
	}
	if _, err := NewEmbedder(EmbedConfig{Provider: Anthropic, Model: "m"}); err == nil {
		t.Error("NewEmbedder must refuse an invalid config")
	}
	if err := (SummarizeConfig{Kinds: SummaryKindNames}).Resolved().Validate(); err != nil {
		t.Errorf("every documented kind is valid: %v", err)
	}
}

// responseErr is the AWS SDK's error for an HTTP status without an error code.
func responseErr(status int) error {
	return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}}, Err: errors.New("http failure"),
	}}
}

func TestClassifyBedrock(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		throttled bool
		is        error
		notIs     error
		reason    string // ItemError reason
		authCode  int
	}{
		{name: "access denied", err: &apiErr{"AccessDeniedException", ""}, is: ErrAuth},
		{name: "expired token", err: &apiErr{"ExpiredTokenException", ""}, is: ErrAuth},
		{name: "unrecognized client", err: &apiErr{"UnrecognizedClientException", ""}, is: ErrAuth},
		{name: "throttling", err: &apiErr{"ThrottlingException", ""}, throttled: true, is: ErrDown},
		{name: "quota", err: &apiErr{"ServiceQuotaExceededException", ""}, throttled: true, is: ErrDown},
		{name: "model not ready", err: &apiErr{"ModelNotReadyException", ""}, is: ErrDown},
		{name: "service unavailable", err: &apiErr{"ServiceUnavailableException", ""}, is: ErrDown},
		{name: "model timeout", err: &apiErr{"ModelTimeoutException", ""}, is: ErrDown},
		{name: "validation, input size", err: &apiErr{"ValidationException", "Too many input tokens"}, is: ErrItem, reason: "input too large"},
		{name: "validation, too long", err: &apiErr{"ValidationException", "the prompt is too long"}, is: ErrItem, reason: "input too large"},
		{name: "validation, other", err: &apiErr{"ValidationException", "unknown field foo"}, is: ErrBroken, notIs: ErrMalformed},
		{name: "model missing", err: &apiErr{"ResourceNotFoundException", "no such model"}, is: ErrBroken, notIs: ErrMalformed},
		{name: "model error", err: &apiErr{"ModelErrorException", ""}, is: ErrItem, reason: "model error"},
		{name: "http 401", err: responseErr(401), is: ErrAuth, authCode: 401},
		{name: "http 403", err: responseErr(403), is: ErrAuth, authCode: 403},
		{name: "http 429", err: responseErr(429), throttled: true, is: ErrDown},
		{name: "http 503", err: responseErr(503), is: ErrDown},
		{name: "http 404", err: responseErr(404), is: ErrDown},
		{name: "http 408", err: responseErr(408), is: ErrDown},
		{name: "http 400", err: responseErr(400), is: ErrItem, reason: "http 400"},
		{name: "http 413", err: responseErr(413), is: ErrItem, reason: "http 413"},
		{name: "no credentials", err: errors.New("failed to retrieve credentials: no profile"), is: ErrAuth},
		{name: "sso session expired", err: errors.New("the SSO session has expired"), is: ErrAuth},
		{name: "no instance role", err: errors.New("no EC2 IMDS role found"), is: ErrAuth},
		{name: "refresh failed", err: errors.New("failed to refresh cached credentials"), is: ErrAuth},
		{name: "anything else", err: errors.New("connection reset by peer"), is: ErrDown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			throttled, err := classifyBedrock(context.Background(), tc.err)
			if throttled != tc.throttled {
				t.Errorf("throttled = %v, want %v", throttled, tc.throttled)
			}
			if !errors.Is(err, tc.is) {
				t.Fatalf("error %v, want one that is %v", err, tc.is)
			}
			if tc.notIs != nil && errors.Is(err, tc.notIs) {
				t.Errorf("error %v must not be %v", err, tc.notIs)
			}
			if got := AuthCode(err); got != tc.authCode {
				t.Errorf("auth code %d, want %d", got, tc.authCode)
			}
			var ie *ItemError
			if tc.reason != "" && (!errors.As(err, &ie) || ie.Reason != tc.reason) {
				t.Errorf("error %v, want the item error %q", err, tc.reason)
			}
		})
	}
	if throttled, err := classifyBedrock(context.Background(), nil); throttled || err != nil {
		t.Errorf("no error stays no error: %v %v", throttled, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if throttled, err := classifyBedrock(ctx, &apiErr{"ThrottlingException", ""}); throttled || err != context.Canceled {
		t.Errorf("a cancelled request reports the cancellation: %v %v", throttled, err)
	}
}

// isolateAWS points every source the AWS SDK reads its settings from at
// files that do not exist, so no real profile or credential is read.
func isolateAWS(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_DEFAULT_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
}

// The AWS client is built once, on first use: a profile that does not exist
// is a credentials problem for every later call, and a region alone is
// enough to build a client (no request is made).
func TestBedrockClientIsBuiltOnFirstUse(t *testing.T) {
	isolateAWS(t)
	bad := &bedrockConn{region: "us-east-1", profile: "no-such-profile"}
	_, err := bad.client(context.Background())
	if !errors.Is(err, ErrAuth) || !strings.Contains(err.Error(), "no-such-profile") {
		t.Fatalf("missing profile: %v", err)
	}
	if _, again := bad.client(context.Background()); again != err {
		t.Fatalf("the first result is kept: %v", again)
	}
	e := &BedrockEmbedder{Model: stepTitanModel, family: familyTitan, conn: bedrockConn{region: "us-east-1", profile: "no-such-profile"}}
	if _, err := e.Embed(context.Background(), []string{"x"}, ""); !errors.Is(err, ErrAuth) {
		t.Fatalf("embed with a missing profile: %v", err)
	}
	s := &BedrockSummarizer{Model: "m", conn: bedrockConn{region: "us-east-1", profile: "no-such-profile"}}
	if _, err := s.Summarize(context.Background(), "s", "u", 0); !errors.Is(err, ErrAuth) {
		t.Fatalf("summarize with a missing profile: %v", err)
	}

	good := &bedrockConn{region: "eu-west-1"}
	api, err := good.client(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	c, ok := api.(*bedrockruntime.Client)
	if !ok || c.Options().Region != "eu-west-1" {
		t.Fatalf("client %T, want a Bedrock client for eu-west-1", api)
	}
}

func TestBedrockEmbedAnswerShapes(t *testing.T) {
	answer := func(body string) *fakeAPI {
		return &fakeAPI{invoke: func(int, *bedrockruntime.InvokeModelInput) (*bedrockruntime.InvokeModelOutput, error) {
			return &bedrockruntime.InvokeModelOutput{Body: []byte(body)}, nil
		}}
	}
	cohere := EmbedConfig{Model: "cohere.embed-english-v3", Dims: 1024}
	for _, tc := range []struct {
		name, body string
		cfg        EmbedConfig
		is, notIs  error
		mention    string
	}{
		{name: "cohere, not JSON", body: `{oops`, cfg: cohere, is: ErrMalformed, mention: "decode"},
		{name: "cohere, embeddings of another type", body: `{"embeddings":"none"}`, cfg: cohere, is: ErrMalformed, mention: "decode"},
		{name: "cohere, fewer vectors than texts", body: `{"embeddings":[]}`, cfg: cohere, is: ErrMalformed, mention: "got 0 embeddings for 1 inputs"},
		{name: "cohere, typed answer without floats", body: `{"embeddings":{"int8":[[1]]}}`, cfg: cohere, is: ErrMalformed, mention: "got 0 embeddings for 1 inputs"},
		{name: "titan, no embedding in the answer", body: `{}`, cfg: EmbedConfig{Model: stepTitanModel, Dims: 256}, is: ErrMalformed, mention: "empty embedding"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := bedrockEmb(t, answer(tc.body), tc.cfg)
			_, err := e.Embed(context.Background(), []string{"x"}, "")
			if !errors.Is(err, tc.is) {
				t.Fatalf("error %v, want one that is %v", err, tc.is)
			}
			thenErrorMentions(t, err, tc.mention)
		})
	}
	// A model without a request format is refused before any request.
	api := answer(`{}`)
	e := &BedrockEmbedder{Model: "amazon.nova-embed", conn: bedrockConn{api: api}}
	_, err := e.Embed(context.Background(), []string{"x"}, "")
	if !errors.Is(err, ErrBroken) || errors.Is(err, ErrMalformed) || len(api.invokes) != 0 {
		t.Fatalf("unsupported model: %v after %d requests", err, len(api.invokes))
	}
	thenErrorMentions(t, err, `unsupported bedrock embedding model "amazon.nova-embed"`)
}

// stalledServer answers the request for path with the start of a body and
// then holds the connection; started is closed when that start was sent.
func stalledServer(t *testing.T, path, start string) (srv *httptest.Server, started chan struct{}) {
	t.Helper()
	started = make(chan struct{})
	release := make(chan struct{})
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r) // the model-list check: not an Ollama server
			return
		}
		io.Copy(io.Discard, r.Body)
		fmt.Fprint(w, start)
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs before Close, which waits for the handler
	return srv, started
}

// A request cancelled while its answer is being read reports the
// cancellation, not a malformed answer.
func TestCancelWhileReadingTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, kind, path, start string
		embed                   bool
	}{
		{"ollama embed", Ollama, "/api/embed", `{"embeddings":[[`, true},
		{"ollama summarize", Ollama, "/api/chat", `{"message":{"content":"par`, false},
		{"openai embed", OpenAI, "/v1/embeddings", `{"data":[{"index":0,"embedding":[`, true},
		{"openai summarize", OpenAI, "/v1/chat/completions", `{"choices":[{"message":{"content":"par`, false},
		{"anthropic summarize", Anthropic, "/v1/messages", `{"content":[{"type":"text","text":"par`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, started := stalledServer(t, tc.path, tc.start)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				<-started
				cancel()
			}()
			var err error
			if tc.embed {
				var e Embedder
				if e, err = NewEmbedder(EmbedConfig{Provider: tc.kind, BaseURL: srv.URL, Model: stepModel}); err != nil {
					t.Fatal(err)
				}
				if oe, ok := e.(*OllamaEmbedder); ok {
					oe.guard.passed.Store(true) // this server has no model list
				}
				_, err = e.Embed(ctx, []string{"x"}, "")
			} else {
				var s Summarizer
				if s, err = NewSummarizer(SummarizeConfig{Provider: tc.kind, BaseURL: srv.URL, Model: stepModel}); err != nil {
					t.Fatal(err)
				}
				if os, ok := s.(*OllamaSummarizer); ok {
					os.guard.passed.Store(true)
				}
				_, err = s.Summarize(ctx, "s", "u", 0)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("error %v, want the cancellation", err)
			}
		})
	}
}

// A summary request that runs into the client's own timeout fails for that
// item alone (the ItemError "timeout"), so the run goes on with the next one.
func TestSummarizeRequestTimeoutIsAnItemError(t *testing.T) {
	for _, tc := range []struct{ kind, path string }{
		{Ollama, "/api/chat"}, {OpenAI, "/v1/chat/completions"}, {Anthropic, "/v1/messages"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path {
					http.NotFound(w, r)
					return
				}
				io.Copy(io.Discard, r.Body)
				select { // never answers
				case <-r.Context().Done():
				case <-release:
				}
			}))
			t.Cleanup(srv.Close)
			t.Cleanup(func() { close(release) }) // runs before Close, which waits for the handler
			s, err := NewSummarizer(SummarizeConfig{Provider: tc.kind, BaseURL: srv.URL, Model: stepModel})
			if err != nil {
				t.Fatal(err)
			}
			quick := &http.Client{Timeout: 50 * time.Millisecond}
			switch d := s.(type) {
			case *OllamaSummarizer:
				d.HTTP = quick
			case *OpenAISummarizer:
				d.HTTP = quick
			case *AnthropicSummarizer:
				d.HTTP = quick
			}
			_, err = s.Summarize(context.Background(), "s", "u", 0)
			var ie *ItemError
			if !errors.As(err, &ie) || ie.Reason != "timeout" {
				t.Fatalf("error %v, want the item error \"timeout\"", err)
			}
		})
	}
}

// droppingServer closes the connection of every request for path without
// answering it.
func droppingServer(t *testing.T, path string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A connection that drops after the model-list check passed is the provider
// being down: nothing is marked as failed.
func TestDroppedConnectionIsDown(t *testing.T) {
	for _, tc := range []struct {
		name, kind, path string
		embed            bool
	}{
		{"ollama embed", Ollama, "/api/embed", true},
		{"ollama summarize", Ollama, "/api/chat", false},
		{"openai embed", OpenAI, "/v1/embeddings", true},
		{"openai summarize", OpenAI, "/v1/chat/completions", false},
		{"anthropic summarize", Anthropic, "/v1/messages", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := droppingServer(t, tc.path)
			var err error
			if tc.embed {
				var e Embedder
				if e, err = NewEmbedder(EmbedConfig{Provider: tc.kind, BaseURL: srv.URL, Model: stepModel}); err != nil {
					t.Fatal(err)
				}
				_, err = e.Embed(context.Background(), []string{"x"}, "")
			} else {
				var s Summarizer
				if s, err = NewSummarizer(SummarizeConfig{Provider: tc.kind, BaseURL: srv.URL, Model: stepModel}); err != nil {
					t.Fatal(err)
				}
				_, err = s.Summarize(context.Background(), "s", "u", 0)
			}
			if !errors.Is(err, ErrDown) || errors.Is(err, ErrItem) {
				t.Fatalf("error %v, want ErrDown and not an item error", err)
			}
		})
	}
}

func TestRequestWith(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	ctx := context.Background()

	// No client given: the default one is used; a body sets the content type.
	resp, err := requestWith(ctx, nil, http.MethodPost, srv.URL, http.Header{"X-Extra": {"1"}}, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || got.Get("Content-Type") != "application/json" || got.Get("X-Extra") != "1" {
		t.Fatalf("status %d headers %v", resp.StatusCode, got)
	}
	resp, err = request(ctx, nil, http.MethodGet, srv.URL, "k1", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got.Get("Authorization") != "Bearer k1" || got.Get("Content-Type") != "" {
		t.Fatalf("headers %v", got)
	}

	if _, err := requestWith(ctx, nil, http.MethodGet, "http://bad host/", nil, nil); err == nil || errors.Is(err, ErrDown) {
		t.Fatalf("an address that is not a URL is not the provider being down: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := requestWith(cancelled, nil, http.MethodGet, srv.URL, nil, nil); err != context.Canceled {
		t.Fatalf("cancelled: %v", err)
	}
	if _, err := requestRetry(cancelled, nil, http.MethodGet, srv.URL, nil, nil); err != context.Canceled {
		t.Fatalf("cancelled, with retry: %v", err)
	}
	if _, err := requestRetry(ctx, nil, http.MethodGet, "http://bad host/", nil, nil); err == nil || errors.Is(err, ErrDown) {
		t.Fatalf("with retry, an address that is not a URL: %v", err)
	}
}

// The check that a model is local, made before any text is sent.
func TestRemoteGuardEdges(t *testing.T) {
	ctx := context.Background()
	t.Run("a hosted openai address is not asked for a model list", func(t *testing.T) {
		var g remoteGuard
		// The address does not resolve: any request would fail.
		if err := g.check(ctx, nil, OpenAI, "https://api.invalid", "", "m"); err != nil {
			t.Fatal(err)
		}
		if g.passed.Load() {
			t.Fatal("nothing was checked, so nothing is remembered")
		}
	})
	t.Run("a cloud model name is refused without a request", func(t *testing.T) {
		e, err := NewEmbedder(EmbedConfig{Provider: Ollama, BaseURL: "http://127.0.0.1:1", Model: "big:cloud"})
		if err != nil {
			t.Fatal(err)
		}
		if err := Verify(ctx, e); !errors.Is(err, ErrRemoteModel) {
			t.Fatalf("verify: %v", err)
		}
		s, err := NewSummarizer(SummarizeConfig{Provider: OpenAI, BaseURL: "http://127.0.0.1:1", Model: "big:cloud"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Health(ctx); !errors.Is(err, ErrRemoteModel) {
			t.Fatalf("health of a summarizer with a cloud model: %v", err)
		}
		oe, err := NewEmbedder(EmbedConfig{Provider: OpenAI, BaseURL: "http://127.0.0.1:1", Model: "big:cloud"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := oe.Embed(ctx, []string{"x"}, ""); !errors.Is(err, ErrRemoteModel) {
			t.Fatalf("embed with a cloud model: %v", err)
		}
	})
	t.Run("a model list cut short blocks", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1000")
			fmt.Fprint(w, `{"models":[`)
		}))
		t.Cleanup(srv.Close)
		var g remoteGuard
		err := g.check(ctx, nil, Ollama, srv.URL, "", "m")
		if !errors.Is(err, ErrDown) || errors.Is(err, context.DeadlineExceeded) || g.passed.Load() {
			t.Fatalf("error %v, want ErrDown", err)
		}
		thenErrorMentions(t, err, "cannot check that model m is local")
	})
	t.Run("a cancelled check reports the cancellation", func(t *testing.T) {
		srv, started := stalledServer(t, "/api/tags", `{"models":[`)
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			<-started
			cancel()
		}()
		var g remoteGuard
		if err := g.check(cctx, nil, Ollama, srv.URL, "", "m"); err != context.Canceled {
			t.Fatalf("error %v", err)
		}
		done, stop := context.WithCancel(ctx)
		stop()
		if err := g.check(done, nil, Ollama, srv.URL, "", "m"); err != context.Canceled {
			t.Fatalf("already cancelled: %v", err)
		}
	})
}

// A key that may not list models (403) is healthy when a one-item request works.
func TestOpenAISummarizerHealthProbesWhenListingIsForbidden(t *testing.T) {
	for _, tc := range []struct {
		name       string
		chatStatus int
		is         error
	}{
		{"the probe works", 200, nil},
		{"the probe is refused too", 401, ErrAuth},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var chats int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/models":
					w.WriteHeader(http.StatusForbidden)
				case "/v1/chat/completions":
					chats++
					w.WriteHeader(tc.chatStatus)
					fmt.Fprint(w, `{"choices":[{"message":{"content":"pong"}}]}`)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			s, err := NewSummarizer(SummarizeConfig{Provider: OpenAI, BaseURL: srv.URL + "/v1/", Model: stepModel})
			if err != nil {
				t.Fatal(err)
			}
			err = s.Health(context.Background())
			if chats != 1 {
				t.Fatalf("%d probe requests, want 1", chats)
			}
			if tc.is == nil && err != nil || tc.is != nil && !errors.Is(err, tc.is) {
				t.Fatalf("health: %v, want %v", err, tc.is)
			}
		})
	}
	// A model the server does not list is unhealthy.
	srv := server(t, 200, `{"data":[{"id":"other"}]}`, nil)
	s, err := NewSummarizer(SummarizeConfig{Provider: OpenAI, BaseURL: srv.URL, Model: stepModel})
	if err != nil {
		t.Fatal(err)
	}
	thenErrorMentions(t, s.Health(context.Background()), "model m1 not listed at "+srv.URL)
}

// Answers a summarizer cannot use are the item error "bad response".
func TestSummarizerUnusableAnswers(t *testing.T) {
	for _, tc := range []struct{ name, kind, body string }{
		{"openai, no choices", OpenAI, `{"choices":[]}`},
		{"anthropic, no text block", Anthropic, `{"content":[{"type":"tool_use"}]}`},
		{"anthropic, no content", Anthropic, `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/tags" {
					http.NotFound(w, r)
					return
				}
				fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			s, err := NewSummarizer(SummarizeConfig{Provider: tc.kind, BaseURL: srv.URL, Model: stepModel})
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Summarize(context.Background(), "s", "u", 5)
			var ie *ItemError
			if !errors.As(err, &ie) || ie.Reason != "bad response" {
				t.Fatalf("error %v, want the item error \"bad response\"", err)
			}
		})
	}
}
