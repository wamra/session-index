package embed

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
)

func TestDailyCapErrorText(t *testing.T) {
	if got := (&ErrDailyCap{Used: 2000, Cap: 2000}).Error(); got != "daily cap reached: 2000 of 2000 chunks embedded today (UTC); remaining chunks stay pending" {
		t.Fatalf("%q", got)
	}
}

func TestQueryReturnsTheOneVector(t *testing.T) {
	st := givenChunks(t, 0)
	v, err := Query(context.Background(), givenEmbedder(t, st, replyOK), "what changed")
	if err != nil || len(v) != store.VecDim || v[0] != 1 {
		t.Fatalf("vector of %d, first %v, err %v", len(v), firstOr(v), err)
	}
	if _, err := Query(context.Background(), givenEmbedder(t, st, replyDown), "what changed"); !errors.Is(err, ErrOllamaDown) {
		t.Fatalf("down: %v", err)
	}
}

func firstOr(v []float32) float32 {
	if len(v) == 0 {
		return 0
	}
	return v[0]
}

// sizingEmbedder learns its vector size from the first request, as an
// embedder of a model with no known size does.
type sizingEmbedder struct {
	stubEmbedder
	learns int
}

func (s *sizingEmbedder) Embed(ctx context.Context, texts []string, prefix string) ([][]float32, error) {
	if s.reply == replyDown {
		return s.stubEmbedder.Embed(ctx, texts, prefix)
	}
	s.dims = s.learns
	return s.stubEmbedder.Embed(ctx, texts, prefix)
}

// What a drain checks before it sends any chunk.
func TestDrainPreconditions(t *testing.T) {
	ctx := context.Background()
	t.Run("an embedder of another model is refused", func(t *testing.T) {
		st := givenChunks(t, 1)
		emb := givenEmbedder(t, st, replyOK)
		emb.fingerprint = "ollama|another-model|768||v1"
		r := whenDrain(t, st, emb, 0)
		if !errors.Is(r.err, ErrFingerprintMismatch) || emb.calls.Load() != 0 {
			t.Fatalf("%v after %d requests", r.err, emb.calls.Load())
		}
		thenChunks(t, st, 0, 0, 1)
	})
	t.Run("an embedder of another vector size is broken", func(t *testing.T) {
		st := givenChunks(t, 1)
		emb := givenEmbedder(t, st, replyOK)
		emb.dims = 5
		r := whenDrain(t, st, emb, 0)
		if !errors.Is(r.err, provider.ErrBroken) || !strings.Contains(r.err.Error(), "embedder dimension 5, archive chunk_vec has 768") || emb.calls.Load() != 0 {
			t.Fatalf("%v after %d requests", r.err, emb.calls.Load())
		}
		thenChunks(t, st, 0, 0, 1)
	})
	t.Run("an unknown vector size is learned with one probe", func(t *testing.T) {
		st := givenChunks(t, 2)
		emb := &sizingEmbedder{stubEmbedder: *givenEmbedder(t, st, replyOK), learns: store.VecDim}
		emb.dims = 0
		n, err := Drain(ctx, st, emb, 0)
		if n != 2 || err != nil || emb.calls.Load() != 2 {
			t.Fatalf("n=%d err=%v after %d requests, want the probe and one batch", n, err, emb.calls.Load())
		}
		thenChunks(t, st, 2, 0, 0)
		thenSentToday(t, st, 0) // counted on the day it ran, not on the steps' fixed day
	})
	t.Run("a probe that fails ends the drain", func(t *testing.T) {
		st := givenChunks(t, 1)
		emb := &sizingEmbedder{stubEmbedder: *givenEmbedder(t, st, replyDown)}
		emb.dims = 0
		r := whenDrain(t, st, emb, 0)
		if !errors.Is(r.err, ErrOllamaDown) || emb.calls.Load() != 1 {
			t.Fatalf("%v after %d requests", r.err, emb.calls.Load())
		}
		thenChunks(t, st, 0, 0, 1)
		thenSentToday(t, st, 0)
	})
	t.Run("a hosted model is refused before anything is sent", func(t *testing.T) {
		st := givenChunks(t, 1)
		r := whenDrain(t, st, NewClient("http://127.0.0.1:1", "big:cloud"), 0)
		if !errors.Is(r.err, provider.ErrRemoteModel) {
			t.Fatalf("%v", r.err)
		}
		thenChunks(t, st, 0, 0, 1)
		thenSentToday(t, st, 0)
	})
	t.Run("an archive without a fingerprint is an error", func(t *testing.T) {
		st := givenChunks(t, 1)
		emb := givenEmbedder(t, st, replyOK)
		if _, err := st.DB().Exec(`DELETE FROM meta WHERE key='embedder_fingerprint'`); err != nil {
			t.Fatal(err)
		}
		if r := whenDrain(t, st, emb, 0); r.err == nil || emb.calls.Load() != 0 {
			t.Fatalf("%v after %d requests", r.err, emb.calls.Load())
		}
	})
	t.Run("a vector size that is not a number is an error", func(t *testing.T) {
		st := givenChunks(t, 1)
		emb := givenEmbedder(t, st, replyOK)
		if _, err := st.DB().Exec(`INSERT INTO meta(key,value) VALUES('vec_dims','many') ON CONFLICT(key) DO UPDATE SET value='many'`); err != nil {
			t.Fatal(err)
		}
		r := whenDrain(t, st, emb, 0)
		if r.err == nil || !strings.Contains(r.err.Error(), `meta.vec_dims "many"`) || emb.calls.Load() != 0 {
			t.Fatalf("%v after %d requests", r.err, emb.calls.Load())
		}
	})
	t.Run("a cancelled drain reports the cancellation", func(t *testing.T) {
		st := givenChunks(t, 1)
		emb := givenEmbedder(t, st, replyOK)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := Drain(cctx, st, emb, 10); !errors.Is(err, context.Canceled) || emb.calls.Load() != 0 {
			t.Fatalf("%v after %d requests", err, emb.calls.Load())
		}
	})
}

// cancellingEmbedder rejects its requests and cancels the drain's context
// while doing so.
type cancellingEmbedder struct {
	stubEmbedder
	cancel context.CancelFunc
}

func (c *cancellingEmbedder) Embed(context.Context, []string, string) ([][]float32, error) {
	c.calls.Add(1)
	c.cancel()
	return nil, &provider.ItemError{Reason: "http 400"}
}

// A drain cancelled during a request parks nothing: the rejection may be the
// cancellation's doing.
func TestDrainCancelledDuringARequestParksNothing(t *testing.T) {
	st := givenChunks(t, 3)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	emb := &cancellingEmbedder{stubEmbedder: *givenEmbedder(t, st, replyOK), cancel: cancel}
	n, err := Drain(ctx, st, emb, 10)
	if n != 0 || !errors.Is(err, context.Canceled) || emb.calls.Load() != 1 {
		t.Fatalf("n=%d err=%v after %d requests", n, err, emb.calls.Load())
	}
	thenChunks(t, st, 0, 0, 3)
}

// A failure to store the vectors leaves every chunk pending.
func TestDrainStoreFailureLeavesChunksPending(t *testing.T) {
	for name, damage := range map[string]string{
		"no vector table":   `DROP TABLE chunk_vec`,
		"no sessions table": `DROP TABLE sessions`,
	} {
		t.Run(name, func(t *testing.T) {
			st := givenChunks(t, 2)
			emb := givenEmbedder(t, st, replyOK)
			if _, err := st.DB().Exec(damage); err != nil {
				t.Fatal(err)
			}
			r := whenDrain(t, st, emb, 0)
			if r.err == nil || r.n != 0 {
				t.Fatalf("n=%d err=%v, want an error and nothing embedded", r.n, r.err)
			}
			if got := count(t, st, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`); got != 2 {
				t.Fatalf("%d chunks pending, want 2", got)
			}
		})
	}
}

// With the archive closed, or its folder gone, a drain fails without a request.
func TestDrainWithoutAnArchive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "archive")
	st, err := store.Open(filepath.Join(dir, "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	emb := givenEmbedder(t, st, replyOK)
	st.Close()
	if _, err := ChunksPending(context.Background(), st); err == nil {
		t.Error("ChunksPending on a closed archive")
	}
	if r := whenDrain(t, st, emb, 0); r.err == nil || errors.Is(r.err, ErrLocked) || emb.calls.Load() != 0 {
		t.Fatalf("closed archive: %v after %d requests", r.err, emb.calls.Load())
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(st); err == nil || errors.Is(err, ErrLocked) {
		t.Fatalf("lock without the folder: %v, want an error that is not ErrLocked", err)
	}
	if r := whenDrain(t, st, emb, 0); r.err == nil || errors.Is(r.err, ErrLocked) {
		t.Fatalf("drain without the folder: %v", r.err)
	}
}

// The lock is exclusive and can be taken again once released.
func TestTryLockIsExclusive(t *testing.T) {
	st := givenChunks(t, 0)
	l, err := TryLock(st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(st); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock: %v", err)
	}
	l.Release()
	again, err := TryLock(st)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	again.Release()
}
