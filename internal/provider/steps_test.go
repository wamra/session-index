package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

// Reusable steps for driver tests: given a provider whose server answers the
// operation in a known way, when the operation runs, then the result, the
// error class and the number of times the server was asked.

// Server replies of givenProvider.
const (
	replyOK            = "ok"
	replyUnauthorized  = "unauthorized"     // HTTP 401, or Bedrock AccessDeniedException
	replyThrottledOnce = "throttled once"   // HTTP 429 (Bedrock ThrottlingException) for the first request, then ok
	replyThrottled     = "throttled"        // HTTP 429 (Bedrock ThrottlingException) for every request
	replyServerError   = "server error"     // HTTP 500, or Bedrock InternalServerException
	replyMalformed     = "malformed"        // a 200 whose body is not the expected document
	replyWrongDims     = "wrong dimensions" // a 200 with vectors of another size than configured
	replyServerDown    = "server down"      // nothing listens at the address; for Bedrock, the request cannot be sent
)

// Operations of whenOperation.
const (
	opEmbedDocs        = "embed documents"
	opEmbedQuery       = "embed query"
	opSummarize        = "summarize"
	opEmbedderHealth   = "embedder health"
	opSummarizerHealth = "summarizer health"
)

const (
	stepModel       = "m1"
	stepTitanModel  = "amazon.titan-embed-text-v2:0"
	stepDocPrefix   = "doc: "
	stepQueryPrefix = "query: "
	stepSummary     = "a summary"
	stepHTTPDims    = 4
	stepTitanDims   = 256
)

// stepVector is the vector the fake servers return: n times 0.25.
func stepVector(n int) []float32 {
	v := make([]float32, n)
	for i := range v {
		v[i] = 0.25
	}
	return v
}

// providerUnderTest is the pair of drivers of one provider, wired to a fake.
type providerUnderTest struct {
	embedder   Embedder // nil for a provider without embeddings
	summarizer Summarizer
	// attempts is how many times the fake was asked for the operation itself
	// (the model-list request that precedes a local server's operation is not counted).
	attempts func() int
	// input is the first text of the last embedding request.
	input func() string
	// asked is the method and path of the last request for the operation
	// ("" for Bedrock, whose fake is an API and not a server).
	asked func() string
	// maxTokens is the answer length the last summary request allowed, as the
	// driver's wire format names it (0: none was sent).
	maxTokens func() int
}

// givenProvider builds the drivers of kind against a fake that gives reply
// to the requests of operation op.
func givenProvider(t *testing.T, kind, op, reply string) providerUnderTest {
	t.Helper()
	if kind == Bedrock {
		return givenBedrock(t, reply)
	}
	var calls atomic.Int32
	var input atomic.Value
	input.Store("")
	var asked atomic.Value
	asked.Store("")
	var maxTokens atomic.Int64
	health := op == opEmbedderHealth || op == opSummarizerHealth
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" && !(kind == Ollama && health) {
			// The check that the model is local, made before text is sent.
			if kind != Ollama {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"models":[{"name":"%s:latest","model":"%s:latest"}]}`, stepModel, stepModel)
			return
		}
		n := calls.Add(1)
		asked.Store(r.Method + " " + r.URL.RequestURI())
		switch {
		case reply == replyThrottled:
			w.WriteHeader(http.StatusTooManyRequests)
			return
		case reply == replyUnauthorized:
			w.WriteHeader(http.StatusUnauthorized)
			return
		case reply == replyThrottledOnce && n == 1:
			w.WriteHeader(http.StatusTooManyRequests)
			return
		case reply == replyServerError:
			w.WriteHeader(http.StatusInternalServerError)
			return
		case reply == replyMalformed:
			fmt.Fprint(w, `{not json`)
			return
		}
		dims := stepHTTPDims
		if reply == replyWrongDims {
			dims = stepHTTPDims - 1
		}
		vec, _ := json.Marshal(stepVector(dims))
		var body struct {
			Input     []string `json:"input"`
			MaxTokens int64    `json:"max_tokens"`
			Options   struct {
				NumPredict int64 `json:"num_predict"`
			} `json:"options"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if len(body.Input) > 0 {
			input.Store(body.Input[0])
		}
		maxTokens.Store(body.MaxTokens + body.Options.NumPredict)
		switch r.URL.Path {
		case "/api/embed":
			fmt.Fprintf(w, `{"embeddings":[%s]}`, vec)
		case "/v1/embeddings":
			fmt.Fprintf(w, `{"data":[{"index":0,"embedding":%s}]}`, vec)
		case "/api/chat":
			fmt.Fprintf(w, `{"message":{"content":"  %s \n"}}`, stepSummary)
		case "/v1/chat/completions":
			fmt.Fprintf(w, `{"choices":[{"message":{"content":"  %s \n"}}]}`, stepSummary)
		case "/v1/messages":
			fmt.Fprintf(w, `{"content":[{"type":"text","text":"  %s \n"}]}`, stepSummary)
		case "/api/tags":
			fmt.Fprintf(w, `{"models":[{"name":"%s:latest","model":"%s:latest"}]}`, stepModel, stepModel)
		case "/v1/models":
			fmt.Fprintf(w, `{"data":[{"id":"%s"}]}`, stepModel)
		default:
			t.Errorf("the fake %s server got an unexpected request for %s", kind, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	if reply == replyServerDown {
		srv.Close()
	}
	p := providerUnderTest{
		attempts:  func() int { return int(calls.Load()) },
		input:     func() string { return input.Load().(string) },
		asked:     func() string { return asked.Load().(string) },
		maxTokens: func() int { return int(maxTokens.Load()) },
	}
	var err error
	if kind != Anthropic {
		p.embedder, err = NewEmbedder(EmbedConfig{Provider: kind, BaseURL: srv.URL, Model: stepModel, Dims: stepHTTPDims,
			DocPrefix: Str(stepDocPrefix), QueryPrefix: Str(stepQueryPrefix)})
		if err != nil {
			t.Fatal(err)
		}
	}
	p.summarizer, err = NewSummarizer(SummarizeConfig{Provider: kind, BaseURL: srv.URL, Model: stepModel})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// givenBedrock is givenProvider for Bedrock, whose client is a fake API.
func givenBedrock(t *testing.T, reply string) providerUnderTest {
	t.Helper()
	var calls atomic.Int32
	var input atomic.Value
	input.Store("")
	var maxTokens atomic.Int64
	// fail is the error the reply stands for on request n (nil: answer).
	fail := func(n int) error {
		switch {
		case reply == replyThrottled:
			return &apiErr{"ThrottlingException", "slow down"}
		case reply == replyUnauthorized:
			return &apiErr{"AccessDeniedException", "no access"}
		case reply == replyThrottledOnce && n == 1:
			return &apiErr{"ThrottlingException", "slow down"}
		case reply == replyServerError:
			return &apiErr{"InternalServerException", "oops"}
		case reply == replyServerDown:
			return errors.New("dial tcp 203.0.113.1:443: connect: connection refused")
		}
		return nil
	}
	api := &fakeAPI{
		invoke: func(_ int, in *bedrockruntime.InvokeModelInput) (*bedrockruntime.InvokeModelOutput, error) {
			if err := fail(int(calls.Add(1))); err != nil {
				return nil, err
			}
			if reply == replyMalformed {
				return &bedrockruntime.InvokeModelOutput{Body: []byte(`{not json`)}, nil
			}
			var body struct {
				InputText string `json:"inputText"`
			}
			json.Unmarshal(in.Body, &body)
			input.Store(body.InputText)
			dims := stepTitanDims
			if reply == replyWrongDims {
				dims--
			}
			vec, _ := json.Marshal(stepVector(dims))
			return &bedrockruntime.InvokeModelOutput{Body: []byte(`{"embedding":` + string(vec) + `}`)}, nil
		},
		converse: func(_ int, in *bedrockruntime.ConverseInput) (*bedrockruntime.ConverseOutput, error) {
			if err := fail(int(calls.Add(1))); err != nil {
				return nil, err
			}
			if in.InferenceConfig != nil && in.InferenceConfig.MaxTokens != nil {
				maxTokens.Store(int64(*in.InferenceConfig.MaxTokens))
			}
			if reply == replyMalformed {
				return &bedrockruntime.ConverseOutput{}, nil // no message in the answer
			}
			return &bedrockruntime.ConverseOutput{Output: &types.ConverseOutputMemberMessage{Value: types.Message{
				Content: []types.ContentBlock{&types.ContentBlockMemberText{Value: "  " + stepSummary + " \n"}},
			}}}, nil
		},
	}
	return providerUnderTest{
		embedder: bedrockEmb(t, api, EmbedConfig{Model: stepTitanModel, Dims: stepTitanDims,
			DocPrefix: Str(stepDocPrefix), QueryPrefix: Str(stepQueryPrefix)}),
		summarizer: bedrockSum(t, api, "anthropic.claude-haiku"),
		attempts:   func() int { return int(calls.Load()) },
		input:      func() string { return input.Load().(string) },
		asked:      func() string { return "" },
		maxTokens:  func() int { return int(maxTokens.Load()) },
	}
}

// opResult is what one operation returned.
type opResult struct {
	vecs [][]float32
	text string
	err  error
}

// whenOperation runs op on p.
func whenOperation(t *testing.T, p providerUnderTest, op string) opResult {
	t.Helper()
	ctx := context.Background()
	var r opResult
	switch op {
	case opEmbedDocs:
		r.vecs, r.err = p.embedder.Embed(ctx, []string{"some text"}, DocPrefixOf(p.embedder))
	case opEmbedQuery:
		var v []float32
		if q, ok := p.embedder.(interface {
			Query(context.Context, string) ([]float32, error)
		}); ok {
			v, r.err = q.Query(ctx, "some text")
		} else {
			v, r.err = Query(ctx, p.embedder, "some text")
		}
		if r.err == nil {
			r.vecs = [][]float32{v}
		}
	case opSummarize:
		r.text, r.err = p.summarizer.Summarize(ctx, "be brief", "some text", 0)
	case opEmbedderHealth:
		r.err = p.embedder.Health(ctx)
	case opSummarizerHealth:
		r.err = p.summarizer.Health(ctx)
	default:
		t.Fatalf("whenOperation: unknown operation %q", op)
	}
	return r
}

// thenAttempts fails unless the fake was asked for the operation want times.
func thenAttempts(t *testing.T, p providerUnderTest, want int) {
	t.Helper()
	if got := p.attempts(); got != want {
		t.Fatalf("the server was asked %d times, want %d", got, want)
	}
}

// thenOneVector fails unless r holds exactly one vector of dims times 0.25.
func thenOneVector(t *testing.T, r opResult, dims int) {
	t.Helper()
	if r.err != nil {
		t.Fatalf("embedding failed: %v", r.err)
	}
	if len(r.vecs) != 1 || len(r.vecs[0]) != dims {
		t.Fatalf("got %d vectors (first of size %d), want one of size %d", len(r.vecs), len(firstOf(r.vecs)), dims)
	}
	for i, x := range r.vecs[0] {
		if x != 0.25 {
			t.Fatalf("vector[%d] = %v, want 0.25", i, x)
		}
	}
}

func firstOf(v [][]float32) []float32 {
	if len(v) == 0 {
		return nil
	}
	return v[0]
}

// thenSentWithPrefix fails unless the last embedded text was prefix + "some text".
func thenSentWithPrefix(t *testing.T, p providerUnderTest, prefix string) {
	t.Helper()
	if got, want := p.input(), prefix+"some text"; got != want {
		t.Fatalf("the server was sent %q, want %q", got, want)
	}
}

// thenErrorMentions fails unless err is set and its text holds every part.
func thenErrorMentions(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want one mentioning %q", parts)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Fatalf("error %q does not mention %q", err, p)
		}
	}
}
