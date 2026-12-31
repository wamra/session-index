package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/store"
)

const sidB = "22222222-2222-2222-2222-222222222222"

// tcUse is the JSON of one tool_use block.
func tcUse(id, name, input string) string {
	return fmt.Sprintf(`{"type":"tool_use","id":%q,"name":%q,"input":%s}`, id, name, input)
}

// tcCall is an assistant line of response msg that makes the given tool calls.
func tcCall(session string, n int, msg string, uses ...string) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":"c%d-%s","sessionId":"%s","timestamp":"2026-01-01T00:00:%02dZ","message":{"role":"assistant","id":%q,"model":"claude-opus-4-8","usage":{"input_tokens":3,"output_tokens":9},"content":[%s]}}`,
		n, session[:1], session, n, msg, strings.Join(uses, ",")) + "\n"
}

// tcText is a response with no tool call.
func tcText(session string, n int, msg string) string {
	return tcCall(session, n, msg, `{"type":"text","text":"done"}`)
}

// tcResult is the user line carrying the result of call id: size bytes.
func tcResult(session string, n int, id string, size int) string {
	return fmt.Sprintf(`{"type":"user","uuid":"r%d-%s","sessionId":"%s","timestamp":"2026-01-01T00:00:%02dZ","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":%q}]}}`,
		n, session[:1], session, n, id, strings.Repeat("x", size)) + "\n"
}

// tcFixture is one session of nine tool calls, one of them unanswered, and
// ten API responses (msg_1 .. msg_10). In order, with the result bytes:
//
//	t1 Grep 100, t2 Read 300, t3 session-index 50, t4 Read 200, t5 Read 400,
//	t6 rg|head 120, t7 Edit 2, t8 Glob 10, t9 Read (no result).
func tcFixture(session string) string {
	return tcCall(session, 1, "msg_1", tcUse("t1", "Grep", `{"pattern":"x"}`)) + tcResult(session, 2, "t1", 100) +
		tcCall(session, 3, "msg_2", tcUse("t2", "Read", `{"file_path":"/a"}`)) + tcResult(session, 4, "t2", 300) +
		tcCall(session, 5, "msg_3", tcUse("t3", "Bash", `{"command":"session-index search x"}`)) + tcResult(session, 6, "t3", 50) +
		tcCall(session, 7, "msg_4", tcUse("t4", "Read", `{"file_path":"/b"}`)) + tcResult(session, 8, "t4", 200) +
		tcCall(session, 9, "msg_5", tcUse("t5", "Read", `{"file_path":"/c"}`)) + tcResult(session, 10, "t5", 400) +
		tcCall(session, 11, "msg_6", tcUse("t6", "Bash", `{"command":"rg foo | head"}`)) + tcResult(session, 12, "t6", 120) +
		tcCall(session, 13, "msg_7", tcUse("t7", "Edit", `{"file_path":"/a"}`)) + tcResult(session, 14, "t7", 2) +
		tcCall(session, 15, "msg_8", tcUse("t8", "Glob", `{"pattern":"*"}`)) + tcResult(session, 16, "t8", 10) +
		tcText(session, 17, "msg_9") +
		tcCall(session, 18, "msg_10", tcUse("t9", "Read", `{"file_path":"/d"}`))
}

func writeSession(t *testing.T, root, session, content string, appendMode bool) {
	t.Helper()
	write(t, strings.Replace(mainPath(root), sid, session, 1), content, appendMode)
}

func callsDump(t *testing.T, st *store.Store) string {
	t.Helper()
	rows, err := st.DB().Query(`SELECT tool_use_id, session_id, name, class, input_bytes, COALESCE(result_bytes,-1) FROM tool_calls ORDER BY session_id, ts, record_id, idx`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id, s, name, class string
		var in, res int
		if err := rows.Scan(&id, &s, &name, &class, &in, &res); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s %s %s %s in=%d res=%d\n", id, s[:1], name, class, in, res)
	}
	return b.String()
}

func TestEnrichToolCallsFillsTheTableOnceAndIncrementally(t *testing.T) {
	st, root := setup(t)
	ctx := context.Background()
	// A transcript repeats lines: t3's call appears twice.
	dup := tcCall(sid, 5, "msg_3", tcUse("t3", "Bash", `{"command":"session-index search x"}`))
	writeSession(t, root, sid, tcFixture(sid)+dup, false)
	sweep(t, st, root)

	n, err := EnrichToolCalls(ctx, st)
	if err != nil || n != 9 {
		t.Fatalf("first pass: n=%d err=%v", n, err)
	}
	want := `t1 1 Grep grep in=15 res=100
t2 1 Read read in=18 res=300
t3 1 Bash index in=36 res=50
t4 1 Read read in=18 res=200
t5 1 Read read in=18 res=400
t6 1 Bash grep in=27 res=120
t7 1 Edit other in=18 res=2
t8 1 Glob find in=15 res=10
t9 1 Read read in=18 res=-1
`
	if got := callsDump(t, st); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if n, err := EnrichToolCalls(ctx, st); err != nil || n != 0 {
		t.Fatalf("second pass: n=%d err=%v", n, err)
	}
	if got := callsDump(t, st); got != want {
		t.Fatalf("second pass changed rows:\n%s", got)
	}

	// A new session adds only its own rows.
	writeSession(t, root, sidB, tcCall(sidB, 1, "msg_b1", tcUse("b1", "Grep", `{"pattern":"y"}`))+tcResult(sidB, 2, "b1", 7), false)
	sweep(t, st, root)
	if n, err := EnrichToolCalls(ctx, st); err != nil || n != 1 {
		t.Fatalf("new session: n=%d err=%v", n, err)
	}
	if got := callsDump(t, st); got != want+"b1 2 Grep grep in=15 res=7\n" {
		t.Fatalf("got\n%s", got)
	}
}

func TestEnrichToolCallsResumesInBatches(t *testing.T) {
	defer func(n int) { enrichBatch = n }(enrichBatch)
	enrichBatch = 2
	st, root := setup(t)
	writeSession(t, root, sid, tcFixture(sid), false)
	sweep(t, st, root)
	ctx := context.Background()
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := EnrichToolCalls(cctx, st); err == nil {
		t.Fatal("a cancelled pass reported no error")
	}
	if n := count(t, st, `SELECT count(*) FROM tool_calls`); n != 0 {
		t.Fatalf("cancelled pass wrote %d rows", n)
	}
	if n, err := EnrichToolCalls(ctx, st); err != nil || n != 9 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

// A result is archived after its call: the pass that sees the call leaves the
// result empty, a later pass fills it.
func TestEnrichToolCallsFillsAResultThatArrivesLater(t *testing.T) {
	st, root := setup(t)
	ctx := context.Background()
	writeSession(t, root, sid, tcCall(sid, 1, "msg_1", tcUse("t1", "Read", `{"file_path":"/a"}`)), false)
	sweep(t, st, root)
	if _, err := EnrichToolCalls(ctx, st); err != nil {
		t.Fatal(err)
	}
	if got := callsDump(t, st); got != "t1 1 Read read in=18 res=-1\n" {
		t.Fatalf("got %q", got)
	}
	writeSession(t, root, sid, tcResult(sid, 2, "t1", 321), true)
	sweep(t, st, root)
	if _, err := EnrichToolCalls(ctx, st); err != nil {
		t.Fatal(err)
	}
	if got := callsDump(t, st); got != "t1 1 Read read in=18 res=321\n" {
		t.Fatalf("got %q", got)
	}
}

func TestToolUseBlockValues(t *testing.T) {
	st, root := setup(t)
	ctx := context.Background()
	if ReadToolUse(ctx, st.DB()) != nil {
		t.Fatal("an empty table must give no block")
	}
	writeSession(t, root, sid, tcFixture(sid), false)
	sweep(t, st, root)
	if _, err := EnrichToolCalls(ctx, st); err != nil {
		t.Fatal(err)
	}
	b := ReadToolUse(ctx, st.DB())
	if b == nil {
		t.Fatal("no block")
	}
	got, _ := json.Marshal(b)
	want := `{"since":"2026-01-01T00:00:01Z","last":"2026-01-01T00:00:18Z","rows":[` +
		`{"day":"2026-01-01","class":"find","calls":1,"with_result":1,"result_b":10},` +
		`{"day":"2026-01-01","class":"grep","calls":2,"with_result":2,"result_b":220},` +
		`{"day":"2026-01-01","class":"index","calls":1,"with_result":1,"result_b":50},` +
		`{"day":"2026-01-01","class":"other","calls":1,"with_result":1,"result_b":2},` +
		`{"day":"2026-01-01","class":"read","calls":4,"with_result":3,"result_b":900}],` +
		// grep results 100 and 120; read results 300, 200, 400. After t1 one read (t2) then the index call stops
		// the look; after t6 the find call stops it before any read: (1+0)/2.
		`"calibration":{"grep_b_mean":110,"read_b_mean":300,"reads_after_grep_mean":0.5,"grep_calls":2,"read_calls":3},` +
		// t3: the reads t4 and t5 (600 B), then the grep t6 stops the look. Responses after t3's own: msg_4 .. msg_10.
		// claude-opus-4-8 is priced at 5 in, 0.50 cache read.
		`"index_calls":{"calls":1,"result_b_mean":50,"reads_after_mean":2,"read_b_after_mean":600,"turns_after_mean":7,"price_in_usd_per_mtok":5,"price_cache_read_usd_per_mtok":0.5},` +
		// t3 is the one lookup: session-index search, 50 B, baseline 2298 + 3513 over 2 calls.
		`"history":{"rule":1,"params":{"grep_bytes":2298,"read_cap":3513,"read_files":1},"skipped_test_builds":0,"rows":[` +
		`{"hour":"2026-01-01T00","plugin":"session-index","op":"search","calls":1,"zero":0,"out_b":50,"base_b":5811,"base_c":2}]},"hunt":{"n":3,"mean_bytes":376.67,"mean_calls":2}}`
	if string(got) != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	// Two reads of an unchanged archive are byte-identical.
	again, _ := json.Marshal(ReadToolUse(ctx, st.DB()))
	if string(again) != string(got) {
		t.Fatal("two reads differ")
	}
	// A later ingest adds responses after the old calls: the block follows.
	writeSession(t, root, sid, tcText(sid, 19, "msg_11"), true)
	sweep(t, st, root)
	if _, err := EnrichToolCalls(ctx, st); err != nil {
		t.Fatal(err)
	}
	if got := ReadToolUse(ctx, st.DB()); got.IndexCalls.TurnsAfterMean != 8 {
		t.Fatalf("turns after: %v", got.IndexCalls.TurnsAfterMean)
	}
}

// An unpriced model leaves both price fields out.
func TestToolUseBlockWithoutPricedModelOmitsPrices(t *testing.T) {
	st, root := setup(t)
	ctx := context.Background()
	line := strings.Replace(tcCall(sid, 1, "msg_1", tcUse("t1", "Bash", `{"command":"code-index search x"}`)), "claude-opus-4-8", "qwen3-local", 1)
	writeSession(t, root, sid, line, false)
	sweep(t, st, root)
	if _, err := EnrichToolCalls(ctx, st); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(ReadToolUse(ctx, st.DB()).IndexCalls)
	if strings.Contains(string(b), "price") || !strings.Contains(string(b), `"calls":1`) {
		t.Fatalf("%s", b)
	}
}

// The look after a call is at most ten calls long, and read-class calls past
// the stop do not count.
func TestReadsAfter(t *testing.T) {
	mk := func(classes ...string) []seqCall {
		var cs []seqCall
		for i, c := range classes {
			cs = append(cs, seqCall{class: c, resultBytes: int64(10 * (i + 1)), hasResult: true})
		}
		return cs
	}
	cases := []struct {
		classes []string
		from    int
		n       int
		bytes   int64
	}{
		{[]string{"grep", "read", "read", "other", "read"}, 0, 3, 20 + 30 + 50},
		{[]string{"grep", "read", "find", "read"}, 0, 1, 20},
		{[]string{"index", "read", "index", "read"}, 0, 1, 20},
		{[]string{"grep", "grep", "read"}, 0, 0, 0},
		{[]string{"grep"}, 0, 0, 0},
		{append([]string{"grep"}, strings.Split(strings.Repeat("read,", 12), ",")[:12]...), 0, 10, 20 + 30 + 40 + 50 + 60 + 70 + 80 + 90 + 100 + 110},
	}
	for i, c := range cases {
		n, b := readsAfter(mk(c.classes...), c.from)
		if n != c.n || b != c.bytes {
			t.Errorf("case %d: got %d reads %d bytes, want %d, %d", i, n, b, c.n, c.bytes)
		}
	}
}

// A hunt is a run of grep, read and find calls of one transcript file with a
// search in it. In order in the main file (result bytes):
//
//	Grep 100, Read 300             hunt (2 calls, 400), ended by an Edit
//	Read 5                         no hunt: reads only
//	session-index search           ends the run
//	Glob 10, test build, Read 20   hunt (2 calls, 30): the test build is passed over
//
// The subagent file of the same session, at the same times, has Grep 1000,
// Read 2000: a hunt of its own (2 calls, 3000).
func TestToolUseHunt(t *testing.T) {
	st, root := setup(t)
	ctx := context.Background()
	use := func(n int, id, name, input string, res int) string {
		return tcCall(sid, n, "msg_"+id, tcUse(id, name, input)) + tcResult(sid, n+1, id, res)
	}
	main := use(1, "a1", "Grep", `{}`, 100) + use(3, "a2", "Read", `{}`, 300) + use(5, "a3", "Edit", `{}`, 1) +
		use(7, "a4", "Read", `{}`, 5) + use(9, "a5", "Bash", `{"command":"session-index search x"}`, 40) +
		use(11, "a6", "Glob", `{}`, 10) + use(13, "a7", "Bash", `{"command":"./session-index search x"}`, 9000) +
		use(15, "a8", "Read", `{}`, 20)
	writeSession(t, root, sid, main, false)
	sub := filepath.Join(strings.TrimSuffix(mainPath(root), ".jsonl"), "subagents", "agent-a1.jsonl")
	write(t, sub, use(2, "s1", "Grep", `{}`, 1000)+use(4, "s2", "Read", `{}`, 2000), false)
	sweep(t, st, root)
	if _, err := EnrichToolCalls(ctx, st); err != nil {
		t.Fatal(err)
	}
	if n := count(t, st, `SELECT count(DISTINCT r.file_id) FROM tool_calls c JOIN records r ON r.id=c.record_id WHERE c.session_id=?`, sid); n != 2 {
		t.Fatalf("setup: the calls come from %d files", n)
	}
	got, _ := json.Marshal(ReadToolUse(ctx, st.DB()).Hunt)
	if want := `{"n":3,"mean_bytes":1143.33,"mean_calls":2}`; string(got) != want {
		t.Fatalf("got %s, want %s", got, want)
	}

	// A block cached by the version before is computed again without new records.
	db := st.DB()
	var top string
	db.QueryRow(`SELECT max(id) FROM records`).Scan(&top)
	db.Exec(`DELETE FROM meta WHERE key LIKE 'tool_use_through%'`)
	db.Exec(`UPDATE meta SET value='{"since":"x"}' WHERE key='tool_use_v1'`)
	db.Exec(`INSERT INTO meta(key,value) VALUES('tool_use_through_v2',?)`, top)
	if _, err := EnrichToolCalls(ctx, st); err != nil {
		t.Fatal(err)
	}
	if h := ReadToolUse(ctx, db).Hunt; h == nil || h.N != 3 {
		t.Fatalf("not refreshed: %+v", h)
	}
}

func TestToolUseHuntOmittedWithoutHunts(t *testing.T) {
	st, root := setup(t)
	ctx := context.Background()
	writeSession(t, root, sid, tcCall(sid, 1, "msg_1", tcUse("t1", "Read", `{}`))+tcResult(sid, 2, "t1", 5), false)
	sweep(t, st, root)
	EnrichToolCalls(ctx, st)
	if raw, _ := json.Marshal(ReadToolUse(ctx, st.DB())); strings.Contains(string(raw), `"hunt"`) {
		t.Fatalf("hunt key present: %s", raw)
	}
}
