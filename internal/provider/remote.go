package provider

// Ollama can run a model on Ollama's hosted service: the local server takes the
// request and forwards the text. The server's address therefore does not say
// whether text leaves the machine, and such models are refused. There is no
// opt-in for them.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
)

// ErrRemoteModel: the model runs off this machine behind a server that
// session-index treats as local. Errors of this class are *RemoteModelError values.
var ErrRemoteModel = errors.New("hosted model refused")

// RemoteModelError is an ErrRemoteModel failure with the model and the evidence.
type RemoteModelError struct{ Model, Why string }

func (e *RemoteModelError) Error() string {
	return fmt.Sprintf("model %q refused: %s, so the local server would forward the text off this machine; session-index has no opt-in for that, choose a model that runs locally", e.Model, e.Why)
}

func (e *RemoteModelError) Is(target error) bool { return target == ErrRemoteModel }

// CloudModelName reports whether an Ollama model name selects a hosted model:
// the tag is "cloud" or ends in "-cloud" (any case). A name without a tag that
// ends in "-cloud" counts too.
func CloudModelName(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	i := strings.LastIndex(m, ":")
	if i < 0 {
		return strings.HasSuffix(m, "-cloud")
	}
	tag := strings.TrimSpace(m[i+1:])
	if strings.Contains(tag, "/") { // the colon belongs to a registry port
		return strings.HasSuffix(tag, "-cloud")
	}
	return tag == "cloud" || strings.HasSuffix(tag, "-cloud")
}

// behindLocalServer reports whether the provider is one that can be a local
// Ollama: provider ollama (which session-index treats as local at any address), or
// openai (Ollama serves that API too) at a local address.
func behindLocalServer(providerName, baseURL string) bool {
	return providerName == Ollama || providerName == OpenAI && localHost(baseURL)
}

// CheckModelName refuses a model whose name selects a hosted Ollama model behind
// a server treated as local. It makes no request. The constructors do not call
// it: archiving builds the embedder and sends no text, so it must keep working
// with a refused model configured. The drivers refuse at every operation.
func CheckModelName(providerName, baseURL, model string) error {
	if behindLocalServer(providerName, baseURL) && CloudModelName(model) {
		return &RemoteModelError{model, "its name selects an Ollama cloud model"}
	}
	return nil
}

// Verifier is implemented by drivers that can tell, without sending any text,
// whether their model runs off this machine.
type Verifier interface {
	Verify(ctx context.Context) error
}

// Verify asks x (an Embedder or Summarizer) when it is a Verifier. An error of
// class ErrRemoteModel means nothing may be sent; any other error means the
// server could not be asked.
func Verify(ctx context.Context, x any) error {
	if v, ok := x.(Verifier); ok {
		return v.Verify(ctx)
	}
	return nil
}

// ollamaModel is one entry of GET /api/tags. Ollama sets remote_model and
// remote_host on models it runs elsewhere.
type ollamaModel struct {
	Name        string `json:"name"`
	Model       string `json:"model"`
	RemoteModel string `json:"remote_model"`
	RemoteHost  string `json:"remote_host"`
}

func (m ollamaModel) reportedRemote() bool { return m.RemoteModel != "" || m.RemoteHost != "" }

func (m ollamaModel) remote() bool {
	return m.reportedRemote() || CloudModelName(m.Name) || CloudModelName(m.Model)
}

// fullModelName is the form two spellings of one Ollama model share: lower case,
// without the default registry and namespace, with the default tag written out.
func fullModelName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(strings.TrimPrefix(s, "registry.ollama.ai/"), "library/")
	if s != "" && strings.LastIndex(s, ":") <= strings.LastIndex(s, "/") {
		s += ":latest"
	}
	return s
}

// remoteEntry refuses model when the entry it resolves to is reported remote.
func remoteEntry(models []ollamaModel, model string) error {
	want := fullModelName(model)
	for _, m := range models {
		if m.reportedRemote() && (fullModelName(m.Name) == want || fullModelName(m.Model) == want) {
			return &RemoteModelError{model, "the server reports it as a remote model"}
		}
	}
	return nil
}

func decodeTags(r io.Reader) ([]ollamaModel, error) {
	var body struct {
		Models []ollamaModel `json:"models"`
	}
	err := json.NewDecoder(r).Decode(&body)
	return body.Models, err
}

// maxTagsBytes bounds the model list the guard reads.
const maxTagsBytes = 8 << 20

// remoteGuard is the check a driver makes before it sends text: the model's
// name, then what the server's model list (GET {base}/api/tags) says about it.
// A pass is remembered for the life of the driver.
type remoteGuard struct{ passed atomic.Bool }

// unchecked is the ErrDown failure to read the model list. The cause is kept as
// text only: a client timeout otherwise matches context.DeadlineExceeded, which
// a summarize run takes for its own budget ending and goes round again.
func unchecked(model string, err error) error {
	return fmt.Errorf("%w: cannot check that model %s is local: %v", ErrDown, model, err)
}

// check returns nil when text may be sent. A list that names the model as
// remote blocks it, and so does a server that cannot be reached, cuts the answer
// short or fails. Provider ollama is also blocked by any other error status
// except "no such endpoint"; provider openai is not, as its server need not be an
// Ollama. An answer that is not a model list says nothing and passes.
func (g *remoteGuard) check(ctx context.Context, hc *http.Client, providerName, base, key, model string) error {
	if !behindLocalServer(providerName, base) {
		return nil
	}
	if err := CheckModelName(providerName, base, model); err != nil {
		return err
	}
	if g.passed.Load() {
		return nil
	}
	resp, err := request(ctx, hc, http.MethodGet, base+"/api/tags", key, nil)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return unchecked(model, err)
	}
	defer resp.Body.Close()
	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxTagsBytes))
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return unchecked(model, err)
		}
		models, err := decodeTags(bytes.NewReader(b))
		if err == nil {
			if err := remoteEntry(models, model); err != nil {
				return err
			}
		}
	case code == http.StatusNotFound, code == http.StatusMethodNotAllowed, code == http.StatusNotImplemented:
	case providerName == Ollama && (code == http.StatusUnauthorized || code == http.StatusForbidden):
		return statusError(resp)
	case providerName == Ollama, code >= 500:
		// never an item error: the input is not at fault, so nothing is marked failed
		return fmt.Errorf("%w: cannot check that model %s is local: HTTP %d", ErrDown, model, code)
	}
	g.passed.Store(true)
	return nil
}
