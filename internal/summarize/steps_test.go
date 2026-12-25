package summarize

import (
	"context"
	"database/sql"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
)

// Reusable steps for summarize tests: given the fixture archive (one pending
// item of each kind, see fixture) and a summarizer that answers in a known
// way, when a run is made, then the summary row, the search chunk and the
// items still pending.

// Summarizer replies of givenSummarizer.
const (
	replySummary = "summary" // a usable summary
	replyEmpty   = "empty"   // a reply of white space only
	replyRefused = "refused" // the request for this item is rejected (HTTP 400)
	replyDown    = "down"    // the provider cannot be reached (HTTP 500)
	replyTimeout = "timeout" // the request ran into its timeout
)

const (
	stepSummaryText = "the summary"
	stepFingerprint = "stub:model-1"
)

// stubSummarizer answers every request with one reply and counts the requests.
type stubSummarizer struct {
	reply string
	calls atomic.Int32
}

func (s *stubSummarizer) Summarize(context.Context, string, string, int) (string, error) {
	s.calls.Add(1)
	switch s.reply {
	case replySummary:
		return "  " + stepSummaryText + "\n", nil
	case replyEmpty:
		return " \n ", nil
	case replyRefused:
		return "", &provider.ItemError{Reason: "http 400"}
	case replyDown:
		return "", fmt.Errorf("%w: HTTP 500", provider.ErrDown)
	case replyTimeout:
		return "", &provider.ItemError{Reason: "timeout"}
	}
	return "", fmt.Errorf("stubSummarizer: unknown reply %q", s.reply)
}
func (*stubSummarizer) Fingerprint() string          { return stepFingerprint }
func (*stubSummarizer) Health(context.Context) error { return nil }

// givenSummarizer returns a summarizer that gives reply to every request.
func givenSummarizer(reply string) *stubSummarizer { return &stubSummarizer{reply: reply} }

// givenParked marks the fixture's one item of kind as failed with reason, as
// an earlier run would have, and returns the item.
func givenParked(t *testing.T, st *store.Store, kind, reason string) Target {
	t.Helper()
	ts, err := Pending(context.Background(), st.DB(), kind, 10)
	if err != nil || len(ts) != 1 {
		t.Fatalf("the fixture must hold one pending %s item: %d %v", kind, len(ts), err)
	}
	tg := ts[0]
	var q string
	var args []any
	switch kind {
	case KindTool:
		q, args = `INSERT INTO summaries(record_id, idx, text, model, created_at, status, fail_reason) VALUES(?,?,'',?,'2026-01-01T00:00:00Z','failed',?)`, []any{tg.RecordID, tg.Idx}
	case KindAsset:
		q, args = `INSERT INTO summaries(asset_id, text, model, created_at, status, fail_reason) VALUES(?,'',?,'2026-01-01T00:00:00Z','failed',?)`, []any{tg.AssetID}
	case KindChange:
		q, args = `INSERT INTO summaries(change_id, text, model, created_at, status, fail_reason) VALUES(?,'',?,'2026-01-01T00:00:00Z','failed',?)`, []any{tg.ChangeID}
	}
	if _, err := st.DB().Exec(q, append(args, stepFingerprint, reason)...); err != nil {
		t.Fatal(err)
	}
	return tg
}

// runResult is what one Run returned.
type runResult struct {
	stats Stats
	err   error
}

// stepClock is the fixed time of the daily counter in these tests.
func stepClock() time.Time { return time.Date(2026, 3, 5, 12, 0, 0, 0, time.UTC) }

// whenRun summarizes the pending items of the given kinds (none: all kinds).
func whenRun(t *testing.T, st *store.Store, c provider.Summarizer, kinds ...string) runResult {
	t.Helper()
	stats, err := Run(context.Background(), st, c, Opts{Kinds: kinds, Now: stepClock})
	return runResult{stats, err}
}

// summaryRow is the stored outcome of the fixture's item of one kind.
type summaryRow struct {
	found                       bool
	text, model, status, reason string
}

// thenSummaryRow reads the summaries row of the fixture's item of kind.
func thenSummaryRow(t *testing.T, st *store.Store, kind string) summaryRow {
	t.Helper()
	col := map[string]string{KindTool: "record_id", KindAsset: "asset_id", KindChange: "change_id"}[kind]
	var r summaryRow
	err := st.DB().QueryRow(`SELECT COALESCE(text,''), COALESCE(model,''), status, COALESCE(fail_reason,'') FROM summaries WHERE `+col+` IS NOT NULL`).Scan(&r.text, &r.model, &r.status, &r.reason)
	switch err {
	case nil:
		r.found = true
	case sql.ErrNoRows:
	default:
		t.Fatal(err)
	}
	return r
}

// thenPending fails unless want items of kind are still waiting for a summary.
func thenPending(t *testing.T, st *store.Store, kind string, want int) {
	t.Helper()
	ts, err := Pending(context.Background(), st.DB(), kind, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != want {
		t.Fatalf("%d pending %s items, want %d", len(ts), kind, want)
	}
}

// thenSent fails unless the daily counter says want items were sent to the provider.
func thenSent(t *testing.T, st *store.Store, want int) {
	t.Helper()
	got, err := store.UsageToday(context.Background(), st.DB(), store.UsageSummarize, stepClock())
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("the daily counter says %d items were sent, want %d", got, want)
	}
}
