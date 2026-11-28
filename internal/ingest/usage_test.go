package ingest

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/usage"
)

const sidFork = "33333333-3333-3333-3333-333333333333"

func usageLine(uuid, msgID, model string, out int, extra string) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":%q,"timestamp":"2026-01-01T00:01:00Z"%s,"message":{"role":"assistant","id":%q,"model":%q,"usage":{"input_tokens":3,"cache_read_input_tokens":100,"output_tokens":%d,"service_tier":"standard"},"content":[{"type":"text","text":"x"}]}}`,
		uuid, extra, msgID, model, out) + "\n"
}

func usageDump(t *testing.T, st *store.Store) string {
	t.Helper()
	rows, err := st.DB().Query(`SELECT u.message_id, u.part, u.session_id, u.forked, u.model, u.input_tokens, u.output_tokens, u.cache_read_tokens,
		(SELECT uuid FROM records r WHERE r.id=u.record_id) FROM usage u ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id, part, sess, model, uuid string
		var forked, in, out, cr int
		if err := rows.Scan(&id, &part, &sess, &forked, &model, &in, &out, &cr, &uuid); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s %s %s forked=%d %s in=%d out=%d read=%d owner=%s\n", id, part, sess, forked, model, in, out, cr, uuid)
	}
	return b.String()
}

// A response is stored once however many lines repeat it: the final counts win
// over the streamed placeholder, a fork's copy does not take the response from
// the session that made it, and backfilling gives exactly what ingest gave.
func TestUsageCountedOncePerResponse(t *testing.T) {
	orig := usageLine("a1", "msg_1", "claude-opus-5-5", 1, "") + // placeholder count of the first streamed block
		usageLine("a2", "msg_1", "claude-opus-5-5", 50, "") +
		usageLine("a3", "msg_1", "claude-opus-5-5", 50, "") +
		usageLine("a4", "msg_2", "claude-sonnet-5-5", 20, "") +
		usageLine("a5", "msg_x", "<synthetic>", 0, "")
	fork := usageLine("f1", "msg_2", "claude-sonnet-5-5", 20, `,"forkedFrom":{"sessionId":"`+sid+`"}`) +
		usageLine("f2", "msg_3", "claude-haiku-5-5", 9, "")
	want := "msg_1 main " + sid + " forked=0 claude-opus-5-5 in=3 out=50 read=100 owner=a1\n" +
		"msg_2 main " + sid + " forked=0 claude-sonnet-5-5 in=3 out=20 read=100 owner=a4\n" +
		"msg_3 main " + sidFork + " forked=0 claude-haiku-5-5 in=3 out=9 read=100 owner=f2\n"
	for _, order := range [][]string{{sid, sidFork}, {sidFork, sid}} {
		st, root := setup(t)
		for _, s := range order {
			p := filepath.Join(root, "proj", s+".jsonl")
			if s == sid {
				write(t, p, orig, false)
			} else {
				write(t, p, fork, false)
			}
			if _, err := File(context.Background(), st, root, p, ""); err != nil {
				t.Fatal(err)
			}
		}
		if got := usageDump(t, st); got != want {
			t.Fatalf("ingest order %v\n got:\n%s\nwant:\n%s", order, got, want)
		}
		if need, err := usage.NeedsBackfill(context.Background(), st.DB()); err != nil || need {
			t.Fatalf("NeedsBackfill after ingest = %v, %v", need, err)
		}
		if _, err := st.DB().Exec(`DELETE FROM usage`); err != nil {
			t.Fatal(err)
		}
		// An archive from before the usage table: history, no rows, no marker.
		if _, err := st.DB().Exec(`DELETE FROM meta WHERE key=?`, usage.BackfillKey); err != nil {
			t.Fatal(err)
		}
		if need, err := usage.NeedsBackfill(context.Background(), st.DB()); err != nil || !need {
			t.Fatalf("NeedsBackfill with unread history = %v, %v", need, err)
		}
		res, err := usage.Backfill(context.Background(), st.DB(), false, nil)
		if err != nil || res.Lines != 7 || res.Rows != 3 {
			t.Fatalf("backfill %+v %v", res, err)
		}
		if need, err := usage.NeedsBackfill(context.Background(), st.DB()); err != nil || need {
			t.Fatalf("NeedsBackfill after backfill = %v, %v", need, err)
		}
		if got := usageDump(t, st); got != want {
			t.Fatalf("backfill, order %v\n got:\n%s\nwant:\n%s", order, got, want)
		}
		// A second run reads nothing new; --full re-reads everything to the same rows.
		if res, err := usage.Backfill(context.Background(), st.DB(), false, nil); err != nil || res.Lines != 0 || res.Rows != 3 {
			t.Fatalf("second backfill %+v %v", res, err)
		}
		if res, err := usage.Backfill(context.Background(), st.DB(), true, nil); err != nil || res.Lines != 7 || usageDump(t, st) != want {
			t.Fatalf("full backfill %+v %v", res, err)
		}
	}
}
