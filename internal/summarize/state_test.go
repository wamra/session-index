package summarize

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/wamra/session-index/internal/metrics"
	"github.com/wamra/session-index/internal/provider"
)

// A skipped row is neither done, failed nor pending, and RetryFailed leaves it.
func TestSkippedIsCountedApartAndSurvivesRetry(t *testing.T) {
	st, _ := fixture(t)
	ctx := context.Background()
	before, err := Count(ctx, st.DB())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO summaries(text, created_at, status, fail_reason) VALUES('', '2026-01-01T00:00:00Z', 'skipped', 'binary')`,
		`INSERT INTO summaries(text, model, created_at, status, fail_reason) VALUES('', 'ollama:m', '2026-01-01T00:00:00Z', 'failed', 'empty')`,
		`INSERT INTO summaries(text, model, created_at, status, fail_reason) VALUES('', 'ollama:m', '2026-01-01T00:00:00Z', 'failed', 'http 400')`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	c, err := Count(ctx, st.DB())
	if err != nil {
		t.Fatal(err)
	}
	if c.Skipped != before.Skipped+1 || c.Failed != before.Failed+2 || c.Done != before.Done ||
		c.PendingTool != before.PendingTool || c.PendingChange != before.PendingChange || c.PendingAsset != before.PendingAsset {
		t.Fatalf("counts %+v after adding 1 skipped and 2 failed to %+v", c, before)
	}
	if n, err := RetryFailed(ctx, st.DB(), "empty"); err != nil || n != 1 {
		t.Fatalf("RetryFailed(empty) removed %d (%v), want 1", n, err)
	}
	if n, err := RetryFailed(ctx, st.DB(), ""); err != nil || n != 1 {
		t.Fatalf("RetryFailed() removed %d (%v), want 1", n, err)
	}
	if n, err := RetryFailed(ctx, st.DB(), "binary"); err != nil || n != 0 {
		t.Fatalf("RetryFailed(binary) removed %d (%v), want 0: a skipped row is not a failure", n, err)
	}
	if c, _ = Count(ctx, st.DB()); c.Skipped != before.Skipped+1 || c.Failed != before.Failed {
		t.Fatalf("counts %+v after the retries", c)
	}
}

// An archive nobody has opened for writing since the migration still carries
// the old markers; the counts must read them the same way.
func TestCountReadsAnArchiveFromBeforeTheMigration(t *testing.T) {
	st, _ := fixture(t)
	for _, q := range []string{
		`DELETE FROM summaries`,
		`ALTER TABLE summaries DROP COLUMN status`,
		`ALTER TABLE summaries DROP COLUMN fail_reason`,
		`INSERT INTO summaries(text, model, created_at) VALUES('a summary', 'ollama:m', '2026-01-01T00:00:00Z')`,
		`INSERT INTO summaries(text, model, created_at) VALUES('', 'failed:http 400', '2026-01-01T00:00:00Z')`,
		`INSERT INTO summaries(text, model, created_at) VALUES('', 'failed:binary', '2026-01-01T00:00:00Z')`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	c, err := Count(context.Background(), st.DB())
	if err != nil {
		t.Fatal(err)
	}
	if c.Done != 1 || c.Failed != 1 || c.Skipped != 1 {
		t.Fatalf("counts %+v, want 1 done, 1 failed, 1 skipped", c)
	}
	var reason string
	s := StateOf(st.DB())
	if err := st.DB().QueryRow(`SELECT ` + s.Reason + ` FROM summaries WHERE ` + s.Failed).Scan(&reason); err != nil || reason != "http 400" {
		t.Fatalf("reason %q (%v), want http 400", reason, err)
	}
}

// cancelling is a summarizer that ends the run's context before it answers,
// as a budget or a stop does to the request in flight.
type cancelling struct {
	cancel context.CancelFunc
	calls  atomic.Int32
}

func (c *cancelling) Summarize(ctx context.Context, _, _ string, _ int) (string, error) {
	c.calls.Add(1)
	c.cancel()
	return "", ctx.Err()
}
func (*cancelling) Fingerprint() string          { return stepFingerprint }
func (*cancelling) Health(context.Context) error { return nil }

var _ provider.Summarizer = (*cancelling)(nil)

func TestACallTheRunEndedIsNotMeasuredAsFailed(t *testing.T) {
	dir := t.TempDir()
	rec := metrics.New(dir, "")
	ctx, cancel := context.WithCancel(metrics.With(context.Background(), rec))
	defer cancel()
	if _, err := generate(ctx, &cancelling{cancel: cancel}, "system", "user", 100); err == nil {
		t.Fatal("the cancelled call returned no error")
	}
	if _, err := generate(metrics.With(context.Background(), rec), givenSummarizer(replyRefused), "system", "user", 100); err == nil {
		t.Fatal("the refused call returned no error")
	}
	rec.Flush()
	sum, err := metrics.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var calls, failed int64
	for _, m := range sum.Models {
		if m.Stage == metrics.StageSummarize {
			calls, failed = calls+m.Calls, failed+m.Failed
		}
	}
	if calls != 2 || failed != 1 {
		t.Fatalf("measured %d calls, %d failed; want 2 calls and only the refused one failed", calls, failed)
	}
}
