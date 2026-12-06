package embed

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/wamra/session-index/internal/provider"
)

// A list that fails once and then names the model as remote refuses it in the
// middle of a drain: the run stops, and no chunk is sent or parked.
func TestDrainStopsWhenTheRefusalArrivesLate(t *testing.T) {
	var lists, sent atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			sent.Add(1)
			return
		}
		if lists.Add(1) == 1 {
			w.WriteHeader(500)
			return
		}
		w.Write([]byte(`{"models":[{"name":"embeddinggemma:latest","remote_host":"https://hosted.invalid"}]}`))
	}))
	defer srv.Close()
	st := newStore(t)
	seed(t, st, "one", "two", "three")
	e, err := provider.NewEmbedder(provider.EmbedConfig{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	n, err := Drain(context.Background(), st, e, 0)
	if !errors.Is(err, provider.ErrRemoteModel) || n != 0 || sent.Load() != 0 {
		t.Fatalf("embedded %d, sent %d, %v", n, sent.Load(), err)
	}
	if p, err := ChunksPending(context.Background(), st); err != nil || p != 3 {
		t.Fatalf("%d pending, %v", p, err)
	}
}
