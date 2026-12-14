package embed

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
)

// Reusable steps for drain tests: given an archive with pending chunks and an
// embedder that answers in a known way, when the queue is drained, then the
// chunks embedded, parked and still pending, and what was counted as sent.

// Embedder replies of givenEmbedder.
const (
	replyOK        = "ok"              // one vector per text
	replyDown      = "down"            // the provider cannot be reached
	replyPoison    = "rejects one"     // any request holding the text of the first chunk is rejected (HTTP 400)
	replyWrongDims = "wrong dimension" // vectors one number short of the size the embedder states
)

// stepTexts are the chunk texts givenChunks seeds, in order; replyPoison
// rejects the first.
var stepTexts = []string{"BAD alpha", "bravo", "charlie"}

// stubEmbedder answers every request with one reply and counts the requests.
type stubEmbedder struct {
	reply       string
	dims        int
	fingerprint string
	calls       atomic.Int32
}

func (s *stubEmbedder) Embed(_ context.Context, texts []string, _ string) ([][]float32, error) {
	s.calls.Add(1)
	n := s.dims
	switch s.reply {
	case replyDown:
		return nil, fmt.Errorf("%w: HTTP 503", provider.ErrDown)
	case replyPoison:
		for _, t := range texts {
			if strings.Contains(t, "BAD") {
				return nil, &provider.ItemError{Reason: "http 400"}
			}
		}
	case replyWrongDims:
		n--
	}
	out := make([][]float32, len(texts))
	for i := range out {
		out[i] = make([]float32, n)
		out[i][0] = float32(i + 1)
	}
	return out, nil
}
func (s *stubEmbedder) Dims() int                    { return s.dims }
func (s *stubEmbedder) Fingerprint() string          { return s.fingerprint }
func (s *stubEmbedder) Health(context.Context) error { return nil }

// givenEmbedder returns an embedder of the model the archive was built for
// (same fingerprint, same vector size) that gives reply to every request.
func givenEmbedder(t *testing.T, st *store.Store, reply string) *stubEmbedder {
	t.Helper()
	var fp string
	if err := st.DB().QueryRow(`SELECT value FROM meta WHERE key='embedder_fingerprint'`).Scan(&fp); err != nil {
		t.Fatal(err)
	}
	return &stubEmbedder{reply: reply, dims: store.VecDim, fingerprint: provider.NormalizeFingerprint(fp)}
}

// givenChunks opens a temp archive holding the first n of stepTexts as
// chunks that wait for an embedding.
func givenChunks(t *testing.T, n int) *store.Store {
	t.Helper()
	st := newStore(t)
	seed(t, st, stepTexts[:n]...)
	return st
}

// stepClock is the fixed time of the daily counter in these tests.
func stepClock() time.Time { return time.Date(2026, 5, 6, 10, 0, 0, 0, time.UTC) }

// givenSentToday records that n chunks were already sent to the provider today.
func givenSentToday(t *testing.T, st *store.Store, n int) {
	t.Helper()
	if err := store.AddUsage(context.Background(), st.DB(), store.UsageEmbed, n, stepClock()); err != nil {
		t.Fatal(err)
	}
}

// givenLockHeld takes the embed lock, as another embed run would, until the
// test ends.
func givenLockHeld(t *testing.T, st *store.Store) {
	t.Helper()
	l, err := TryLock(st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Release)
}

// drainResult is what one drain returned.
type drainResult struct {
	n   int
	err error
}

// whenDrain drains the queue with at most maxPerDay chunks a day (0: no limit).
func whenDrain(t *testing.T, st *store.Store, c provider.Embedder, maxPerDay int) drainResult {
	t.Helper()
	n, err := DrainCapped(context.Background(), st, c, 128, maxPerDay, stepClock)
	return drainResult{n, err}
}

// thenChunks fails unless the archive holds the wanted numbers of embedded,
// parked ("failed") and still pending chunks, and one vector per embedded chunk.
func thenChunks(t *testing.T, st *store.Store, embedded, parked, pending int) {
	t.Helper()
	got := [4]int{
		count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed'`),
		count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at = 'failed'`),
		count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`),
		count(t, st, `SELECT count(*) FROM chunk_vec`),
	}
	if want := [4]int{embedded, parked, pending, embedded}; got != want {
		t.Fatalf("embedded, parked, pending, vectors = %v, want %v", got, want)
	}
	// Every vector carries the metadata of its own chunk: the filters of a
	// vector search read them from there.
	rows, err := st.DB().Query(`SELECT c.id, v.session_id, v.kind, v.role, v.project, v.ts, c.session_id, c.kind, COALESCE(c.role,''), COALESCE(s.project,''), COALESCE(c.ts,'')
		FROM chunk_vec v JOIN chunks c ON c.id=v.rowid LEFT JOIN sessions s ON s.session_id=c.session_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, vts int64
		var vs, vk, vr, vp, cs, ck, cr, cp, cts string
		if err := rows.Scan(&id, &vs, &vk, &vr, &vp, &vts, &cs, &ck, &cr, &cp, &cts); err != nil {
			t.Fatal(err)
		}
		var wantTS int64
		if ts, err := time.Parse(time.RFC3339, cts); err == nil {
			wantTS = ts.Unix()
		}
		if ck == cr {
			t.Fatalf("fixture: chunk %d has kind and role both %q, so a swap would not show", id, ck)
		}
		if vs != cs || vk != ck || vr != cr || vp != cp || vts != wantTS {
			t.Fatalf("vector of chunk %d: session %q kind %q role %q project %q ts %d; its chunk has %q %q %q %q %d", id, vs, vk, vr, vp, vts, cs, ck, cr, cp, wantTS)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// thenSentToday fails unless the daily counter says want chunks were sent.
func thenSentToday(t *testing.T, st *store.Store, want int) {
	t.Helper()
	got, err := store.UsageToday(context.Background(), st.DB(), store.UsageEmbed, stepClock())
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("the daily counter says %d chunks were sent, want %d", got, want)
	}
}
