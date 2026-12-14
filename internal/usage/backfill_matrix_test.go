package usage

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
)

func asstUsageLine(uuid, msg, model string, out int) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":%q,"timestamp":"2026-03-02T10:00:00Z","message":{"id":%q,"model":%q,"usage":{"input_tokens":10,"output_tokens":%d}}}`, uuid, msg, model, out)
}

// givenHistory stores five archived lines: two lines of one response (the
// first with the placeholder count a streamed response starts with), a user
// line, an assistant line whose stored bytes cannot be read, and a second
// response. Four of them are assistant lines, the last has record id 9.
func givenHistory(t *testing.T, db *sql.DB) {
	t.Helper()
	givenFile(t, db, 1, "s1", "main", "", "mac")
	givenFile(t, db, 2, "s2", "main", "", "mac")
	givenRecord(t, db, 2, 1, "s1", "assistant", asstUsageLine("a1", "msg_1", "claude-opus-5-5", 1))
	givenRecord(t, db, 3, 1, "s1", "assistant", asstUsageLine("a2", "msg_1", "claude-opus-5-5", 40))
	givenRecord(t, db, 5, 1, "s1", "user", `{"type":"user","uuid":"u1","message":{"usage":{}}}`)
	mustExec(t, db, `INSERT INTO records(id, file_id, line_no, byte_off, byte_len, type, session_id, raw) VALUES(7,1,7,0,3,'assistant','s1',x'010203')`)
	givenRecord(t, db, 9, 2, "s2", "assistant", asstUsageLine("a3", "msg_2", "claude-haiku-4-5", 7))
}

// The usage backfill reads the assistant lines above its stored watermark,
// or all of them with full, and leaves the archive marked as read.
// Full factorial: 3 x 2 x 2 is small.
var backfillMatrix = matrixtest.Matrix{
	Name: "usage backfill",
	Dims: []matrixtest.Dim{
		{Name: "watermark", Levels: []string{"absent", "zero", "at-last-line"}},
		{Name: "full", Levels: []string{"no", "yes"}},
		{Name: "history", Levels: []string{"none", "some"}},
	},
	Strategy: matrixtest.Full,
	Exclude: []matrixtest.Exclusion{
		{Reason: "an archive without lines has no last line for the watermark to stand at",
			Match: func(c matrixtest.Combo) bool { return c.Is("watermark", "at-last-line") && c.Is("history", "none") }},
	},
}

func TestBackfillMatrix(t *testing.T) {
	ctx := context.Background()
	matrixtest.Run(t, backfillMatrix, func(t *testing.T, c matrixtest.Combo) {
		db := givenArchive(t)
		mustExec(t, db, `DELETE FROM meta WHERE key=?`, BackfillKey)
		some := c.Is("history", "some")
		if some {
			givenHistory(t, db)
		}
		switch c.Get("watermark") {
		case "zero":
			mustExec(t, db, `INSERT INTO meta(key,value) VALUES(?, '0')`, BackfillKey)
		case "at-last-line":
			mustExec(t, db, `INSERT INTO meta(key,value) VALUES(?, '9')`, BackfillKey)
		}
		if need, err := NeedsBackfill(ctx, db); err != nil || need != c.Is("watermark", "absent") {
			t.Fatalf("before: NeedsBackfill = %v, %v", need, err)
		}

		// Oracle: what the run must read and leave behind.
		want := BackfillResult{}
		if some {
			want = BackfillResult{Lines: 4, Rows: 2, From: 0, Upto: 9}
		}
		if c.Is("watermark", "at-last-line") && c.Is("full", "no") {
			want = BackfillResult{Lines: 0, Rows: 0, From: 9, Upto: 9}
		}
		var progress []int64
		got, err := Backfill(ctx, db, c.Is("full", "yes"), func(n int64) { progress = append(progress, n) })
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("result %+v, want %+v", got, want)
		}
		if wantProgress := want.Lines > 0; (len(progress) > 0) != wantProgress || (wantProgress && progress[len(progress)-1] != want.Lines) {
			t.Errorf("progress %v for %d lines", progress, want.Lines)
		}
		if need, err := NeedsBackfill(ctx, db); err != nil || need {
			t.Errorf("after: NeedsBackfill = %v, %v", need, err)
		}
		var mark string
		if err := db.QueryRow(`SELECT value FROM meta WHERE key=?`, BackfillKey).Scan(&mark); err != nil || mark != fmt.Sprint(want.Upto) {
			t.Errorf("watermark %q, %v; want %d", mark, err, want.Upto)
		}
		if want.Rows == 2 {
			// The response written twice is one row with the larger count,
			// owned by its first line.
			var out, rec, file int64
			var sid, model string
			if err := db.QueryRow(`SELECT output_tokens, record_id, file_id, session_id, model FROM usage WHERE message_id='msg_1' AND part='main'`).
				Scan(&out, &rec, &file, &sid, &model); err != nil {
				t.Fatal(err)
			}
			if out != 40 || rec != 2 || file != 1 || sid != "s1" || model != "claude-opus-5-5" {
				t.Errorf("msg_1: output %d record %d file %d session %s model %s", out, rec, file, sid, model)
			}
		}
		// A second run without full reads nothing more and changes nothing.
		again, err := Backfill(ctx, db, false, nil)
		if err != nil || again != (BackfillResult{Rows: want.Rows, From: want.Upto, Upto: want.Upto}) {
			t.Errorf("second run %+v, %v", again, err)
		}
	})
}

func TestBackfillAndNeedsBackfillReportAClosedArchive(t *testing.T) {
	db := givenArchive(t)
	db.Close()
	for _, full := range []bool{false, true} {
		if _, err := Backfill(context.Background(), db, full, nil); err == nil {
			t.Errorf("full=%v: a closed archive must be an error", full)
		}
	}
	if _, err := NeedsBackfill(context.Background(), db); err == nil {
		t.Error("NeedsBackfill: a closed archive must be an error")
	}
}

// The upsert keeps the counts of the line with the most output and the
// owner of the earliest line that is not a fork's copy, whatever the order.
func TestUpsertMergeIsIndependentOfOrder(t *testing.T) {
	type line struct {
		r        Row
		rec, fid int64
		sid      string
	}
	lines := []line{
		{Row{MessageID: "m", Part: PartMain, Model: "claude-opus-5-5", TS: "t-fork", Forked: true, Output: 90, Input: 9, Effort: "high"}, 1, 5, "fork"},
		{Row{MessageID: "m", Part: PartMain, Model: "claude-opus-5-5", TS: "t-first", AgentType: "Explore", Output: 1, Input: 1}, 4, 6, "origin"},
		{Row{MessageID: "m", Part: PartMain, Model: "claude-opus-5-5", TS: "t-second", Output: 90, Input: 8, Effort: "low"}, 6, 6, "origin"},
	}
	for _, order := range [][]int{{0, 1, 2}, {2, 1, 0}, {1, 2, 0}, {1, 0, 2}} {
		db := givenArchive(t)
		for _, i := range order {
			givenUsage(t, db, lines[i].r, lines[i].rec, lines[i].fid, lines[i].sid)
		}
		var n, rec, fid, forked, in, out int64
		var sid, ts, agent, effort string
		if err := db.QueryRow(`SELECT count(*), record_id, file_id, session_id, forked, ts, agent_type, effort, input_tokens, output_tokens FROM usage`).
			Scan(&n, &rec, &fid, &sid, &forked, &ts, &agent, &effort, &in, &out); err != nil {
			t.Fatal(err)
		}
		// Owner: record 4 (the earliest line that is not forked). Counts: of
		// the lines with 90 output tokens, the later record (6).
		if n != 1 || rec != 4 || fid != 6 || sid != "origin" || forked != 0 || ts != "t-first" || agent != "Explore" || effort != "low" || in != 8 || out != 90 {
			t.Errorf("order %v: n=%d record=%d file=%d session=%s forked=%d ts=%s agent=%s effort=%s in=%d out=%d", order, n, rec, fid, sid, forked, ts, agent, effort, in, out)
		}
	}
}

// dashboardPayload returns the data a rendered page carries.
func dashboardPayload(t *testing.T, page []byte) dashData {
	t.Helper()
	i := bytes.Index(dashboardHTML, dashboardMarker)
	if i < 0 {
		t.Fatal("the page template has no data marker")
	}
	head, tail := dashboardHTML[:i], dashboardHTML[i+len(dashboardMarker):]
	if !bytes.HasPrefix(page, head) || !bytes.HasSuffix(page, tail) {
		t.Fatal("the page is not the template around its data")
	}
	raw := page[len(head) : len(page)-len(tail)]
	if bytes.Contains(raw, []byte("</script>")) {
		t.Fatal("the data can close the script element")
	}
	var d dashData
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return d
}

func TestDashboardPayload(t *testing.T) {
	recs := aggregateRecs()
	recs[0].Title = "</script><b>First"
	recs[1].Title = recs[0].Title
	// A second request of the first cell, and an unpriced model.
	recs = append(recs,
		Rec{Row: Row{MessageID: "m5", Part: PartMain, Model: "claude-opus-5-5", Effort: "high", Input: 1, Output: 2, CacheRead: 3, CacheWrite5m: 4, CacheWrite1h: 5, Thinking: 6},
			SessionID: "s1", Title: "</script><b>First", Project: "/w/alpha", Kind: "main", Profile: "mac", Time: localTime(2026, 3, 2, 18), Cost: 0.0000004, Priced: true},
		Rec{Row: Row{MessageID: "m6", Part: PartMain, Model: "claude-nova-9", Input: 1}, SessionID: "s3", Time: localTime(2026, 3, 2, 19)})
	page, err := Dashboard(recs, localTime(2026, 5, 1, 9))
	if err != nil {
		t.Fatal(err)
	}
	d := dashboardPayload(t, page)

	if d.Generated != "2026-05-01 09:00" || d.PricingAsOf != PricingAsOf || d.PricingSource != PricingSource {
		t.Errorf("header %q %q %q", d.Generated, d.PricingAsOf, d.PricingSource)
	}
	// The record without a timestamp (the local model) is left out.
	for name, pair := range map[string][2][]string{
		"days":     {d.Days, {"2026-03-02", "2026-03-04", "2026-04-07"}},
		"models":   {d.Models, {"claude-opus-5-5", "claude-fable-5-2", "claude-haiku-4-5", "claude-nova-9"}},
		"families": {d.Families, {"Opus", "Fable", "Haiku", "Other"}},
		"agents":   {d.Agents, {"main", "Explore"}},
		"efforts":  {d.Efforts, {"high", "-"}},
		"projects": {d.Projects, {"/w/alpha", "/w/beta", ""}},
		"profiles": {d.Profiles, {"mac", "mbp", ""}},
		"unpriced": {d.Unpriced, {"claude-nova-9"}},
	} {
		if !reflect.DeepEqual(pair[0], pair[1]) {
			t.Errorf("%s %q, want %q", name, pair[0], pair[1])
		}
	}
	// One entry per session, in order of first appearance.
	wantSessions := []dashSession{
		{"s1", "</script><b>First", "/w/alpha", "mac"},
		{"s2", "Second", "/w/beta", "mbp"},
		{"s3", "", "", ""},
	}
	if !reflect.DeepEqual(d.Sessions, wantSessions) {
		t.Errorf("sessions %+v, want %+v", d.Sessions, wantSessions)
	}
	// [day, model, agent, effort, requests, input, output, cacheRead,
	// write5m, write1h, thinking, cost, project, profile]
	wantCube := [][]float64{
		{0, 0, 0, 0, 2, 101, 12, 3, 4, 5, 6, 3, 0, 0}, // both Opus requests of the first day; the cost rounds to a millionth
		{1, 1, 0, 0, 0, 50, 5, 0, 0, 0, 0, 5, 0, 0},   // the advisor part is not a request
		{2, 2, 1, 1, 1, 10, 1, 0, 0, 0, 0, 1, 1, 1},
		{0, 3, 0, 1, 1, 1, 0, 0, 0, 0, 0, 0, 2, 2},
	}
	if !reflect.DeepEqual(d.Cube, wantCube) {
		t.Errorf("cube\n got %v\nwant %v", d.Cube, wantCube)
	}
	// [day, session, requests, output, cost]
	wantSessionCube := [][]float64{{0, 0, 2, 12, 3}, {1, 0, 0, 5, 5}, {2, 1, 1, 1, 1}, {0, 2, 1, 0, 0}}
	if !reflect.DeepEqual(d.SessionCube, wantSessionCube) {
		t.Errorf("session cube\n got %v\nwant %v", d.SessionCube, wantSessionCube)
	}
}

// An empty report still renders, with empty lists rather than nulls, so the
// page's script can read their lengths.
func TestDashboardWithoutRecords(t *testing.T) {
	page, err := Dashboard(nil, localTime(2026, 5, 1, 9))
	if err != nil {
		t.Fatal(err)
	}
	d := dashboardPayload(t, page)
	if len(d.Days)+len(d.Cube)+len(d.Sessions)+len(d.SessionCube)+len(d.Unpriced) != 0 {
		t.Errorf("payload %+v", d)
	}
	for _, list := range []string{`"days":[]`, `"cube":[]`, `"sessions":[]`, `"session_cube":[]`, `"unpriced_models":[]`} {
		if !strings.Contains(string(page), list) {
			t.Errorf("the page lacks %s", list)
		}
	}
}
