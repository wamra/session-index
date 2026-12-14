package provider

import (
	"errors"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
)

// replyExpect is what an operation must return for a server reply.
type replyExpect struct {
	is         error  // nil: the operation succeeds
	notIs      error  // a class the error must not have
	itemReason string // the Reason of the *ItemError, when is == ErrItem
	authCode   int    // the HTTP status carried by an ErrAuth error
	attempts   int    // requests the server must have seen
}

// expectReply is the oracle of the reply matrix, written from the error
// classes documented in provider.go (ErrDown: unreachable, 5xx and 429; ErrAuth: 401;
// ErrMalformed: a malformed embedding answer; ErrBroken: wrong dimensions) and
// from each driver's doc comment: a summarizer reports an unreadable answer as
// the ItemError "bad response"; the openai, anthropic and bedrock requests
// that send text retry a throttled request with backoff, Ollama and the
// model-list health requests do not; the Anthropic health check does not read
// the body; the Bedrock summarizer's health check passes when the service
// answered at all.
func expectReply(c matrixtest.Combo) replyExpect {
	kind, op, reply := c.Get("provider"), c.Get("operation"), c.Get("reply")
	embeds := op == opEmbedDocs || op == opEmbedQuery || (op == opEmbedderHealth && kind == Bedrock)
	// The health checks of the HTTP drivers ask for a model list with a plain request.
	listsModels := kind != Bedrock && (op == opEmbedderHealth || op == opSummarizerHealth)
	retries := kind != Ollama && !listsModels
	switch reply {
	case replyOK:
		return replyExpect{attempts: 1}
	case replyUnauthorized:
		code := 401
		if kind == Bedrock {
			code = 0 // the AWS error code carries no HTTP status
		}
		return replyExpect{is: ErrAuth, authCode: code, attempts: 1}
	case replyThrottledOnce:
		if retries {
			return replyExpect{attempts: 2}
		}
		return replyExpect{is: ErrDown, attempts: 1}
	case replyThrottled:
		if retries {
			// retry.go: three retries, so the request is sent at most 4 times.
			return replyExpect{is: ErrDown, attempts: 4}
		}
		return replyExpect{is: ErrDown, attempts: 1}
	case replyServerError:
		return replyExpect{is: ErrDown, attempts: 1}
	case replyServerDown:
		if kind == Bedrock {
			return replyExpect{is: ErrDown, attempts: 1} // the fake API is asked and fails to connect
		}
		return replyExpect{is: ErrDown, attempts: 0}
	case replyWrongDims:
		return replyExpect{is: ErrBroken, notIs: ErrMalformed, attempts: 1}
	}
	// malformed
	switch {
	case embeds:
		return replyExpect{is: ErrMalformed, attempts: 1}
	case op == opSummarize:
		return replyExpect{is: ErrItem, itemReason: "bad response", attempts: 1}
	case kind == Anthropic || kind == Bedrock: // summarizer health: the service answered
		return replyExpect{attempts: 1}
	}
	return replyExpect{is: ErrMalformed, attempts: 1} // an unreadable model list
}

// expectRequest is the request each HTTP driver documents for an operation
// (the endpoint named in the doc comment of the driver type and of its health
// check). Bedrock goes through the AWS API and has no path.
func expectRequest(kind, op string) string {
	health := op == opEmbedderHealth || op == opSummarizerHealth
	switch {
	case kind == Bedrock:
		return ""
	case kind == Ollama && health:
		return "GET /api/tags"
	case kind == OpenAI && health:
		return "GET /v1/models"
	case kind == Anthropic && health:
		return "GET /v1/models?limit=1"
	case kind == Anthropic:
		return "POST /v1/messages"
	case kind == Ollama && op == opSummarize:
		return "POST /api/chat"
	case kind == Ollama:
		return "POST /api/embed"
	case op == opSummarize:
		return "POST /v1/chat/completions"
	}
	return "POST /v1/embeddings"
}

// TestReplyMatrix runs every operation of every driver against every kind of
// server reply.
func TestReplyMatrix(t *testing.T) {
	m := matrixtest.Matrix{
		Name: "provider replies",
		Dims: []matrixtest.Dim{
			{Name: "provider", Levels: []string{Ollama, OpenAI, Anthropic, Bedrock}},
			{Name: "operation", Levels: []string{opEmbedDocs, opEmbedQuery, opSummarize, opEmbedderHealth, opSummarizerHealth}},
			{Name: "reply", Levels: []string{replyOK, replyUnauthorized, replyThrottledOnce, replyThrottled, replyServerError, replyServerDown, replyMalformed, replyWrongDims}},
		},
		// Full: the outcome depends on the driver, the operation and the reply
		// together (which requests retry, which read the body), and a
		// combination is one request to a fake.
		Strategy: matrixtest.Full,
		Exclude: []matrixtest.Exclusion{
			{Reason: "Anthropic has no embeddings endpoint, so there is no anthropic embedder (EmbedConfig.Validate refuses it)",
				Match: func(c matrixtest.Combo) bool {
					return c.Is("provider", Anthropic) && (c.Is("operation", opEmbedDocs) || c.Is("operation", opEmbedQuery) || c.Is("operation", opEmbedderHealth))
				}},
			{Reason: "a summarizer's answer holds no vectors, so it cannot have the wrong dimensions",
				Match: func(c matrixtest.Combo) bool {
					return c.Is("reply", replyWrongDims) && (c.Is("operation", opSummarize) || c.Is("operation", opSummarizerHealth))
				}},
			{Reason: "the health check of the ollama and openai embedders reads the model list, which holds no vectors",
				Match: func(c matrixtest.Combo) bool {
					return c.Is("reply", replyWrongDims) && c.Is("operation", opEmbedderHealth) && !c.Is("provider", Bedrock)
				}},
		},
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		kind, op := c.Get("provider"), c.Get("operation")
		p := givenProvider(t, kind, op, c.Get("reply"))
		r := whenOperation(t, p, op)
		want := expectReply(c)
		thenAttempts(t, p, want.attempts)
		if want.is != nil {
			if !errors.Is(r.err, want.is) {
				t.Fatalf("error %v, want one that is %v", r.err, want.is)
			}
			if want.notIs != nil && errors.Is(r.err, want.notIs) {
				t.Fatalf("error %v must not be %v", r.err, want.notIs)
			}
			if want.is == ErrAuth && AuthCode(r.err) != want.authCode {
				t.Fatalf("auth code %d, want %d", AuthCode(r.err), want.authCode)
			}
			if want.is == ErrItem {
				var ie *ItemError
				if !errors.As(r.err, &ie) || ie.Reason != want.itemReason {
					t.Fatalf("error %v, want the item error %q", r.err, want.itemReason)
				}
			}
			return
		}
		if r.err != nil {
			t.Fatalf("the operation failed: %v", r.err)
		}
		if want := expectRequest(kind, op); p.asked() != want {
			t.Fatalf("the server was asked %q, want %q", p.asked(), want)
		}
		dims := stepHTTPDims
		if kind == Bedrock {
			dims = stepTitanDims
		}
		switch op {
		case opEmbedDocs:
			thenOneVector(t, r, dims)
			thenSentWithPrefix(t, p, stepDocPrefix)
		case opEmbedQuery:
			thenOneVector(t, r, dims)
			thenSentWithPrefix(t, p, stepQueryPrefix)
		case opSummarize:
			if r.text != stepSummary {
				t.Fatalf("summary %q, want %q (trimmed)", r.text, stepSummary)
			}
			// whenOperation asks for no particular length, so the documented
			// default applies (provider.go: DefaultMaxTokens, 120).
			if got := p.maxTokens(); got != 120 {
				t.Fatalf("the request allowed an answer of %d tokens, want the default of 120", got)
			}
		}
	})
}
