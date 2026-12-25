package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// dimTracker holds configured or detected dimensions.
type dimTracker struct{ n atomic.Int64 }

func (d *dimTracker) get() int { return int(d.n.Load()) }

// check validates the vectors' dimensions against the known size, or records
// the size of the first vector when none is known.
func (d *dimTracker) check(vecs [][]float32) error {
	for _, v := range vecs {
		if len(v) == 0 {
			return fmt.Errorf("%w: empty embedding", ErrMalformed)
		}
		if !d.n.CompareAndSwap(0, int64(len(v))) && int(d.n.Load()) != len(v) {
			return fmt.Errorf("%w: embedding dimension %d, expected %d", ErrBroken, len(v), d.n.Load())
		}
	}
	return nil
}

func capAll(texts []string, prefix string) []string {
	in := make([]string, len(texts))
	for i, t := range texts {
		in[i] = prefix + CapRunes(t, MaxChunk)
	}
	return in
}

// OllamaEmbedder talks to Ollama's /api/embed.
type OllamaEmbedder struct {
	BaseURL, Model string
	HTTP           *http.Client
	docPrefix      string
	queryPrefix    string
	dims           dimTracker
	guard          remoteGuard
}

func newOllamaEmbedder(c EmbedConfig) *OllamaEmbedder {
	e := &OllamaEmbedder{BaseURL: c.BaseURL, Model: c.Model, HTTP: newHTTP(), docPrefix: *c.DocPrefix, queryPrefix: *c.QueryPrefix}
	e.dims.n.Store(int64(c.Dims))
	return e
}

// Verify refuses a model that runs off this machine, without sending any text.
func (e *OllamaEmbedder) Verify(ctx context.Context) error {
	return e.guard.check(ctx, e.HTTP, Ollama, e.BaseURL, "", e.Model)
}

func (e *OllamaEmbedder) DocPrefix() string   { return e.docPrefix }
func (e *OllamaEmbedder) QueryPrefix() string { return e.queryPrefix }
func (e *OllamaEmbedder) Dims() int           { return e.dims.get() }
func (e *OllamaEmbedder) Fingerprint() string {
	return Fingerprint(Ollama, e.Model, e.Dims(), e.docPrefix)
}

// Query embeds one search query with the query prefix.
func (e *OllamaEmbedder) Query(ctx context.Context, q string) ([]float32, error) {
	return Query(ctx, e, q)
}

// Embed embeds texts, each capped to 2000 runes before prefix is prepended.
func (e *OllamaEmbedder) Embed(ctx context.Context, texts []string, prefix string) ([][]float32, error) {
	if err := e.Verify(ctx); err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]any{"model": e.Model, "input": capAll(texts, prefix), "truncate": true, "keep_alive": keepAlive})
	resp, err := request(ctx, e.HTTP, http.MethodPost, e.BaseURL+"/api/embed", "", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := statusError(resp); err != nil {
		return nil, err
	}
	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
		PromptEval int64       `json:"prompt_eval_count"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: decode: %v", ErrMalformed, err)
	}
	if len(out.Embeddings) != len(texts) {
		return nil, fmt.Errorf("%w: got %d embeddings for %d inputs", ErrMalformed, len(out.Embeddings), len(texts))
	}
	addUsage(ctx, out.PromptEval, 0)
	if err := e.dims.check(out.Embeddings); err != nil {
		return nil, err
	}
	return out.Embeddings, nil
}

// Health lists Ollama's models (GET /api/tags, 2 s) and checks the model.
func (e *OllamaEmbedder) Health(ctx context.Context) error {
	return ollamaHealth(ctx, e.HTTP, e.BaseURL, e.Model)
}

// keepAlive is how long Ollama keeps the model loaded after a request; the
// warm-up sends the same value so a warmed model stays as long as a used one.
const keepAlive = "15m"

// ollamaHealth refuses a model that runs off this machine, and otherwise wants
// a local entry of the list to match it.
func ollamaHealth(ctx context.Context, hc *http.Client, base, model string) error {
	names, err := ollamaListing(ctx, hc, base, model)
	if err != nil {
		return err
	}
	if !listed(names, model) {
		return fmt.Errorf("model %s not listed at %s", model, base)
	}
	return nil
}

// ollamaListing reads GET /api/tags (2 s) and returns the names of the local
// models. A model that runs off this machine is refused with *RemoteModelError.
func ollamaListing(ctx context.Context, hc *http.Client, base, model string) ([]string, error) {
	if err := CheckModelName(Ollama, base, model); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	resp, err := request(ctx, hc, http.MethodGet, base+"/api/tags", "", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := statusError(resp); err != nil {
		return nil, err
	}
	models, err := decodeTags(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%w: decode: %v", ErrMalformed, err)
	}
	if err := remoteEntry(models, model); err != nil {
		return nil, err
	}
	var names []string
	for _, m := range models {
		if !m.remote() {
			names = append(names, m.Name, m.Model)
		}
	}
	return names, nil
}

// ollamaState is Ready for both Ollama drivers: the model list says whether the
// model is installed, GET /api/ps (2 s) whether it is loaded. A refused hosted
// model is returned as its error and is never warmed. A server that lists
// models but cannot say what is loaded counts as Ready, so auto never loads
// blindly.
func ollamaState(ctx context.Context, hc *http.Client, base, model string) (State, error) {
	names, err := ollamaListing(ctx, hc, base, model)
	switch {
	case errors.Is(err, ErrDown):
		return Down, nil
	case err != nil:
		return Down, err
	case !listed(names, model):
		return Missing, nil
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	resp, err := request(ctx, hc, http.MethodGet, base+"/api/ps", "", nil)
	if err != nil {
		if parent.Err() != nil {
			return Down, err
		}
		return Ready, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Ready, nil
	}
	var body struct {
		Models []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return Ready, nil
	}
	want := fullModelName(model)
	for _, m := range body.Models {
		if listed([]string{m.Name, m.Model}, model) || fullModelName(m.Name) == want || fullModelName(m.Model) == want {
			return Ready, nil
		}
	}
	return Cold, nil
}

// Ready reports whether the model is installed and loaded (see ollamaState).
func (e *OllamaEmbedder) Ready(ctx context.Context) (State, error) {
	return ollamaState(ctx, e.HTTP, e.BaseURL, e.Model)
}

// Warm does nothing: Ollama documents no request that loads an embedding model
// without embedding text, so the first real batch loads it.
func (e *OllamaEmbedder) Warm(context.Context) error { return nil }

// Ready reports whether the model is installed and loaded (see ollamaState).
func (s *OllamaSummarizer) Ready(ctx context.Context) (State, error) {
	return ollamaState(ctx, s.HTTP, s.BaseURL, s.Model)
}

// Warm loads the model with a chat request that has no messages, which Ollama
// answers by loading the model. It sends the keep_alive of a real call and no
// num_ctx, as a real call sends none.
func (s *OllamaSummarizer) Warm(ctx context.Context) error {
	body, _ := json.Marshal(map[string]any{"model": s.Model, "messages": []any{}, "stream": false, "keep_alive": keepAlive})
	return postDrain(ctx, s.HTTP, s.BaseURL+"/api/chat", "", body)
}

var (
	_ Readier = (*OllamaEmbedder)(nil)
	_ Readier = (*OllamaSummarizer)(nil)
)

// OllamaSummarizer talks to Ollama's /api/chat.
type OllamaSummarizer struct {
	BaseURL, Model string
	Temperature    float64
	HTTP           *http.Client
	guard          remoteGuard
}

// Verify refuses a model that runs off this machine, without sending any text.
func (s *OllamaSummarizer) Verify(ctx context.Context) error {
	return s.guard.check(ctx, s.HTTP, Ollama, s.BaseURL, "", s.Model)
}

func newOllamaSummarizer(c SummarizeConfig) *OllamaSummarizer {
	return &OllamaSummarizer{BaseURL: c.BaseURL, Model: c.Model, Temperature: *c.Temperature, HTTP: newHTTP()}
}

func (s *OllamaSummarizer) Fingerprint() string { return Ollama + ":" + s.Model }

// Summarize returns the model's reply. Connection errors and HTTP
// 404/408/429/5xx wrap ErrDown; a request timeout and other failures are
// *ItemError.
func (s *OllamaSummarizer) Summarize(ctx context.Context, system, user string, maxTokens int) (string, error) {
	if maxTokens <= 0 {
		maxTokens = DefaultMaxTokens
	}
	if err := s.Verify(ctx); err != nil {
		return "", err
	}
	body, _ := json.Marshal(map[string]any{
		"model":      s.Model,
		"messages":   []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": user}},
		"stream":     false,
		"think":      false,
		"keep_alive": keepAlive,
		"options":    map[string]any{"temperature": s.Temperature, "num_predict": maxTokens},
	})
	resp, err := request(ctx, s.HTTP, http.MethodPost, s.BaseURL+"/api/chat", "", body)
	if err != nil {
		if isTimeout(err) {
			return "", &ItemError{"timeout"}
		}
		return "", err
	}
	defer resp.Body.Close()
	if err := statusError(resp); err != nil {
		return "", err
	}
	var out struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
		PromptEval int64 `json:"prompt_eval_count"`
		Eval       int64 `json:"eval_count"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &ItemError{"bad response"}
	}
	addUsage(ctx, out.PromptEval, out.Eval)
	return strings.TrimSpace(out.Message.Content), nil
}

func (s *OllamaSummarizer) Health(ctx context.Context) error {
	return ollamaHealth(ctx, s.HTTP, s.BaseURL, s.Model)
}
