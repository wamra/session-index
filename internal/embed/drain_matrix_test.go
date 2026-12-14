package embed

import (
	"errors"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
	"github.com/wamra/session-index/internal/provider"
)

// drainExpect is what a drain must return and leave behind.
type drainExpect struct {
	n                         int   // chunks reported as embedded
	err                       error // nil, or the class of the error
	capHit                    bool  // the error is *ErrDailyCap
	requests                  int   // requests the embedder must have seen
	embedded, parked, pending int   // chunks by state afterwards
	sent                      int   // chunks counted as sent by this drain
}

// stepCap is the daily cap of the "used up" level.
const stepCap = 5

// expectDrain is the oracle of the drain matrix, written from the
// documentation of Drain, DrainCapped and embedBisect: a held lock refuses
// the drain before anything else; with the day's cap used up, pending chunks
// stay pending and the drain reports the cap, while an empty queue is not a
// cap hit; chunks are counted as sent before the request; a provider that is
// down or returns the wrong vector size parks nothing; a text the provider
// rejects is isolated by halving the batch and parked as failed, the others
// are embedded.
func expectDrain(c matrixtest.Combo) drainExpect {
	pending := map[string]int{"none": 0, "one": 1, "several": 3}[c.Get("pending")]
	switch {
	case c.Is("lock", "held"):
		return drainExpect{err: ErrLocked, pending: pending}
	case pending == 0:
		return drainExpect{}
	case c.Is("daily cap", "used up"):
		return drainExpect{capHit: true, pending: pending}
	}
	switch c.Get("embedder") {
	case replyOK:
		return drainExpect{n: pending, requests: 1, embedded: pending, sent: pending}
	case replyDown:
		return drainExpect{err: provider.ErrDown, requests: 1, pending: pending, sent: pending}
	case replyWrongDims:
		return drainExpect{err: provider.ErrBroken, requests: 1, pending: pending, sent: pending}
	}
	// replyPoison: the first chunk is rejected.
	if pending == 1 {
		return drainExpect{requests: 1, parked: 1, sent: 1}
	}
	// Three texts: the whole batch, then the rejected first text alone, then the other two.
	return drainExpect{n: 2, requests: 3, embedded: 2, parked: 1, sent: 3}
}

// TestDrainMatrix drains every queue size with every kind of embedder
// answer, with the lock free or held and the daily cap open or used up.
func TestDrainMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("every combination opens an archive of its own: several seconds on a busy machine")
	}
	m := matrixtest.Matrix{
		Name: "embed drain",
		Dims: []matrixtest.Dim{
			{Name: "pending", Levels: []string{"none", "one", "several"}},
			{Name: "embedder", Levels: []string{replyOK, replyDown, replyPoison, replyWrongDims}},
			{Name: "lock", Levels: []string{"free", "held"}},
			{Name: "daily cap", Levels: []string{"none", "used up"}},
		},
		// Full over what remains: the lock, the cap and an empty queue each
		// decide whether the embedder is asked at all, in that order.
		Strategy: matrixtest.Full,
		Exclude: []matrixtest.Exclusion{
			{Reason: "a held lock, an empty queue and a used-up cap each end the drain before the embedder is asked, so its answer cannot matter: one answer is tried",
				Match: func(c matrixtest.Combo) bool {
					return !c.Is("embedder", replyOK) && (c.Is("lock", "held") || c.Is("pending", "none") || c.Is("daily cap", "used up"))
				}},
		},
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		st := givenChunks(t, map[string]int{"none": 0, "one": 1, "several": 3}[c.Get("pending")])
		emb := givenEmbedder(t, st, c.Get("embedder"))
		maxPerDay, before := 0, 0
		if c.Is("daily cap", "used up") {
			maxPerDay, before = stepCap, stepCap
			givenSentToday(t, st, before)
		}
		if c.Is("lock", "held") {
			givenLockHeld(t, st)
		}
		r := whenDrain(t, st, emb, maxPerDay)

		want := expectDrain(c)
		var capErr *ErrDailyCap
		switch {
		case want.capHit:
			if !errors.As(r.err, &capErr) || capErr.Used != stepCap || capErr.Cap != stepCap {
				t.Fatalf("error %v, want the daily cap %d of %d", r.err, stepCap, stepCap)
			}
		case want.err != nil:
			if !errors.Is(r.err, want.err) {
				t.Fatalf("error %v, want one that is %v", r.err, want.err)
			}
		case r.err != nil:
			t.Fatalf("drain failed: %v", r.err)
		}
		if r.n != want.n {
			t.Fatalf("%d chunks reported embedded, want %d", r.n, want.n)
		}
		if got := int(emb.calls.Load()); got != want.requests {
			t.Fatalf("%d requests to the embedder, want %d", got, want.requests)
		}
		thenChunks(t, st, want.embedded, want.parked, want.pending)
		thenSentToday(t, st, before+want.sent)
	})
}
