package summarize

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
	"github.com/wamra/session-index/internal/provider"
)

// runExpect is what a run over one item must leave behind.
type runExpect struct {
	calls        int    // requests the summarizer must have seen
	done, failed int    // Stats of the run
	err          error  // nil, provider.ErrDown or ErrTimeouts
	status       string // status of the summaries row; "" when there must be none
	reason       string // fail_reason of the summaries row
	model        string // model of the summaries row
	text         string // text of the summaries row
	pending      bool   // the item still waits for a summary
}

// expectRun is the oracle of the run matrix, written from the documentation
// of Run, RetryFailed, BreakerThreshold and TimeoutLimit: a usable reply is
// stored under the summarizer's fingerprint; a failure of the item (an empty
// reply, a rejected request) is parked with status failed and its reason, and not asked
// again until RetryFailed removes the row; a provider that is down parks
// nothing and ends the run with its error; a timeout parks nothing either,
// the item is asked again, and the run ends after TimeoutLimit timeouts in a row.
func expectRun(c matrixtest.Combo) runExpect {
	if c.Is("earlier failure", "parked") {
		return runExpect{status: StatusFailed, reason: "old", model: stepFingerprint}
	}
	switch c.Get("reply") {
	case replySummary:
		return runExpect{calls: 1, done: 1, status: StatusOK, model: stepFingerprint, text: stepSummaryText}
	case replyEmpty:
		return runExpect{calls: 1, failed: 1, status: StatusFailed, reason: "empty", model: stepFingerprint}
	case replyRefused:
		return runExpect{calls: 1, failed: 1, status: StatusFailed, reason: "http 400", model: stepFingerprint}
	case replyDown:
		return runExpect{calls: 1, err: provider.ErrDown, pending: true}
	}
	return runExpect{calls: TimeoutLimit, err: ErrTimeouts, pending: true}
}

// TestRunMatrix runs every kind of item against every kind of reply, for an
// item never tried, one parked by an earlier run, and one parked and released
// with RetryFailed.
func TestRunMatrix(t *testing.T) {
	m := matrixtest.Matrix{
		Name: "summarize run",
		Dims: []matrixtest.Dim{
			{Name: "kind", Levels: []string{KindTool, KindChange, KindAsset}},
			{Name: "reply", Levels: []string{replySummary, replyEmpty, replyRefused, replyDown, replyTimeout}},
			{Name: "earlier failure", Levels: []string{"none", "parked", "retried"}},
		},
		// Full over what remains: what is stored depends on all three conditions.
		Strategy: matrixtest.Full,
		Exclude: []matrixtest.Exclusion{
			{Reason: "a parked item is not asked again, so the reply cannot matter: one reply is tried",
				Match: func(c matrixtest.Combo) bool {
					return c.Is("earlier failure", "parked") && !c.Is("reply", replySummary)
				}},
			{Reason: "an item released with RetryFailed is an untried item again: one reply shows that it is asked, the rest repeat the untried rows",
				Match: func(c matrixtest.Combo) bool {
					return c.Is("earlier failure", "retried") && !c.Is("reply", replySummary)
				}},
			{Reason: "a provider that is down or times out stores nothing, so the kind of item has nowhere to show: one kind is tried",
				Match: func(c matrixtest.Combo) bool {
					return (c.Is("reply", replyDown) || c.Is("reply", replyTimeout)) && !c.Is("kind", KindTool)
				}},
		},
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		kind := c.Get("kind")
		st, _ := fixture(t)
		if !c.Is("earlier failure", "none") {
			givenParked(t, st, kind, "old")
			thenPending(t, st, kind, 0)
		}
		if c.Is("earlier failure", "retried") {
			n, err := RetryFailed(context.Background(), st.DB(), "")
			if err != nil || n != 1 {
				t.Fatalf("RetryFailed removed %d rows (%v), want 1", n, err)
			}
			thenPending(t, st, kind, 1)
		}
		sum := givenSummarizer(c.Get("reply"))
		r := whenRun(t, st, sum, kind)

		want := expectRun(c)
		if want.err == nil && r.err != nil || want.err != nil && !errors.Is(r.err, want.err) {
			t.Fatalf("run error %v, want %v", r.err, want.err)
		}
		if r.stats.Done != want.done || r.stats.Failed != want.failed {
			t.Fatalf("stats %+v, want done %d failed %d", r.stats, want.done, want.failed)
		}
		if got := int(sum.calls.Load()); got != want.calls {
			t.Fatalf("%d requests, want %d", got, want.calls)
		}
		thenSent(t, st, want.calls)
		row := thenSummaryRow(t, st, kind)
		if row.found != (want.status != "") || row.status != want.status || row.reason != want.reason || row.model != want.model || row.text != want.text {
			t.Fatalf("summaries row %+v, want status %q reason %q model %q text %q", row, want.status, want.reason, want.model, want.text)
		}
		if want.pending {
			thenPending(t, st, kind, 1)
		} else {
			thenPending(t, st, kind, 0)
		}
		// Only a real summary becomes searchable: one chunk, of the kind's form.
		chunkKind, chunkText := "summary", stepSummaryText
		if kind == KindChange {
			chunkKind, chunkText = "filechange", "/p/main.go (Edit 2026-03-04): "+stepSummaryText
		}
		var texts []string
		rows, err := st.DB().Query(`SELECT text FROM chunks WHERE kind=?`, chunkKind)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			texts = append(texts, s)
		}
		rows.Close()
		if want.done == 1 {
			if len(texts) != 1 || texts[0] != chunkText {
				t.Fatalf("%s chunks %q, want one holding %q", chunkKind, texts, chunkText)
			}
		} else if len(texts) != 0 {
			t.Fatalf("no summary was written, yet there are %s chunks: %s", chunkKind, strings.Join(texts, " | "))
		}
		// The other two kinds were not asked for and stay pending.
		for _, other := range []string{KindTool, KindChange, KindAsset} {
			if other != kind {
				thenPending(t, st, other, 1)
			}
		}
	})
}
