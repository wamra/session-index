package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestParseIndexCall(t *testing.T) {
	bash := func(cmd string) (string, []byte) {
		in, _ := json.Marshal(map[string]string{"command": cmd})
		return "Bash", in
	}
	cases := []struct {
		name, cmd string // cmd empty: an MCP call, name is the tool
		plugin    string
		op        string
		test      bool
		ok        bool
	}{
		{name: "mcp__code-index__search", plugin: "code-index", op: "search", ok: true},
		{name: "mcp__plugin_session-index_session-index__show", plugin: "session-index", op: "show", ok: true},
		{name: "mcp__specs-index__coverage", plugin: "specs-index", op: "coverage", ok: true},
		{name: "mcp__code-index__status"},
		{name: "mcp__code-index__reindex"},
		{name: "mcp__other__search"},
		{name: "Read"},
		{name: "Bash", cmd: "cd x && code-index search foo | head", plugin: "code-index", op: "search", ok: true},
		{name: "Bash", cmd: "FOO=1 /usr/local/bin/session-index show abc", plugin: "session-index", op: "show", ok: true},
		{name: "Bash", cmd: "session-index --json search x", plugin: "session-index", op: "search", ok: true},
		{name: "Bash", cmd: "/private/tmp/b/code-index search x", plugin: "code-index", op: "search", test: true, ok: true},
		{name: "Bash", cmd: "./code-index search x", plugin: "code-index", op: "search", test: true, ok: true},
		{name: "Bash", cmd: "../bin/specs-index trace BRD-1", plugin: "specs-index", op: "trace", test: true, ok: true},
		{name: "Bash", cmd: "/repo/dist/session-index_darwin/session-index files a.go", plugin: "session-index", op: "files", test: true, ok: true},
		{name: "Bash", cmd: "$B search x"},
		{name: "Bash", cmd: "code-index status"},
		{name: "Bash", cmd: "code-index index; code-index callers Foo", plugin: "code-index", op: "callers", ok: true},
		{name: "Bash", cmd: "echo hi\ncd /r\nsession-index commands foo\nls", plugin: "session-index", op: "commands", ok: true},
		{name: "Bash", cmd: "grep code-index README.md"},
		{name: "Bash", cmd: "session-index"},
	}
	for _, c := range cases {
		name, in := c.name, []byte(nil)
		if c.cmd != "" {
			name, in = bash(c.cmd)
		}
		got, ok := ParseIndexCall(name, in)
		if ok != c.ok || (ok && (got.Plugin != c.plugin || got.Op != c.op || got.TestBuild != c.test)) {
			t.Errorf("%s %q: got %+v ok=%v, want %s/%s test=%v ok=%v", c.name, c.cmd, got, ok, c.plugin, c.op, c.test, c.ok)
		}
	}
}

// hCall is an assistant line in hour h of 2026-01-01.
func hCall(n, h int, msg string, uses ...string) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":"h%d","sessionId":"%s","timestamp":"2026-01-01T%02d:00:%02dZ","message":{"role":"assistant","id":%q,"model":"claude-opus-4-8","usage":{"input_tokens":3,"output_tokens":9},"content":[%s]}}`,
		n, sid, h, n, msg, strings.Join(uses, ",")) + "\n"
}

// historyFixture: calls of the indexes in hours 00 and 01 (r = result bytes).
//
//	h00  mcp code-index search r100, plugin-form code-index search r50, Bash session-index search r30, mcp session-index show r40
//	h01  Bash cd && code-index callers r20, code-index status r5 (housekeeping), /private/tmp code-index search r9 (test build),
//	     ./session-index search r9 (test build), $B search r7 (not an index call), mcp specs-index coverage r60
//	h02  mcp code-index search without a result (left out)
func historyFixture() string {
	bash := func(id, cmd string) string {
		in, _ := json.Marshal(map[string]string{"command": cmd})
		return tcUse(id, "Bash", string(in))
	}
	var b strings.Builder
	n := 0
	add := func(h int, use string, id string, res int) {
		n++
		b.WriteString(hCall(n, h, fmt.Sprintf("msg_%d", n), use))
		if res > 0 {
			b.WriteString(tcResult(sid, 100+n, id, res))
		}
	}
	add(0, tcUse("a1", "mcp__code-index__search", `{"query":"x"}`), "a1", 100)
	add(0, tcUse("a2", "mcp__plugin_code-index_code-index__search", `{"query":"y"}`), "a2", 50)
	add(0, bash("a3", "session-index search x"), "a3", 30)
	add(0, tcUse("a4", "mcp__session-index__show", `{"key":"k"}`), "a4", 40)
	add(1, bash("b1", "cd x && code-index callers Foo | head"), "b1", 20)
	add(1, bash("b2", "code-index status"), "b2", 5)
	add(1, bash("b3", "/private/tmp/b/code-index search x"), "b3", 9)
	add(1, bash("b4", "./session-index search x"), "b4", 9)
	add(1, bash("b5", "$B search x"), "b5", 7)
	add(1, tcUse("b6", "mcp__specs-index__coverage", `{}`), "b6", 60)
	add(2, tcUse("c1", "mcp__code-index__search", `{"query":"z"}`), "c1", 0)
	return b.String()
}

// Baseline per call (rule 1): GrepBytes 2298 + ReadCap 3513 * 1 file = 5811 bytes, 2 calls; show and chunks 0 and 0.
const historyWant = `{"rule":1,"params":{"grep_bytes":2298,"read_cap":3513,"read_files":1},"skipped_test_builds":2,"rows":[` +
	`{"hour":"2026-01-01T00","plugin":"code-index","op":"search","calls":2,"zero":0,"out_b":150,"base_b":11622,"base_c":4},` +
	`{"hour":"2026-01-01T00","plugin":"session-index","op":"search","calls":1,"zero":0,"out_b":30,"base_b":5811,"base_c":2},` +
	`{"hour":"2026-01-01T00","plugin":"session-index","op":"show","calls":1,"zero":0,"out_b":40,"base_b":0,"base_c":0},` +
	`{"hour":"2026-01-01T01","plugin":"code-index","op":"callers","calls":1,"zero":0,"out_b":20,"base_b":5811,"base_c":2},` +
	`{"hour":"2026-01-01T01","plugin":"specs-index","op":"coverage","calls":1,"zero":0,"out_b":60,"base_b":5811,"base_c":2}]}`

func TestToolUseHistory(t *testing.T) {
	st, root := setup(t)
	ctx := context.Background()
	writeSession(t, root, sid, historyFixture(), false)
	sweep(t, st, root)
	if _, err := EnrichToolCalls(ctx, st); err != nil {
		t.Fatal(err)
	}
	b := ReadToolUse(ctx, st.DB())
	if b == nil || b.History == nil {
		t.Fatal("no history")
	}
	got, _ := json.Marshal(b.History)
	if string(got) != historyWant {
		t.Fatalf("got\n%s\nwant\n%s", got, historyWant)
	}
	// Two reads are byte-identical, and so is a recompute.
	again, _ := json.Marshal(ReadToolUse(ctx, st.DB()).History)
	if string(again) != string(got) {
		t.Fatal("two reads differ")
	}
	if _, err := st.DB().Exec(`DELETE FROM meta WHERE key LIKE 'tool_use_through%'`); err != nil {
		t.Fatal(err)
	}
	if err := RefreshToolUse(ctx, st.DB()); err != nil {
		t.Fatal(err)
	}
	if third, _ := json.Marshal(ReadToolUse(ctx, st.DB()).History); string(third) != string(got) {
		t.Fatal("a recompute differs")
	}
}

// A block cached before history existed is refreshed once by the next pass,
// though no record is new, and not again after that.
func TestToolUseHistoryRefreshesAnOldCachedBlock(t *testing.T) {
	st, root := setup(t)
	ctx := context.Background()
	writeSession(t, root, sid, historyFixture(), false)
	sweep(t, st, root)
	if _, err := EnrichToolCalls(ctx, st); err != nil {
		t.Fatal(err)
	}
	db := st.DB()
	// Rewrite the cache as the previous version left it: no history, the old through key at the newest record.
	b := ReadToolUse(ctx, db)
	b.History = nil
	old, _ := json.Marshal(b)
	var top string
	db.QueryRow(`SELECT max(id) FROM records`).Scan(&top)
	db.Exec(`DELETE FROM meta WHERE key LIKE 'tool_use_through%'`)
	db.Exec(`INSERT OR REPLACE INTO meta(key,value) VALUES('tool_use_v1',?),('tool_use_through_v1',?)`, string(old), top)
	if ReadToolUse(ctx, db).History != nil {
		t.Fatal("setup: the old block has history")
	}
	if n, err := EnrichToolCalls(ctx, st); err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	h := ReadToolUse(ctx, db).History
	if h == nil || len(h.Rows) != 5 {
		t.Fatalf("not refreshed: %+v", h)
	}
	// Refreshed once: a marker of the old block gives way, and a second pass leaves the cache alone.
	if count(t, st, `SELECT count(*) FROM meta WHERE key='tool_use_through_v1'`) != 0 {
		t.Fatal("old through key kept")
	}
	db.Exec(`UPDATE meta SET value='{"since":"x"}' WHERE key='tool_use_v1'`)
	if _, err := EnrichToolCalls(ctx, st); err != nil {
		t.Fatal(err)
	}
	var v string
	db.QueryRow(`SELECT value FROM meta WHERE key='tool_use_v1'`).Scan(&v)
	if v != `{"since":"x"}` {
		t.Fatal("a second pass recomputed")
	}
}

func TestToolUseHistoryOmittedWithoutIndexCalls(t *testing.T) {
	st, root := setup(t)
	ctx := context.Background()
	writeSession(t, root, sid, tcFixture(sid), false)
	sweep(t, st, root)
	EnrichToolCalls(ctx, st)
	// tcFixture holds one index call (session-index search, result 50): history is a single row.
	h := ReadToolUse(ctx, st.DB()).History
	if h == nil || len(h.Rows) != 1 {
		t.Fatalf("%+v", h)
	}
	st2, root2 := setup(t)
	writeSession(t, root2, sid, tcCall(sid, 1, "msg_1", tcUse("t1", "Read", `{"file_path":"/a"}`))+tcResult(sid, 2, "t1", 5), false)
	sweep(t, st2, root2)
	EnrichToolCalls(ctx, st2)
	if b := ReadToolUse(ctx, st2.DB()); b == nil || b.History != nil {
		t.Fatalf("%+v", b)
	}
	if raw, _ := json.Marshal(ReadToolUse(ctx, st2.DB())); strings.Contains(string(raw), "history") {
		t.Fatal("history key present")
	}
}
