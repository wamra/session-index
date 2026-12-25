package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// State is what a driver can tell about its model before any text is sent.
type State int

const (
	// Ready: the model can answer now (loaded, or nothing to load).
	Ready State = iota
	// Cold: the server has the model but it is not loaded; the first request
	// pays the load time.
	Cold
	// Missing: the server is reachable and does not have the model.
	Missing
	// Down: the server cannot be reached.
	Down
)

func (s State) String() string {
	switch s {
	case Ready:
		return "ready"
	case Cold:
		return "cold"
	case Missing:
		return "missing"
	case Down:
		return "down"
	}
	return fmt.Sprintf("state(%d)", int(s))
}

// Warm-up modes (config key warmup.mode).
const (
	// WarmupAuto loads a model only when it is installed but not loaded.
	WarmupAuto = "auto"
	// WarmupOn asks the driver to load the model whenever it is present.
	WarmupOn = "on"
	// WarmupOff never loads a model; the state is still checked.
	WarmupOff = "off"
)

// ValidWarmupMode reports whether m is one of the warm-up modes.
func ValidWarmupMode(m string) bool {
	return m == WarmupAuto || m == WarmupOn || m == WarmupOff
}

// Readier is implemented by every embedder and summarizer driver.
type Readier interface {
	// Ready is a cheap, bounded check that is never billable and sends no text.
	// An unreachable server is (Down, nil); an error is something the stage
	// must report as it is (a refused hosted model, rejected credentials).
	Ready(ctx context.Context) (State, error)
	// Warm loads the model. It is a no-op where nothing loads, and never a
	// billable request.
	Warm(ctx context.Context) error
}

// WarmError: the server is reachable and has the model, but loading it did not
// finish (or failed). The stage reports it once and leaves its items pending.
type WarmError struct {
	Model   string
	Timeout time.Duration
	Err     error
}

func (e *WarmError) Error() string {
	if errors.Is(e.Err, context.DeadlineExceeded) {
		return fmt.Sprintf("model %s did not finish loading in %s", e.Model, e.Timeout.Round(time.Second))
	}
	return fmt.Sprintf("loading model %s failed: %v", e.Model, e.Err)
}
func (e *WarmError) Unwrap() error { return e.Err }

// MissingError: the server is reachable and does not have the model.
type MissingError struct{ Model, Where string }

func (e *MissingError) Error() string {
	return fmt.Sprintf("model %s is not installed at %s", e.Model, e.Where)
}

// Prepare checks r before a run uses it and loads it when the mode asks for it:
//   - Ready: go; mode "on" still calls Warm.
//   - Cold: modes "auto" and "on" call Warm under warmTimeout, "off" does not.
//   - Missing and Down: returned unchanged, Warm is never called, the caller
//     stops before touching any item.
//
// A Warm that fails or runs past warmTimeout returns (Cold, *WarmError): the
// server is reachable but the load did not finish; the caller reports it once
// and its items stay pending. An error from Ready is returned as it is.
func Prepare(ctx context.Context, r Readier, mode string, warmTimeout time.Duration) (State, error) {
	st, err := r.Ready(ctx)
	if err != nil {
		return st, err
	}
	switch st {
	case Missing, Down:
		return st, nil
	case Ready:
		if mode != WarmupOn {
			return st, nil
		}
	case Cold:
		if mode == WarmupOff {
			return st, nil
		}
	}
	wctx := ctx
	if warmTimeout > 0 {
		var cancel context.CancelFunc
		wctx, cancel = context.WithTimeout(ctx, warmTimeout)
		defer cancel()
	}
	if err := r.Warm(wctx); err != nil {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		return Cold, &WarmError{Timeout: warmTimeout, Err: err}
	}
	return Ready, nil
}

var (
	preparedMu sync.Mutex
	prepared   = map[string]bool{}
)

// ResetPrepared forgets which models Gate found ready (tests).
func ResetPrepared() {
	preparedMu.Lock()
	prepared = map[string]bool{}
	preparedMu.Unlock()
}

// Gate runs Prepare on x (an Embedder or Summarizer) when it is a Readier and
// turns the outcome into the error a stage reports: nil to go on, *MissingError,
// an error wrapping ErrDown for an unreachable server, a *WarmError, or what
// Ready returned. model and where (the server address) only word the errors and
// key the cache: a model found ready, or loaded, is not asked about again in
// this process, so catch-up slices do not repeat the check.
func Gate(ctx context.Context, x any, mode string, warmTimeout time.Duration, model, where string) error {
	r, ok := x.(Readier)
	if !ok {
		return nil
	}
	key := fmt.Sprintf("%T|%s|%s", x, where, model)
	preparedMu.Lock()
	done := prepared[key]
	preparedMu.Unlock()
	if done {
		return nil
	}
	st, err := Prepare(ctx, r, mode, warmTimeout)
	var we *WarmError
	if errors.As(err, &we) {
		we.Model = model
	}
	if err != nil {
		return err
	}
	switch st {
	case Missing:
		return &MissingError{Model: model, Where: where}
	case Down:
		return fmt.Errorf("%w: no answer from %s", ErrDown, where)
	}
	if st == Ready {
		preparedMu.Lock()
		prepared[key] = true
		preparedMu.Unlock()
	}
	return nil
}

// noTimeout is hc without its overall timeout, so that a load bounded by a
// context may outlast the client's request timeout.
func noTimeout(hc *http.Client) *http.Client {
	if hc == nil {
		return &http.Client{}
	}
	c := *hc
	c.Timeout = 0
	return &c
}

// probeStatus is the State a reachable server's HTTP answer to a listing stands for.
func probeStatus(code int) State {
	if code >= 500 {
		return Down
	}
	return Ready
}

// postDrain sends body and discards the reply; a non-2xx status is an error.
func postDrain(ctx context.Context, hc *http.Client, u, key string, body []byte) error {
	resp, err := request(ctx, noTimeout(hc), http.MethodPost, u, key, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := statusError(resp); err != nil {
		return err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	return nil
}
