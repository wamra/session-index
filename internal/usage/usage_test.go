package usage

import (
	"math"
	"testing"
)

const advisorLine = `{"type":"assistant","uuid":"a2","timestamp":"2026-03-01T10:00:00Z","perTurnEffort":"high","effort":"medium","attributionAgent":"Explore","attributionSkill":"dataviz",
"message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":3,"cache_creation_input_tokens":15,"cache_read_input_tokens":100,"output_tokens":50,
"output_tokens_details":{"thinking_tokens":12},"server_tool_use":{"web_search_requests":2,"web_fetch_requests":1},"cache_creation":{"ephemeral_1h_input_tokens":0,"ephemeral_5m_input_tokens":10},
"inference_geo":"global","speed":"standard","iterations":[
{"input_tokens":2,"output_tokens":20,"cache_read_input_tokens":60,"cache_creation_input_tokens":10,"cache_creation":{"ephemeral_5m_input_tokens":10,"ephemeral_1h_input_tokens":0},"type":"message"},
{"input_tokens":1000,"output_tokens":300,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"type":"advisor_message","model":"claude-fable-5-2"},
{"input_tokens":1,"output_tokens":30,"cache_read_input_tokens":40,"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":5},"type":"message"}]}}}`

func TestExtractSplitsAdvisorFromMain(t *testing.T) {
	rows := Extract([]byte(advisorLine))
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	m, a := rows[0], rows[1]
	want := Row{MessageID: "msg_1", Part: PartMain, Model: "claude-opus-5-5", TS: "2026-03-01T10:00:00Z", AgentType: "Explore", Skill: "dataviz",
		Effort: "high", Speed: "standard", Geo: "global", Input: 3, Output: 50, CacheRead: 100, CacheWrite5m: 10, CacheWrite1h: 5,
		Thinking: 12, WebSearch: 2, WebFetch: 1}
	if m != want {
		t.Fatalf("main\n got %+v\nwant %+v", m, want)
	}
	if a.Part != PartAdvisor || a.Model != "claude-fable-5-2" || a.Input != 1000 || a.Output != 300 || a.MessageID != "msg_1" || a.WebSearch != 0 {
		t.Fatalf("advisor %+v", a)
	}
}

func TestExtractFallbackKeepsDeclinedAttempt(t *testing.T) {
	line := `{"type":"assistant","uuid":"a3","forkedFrom":{"sessionId":"x"},"message":{"id":"msg_2","model":"claude-opus-4-8","usage":{"input_tokens":2,"cache_creation_input_tokens":0,"cache_read_input_tokens":110,"output_tokens":18,
"cache_creation":{"ephemeral_1h_input_tokens":28,"ephemeral_5m_input_tokens":0},"iterations":[
{"input_tokens":2,"output_tokens":7,"cache_read_input_tokens":112,"cache_creation_input_tokens":28,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":28},"type":"message","model":"claude-fable-5"},
{"input_tokens":2,"output_tokens":18,"cache_read_input_tokens":110,"cache_creation_input_tokens":0,"type":"fallback_message","model":"claude-opus-4-8"}]}}}`
	rows := Extract([]byte(line))
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	m, d := rows[0], rows[1]
	if m.Part != PartMain || m.Model != "claude-opus-4-8" || m.Output != 18 || m.CacheRead != 110 || m.CacheWrite1h != 0 || !m.Forked {
		t.Fatalf("main %+v", m)
	}
	if d.Part != PartDeclined || d.Model != "claude-fable-5" || d.Output != 7 || d.CacheWrite1h != 28 {
		t.Fatalf("declined %+v", d)
	}
}

func TestExtractWithoutIterations(t *testing.T) {
	// No iterations and no 5m/1h split: the write counts as a 5-minute write.
	rows := Extract([]byte(`{"type":"assistant","uuid":"a4","message":{"model":"qwen3:30b","usage":{"input_tokens":10,"output_tokens":20,"cache_creation_input_tokens":7}}}`))
	if len(rows) != 1 || rows[0].MessageID != "a4" || rows[0].Input != 10 || rows[0].Output != 20 || rows[0].CacheWrite5m != 7 || rows[0].CacheWrite1h != 0 {
		t.Fatalf("%+v", rows)
	}
	for name, line := range map[string]string{
		"synthetic": `{"type":"assistant","uuid":"a5","message":{"id":"m","model":"<synthetic>","usage":{"input_tokens":0,"output_tokens":0}}}`,
		"user":      `{"type":"user","uuid":"u1","message":{"id":"m","model":"claude-opus-5-5","usage":{"input_tokens":1,"output_tokens":1}}}`,
		"no usage":  `{"type":"assistant","uuid":"a6","message":{"id":"m","model":"claude-opus-5-5","content":"the word \"usage\" in text"}}`,
		"not json":  `{"type":"assistant","usage"`,
	} {
		if rows := Extract([]byte(line)); rows != nil {
			t.Errorf("%s: want no rows, got %+v", name, rows)
		}
	}
}

func TestNormalizeAndFamily(t *testing.T) {
	for in, want := range map[string]string{
		"claude-haiku-4-5-20251001":                    "claude-haiku-4-5",
		"us.anthropic.claude-sonnet-4-5-20250929-v1:0": "claude-sonnet-4-5",
		"anthropic.claude-opus-5-5":                    "claude-opus-5-5",
		"claude-fable-5-2[1m]":                         "claude-fable-5-2",
		"claude-opus-4-8":                              "claude-opus-4-8",
		"qwen3-coder:30b":                              "qwen3-coder:30b",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"claude-mythos-5-2": "Fable", "claude-opus-4-8": "Opus", "claude-sonnet-5": "Sonnet",
		"claude-haiku-5-5": "Haiku", "gpt-oss:120b": "Local", "claude-instant-9": "Other"} {
		if got := Family(in); got != want {
			t.Errorf("Family(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCost(t *testing.T) {
	near := func(name string, r Row, want float64, wantPriced bool) {
		t.Helper()
		got, priced := Cost(r)
		if math.Abs(got-want) > 1e-9 || priced != wantPriced {
			t.Errorf("%s: got %v priced=%v, want %v priced=%v", name, got, priced, want, wantPriced)
		}
	}
	m := int64(1_000_000)
	// Every token type at its own list rate (Claude Opus 5.5: 4 / 5 / 8 / 0.20 / 20).
	near("opus 5.5", Row{Model: "claude-opus-5-5", Input: m, CacheWrite5m: m, CacheWrite1h: m, CacheRead: m, Output: m}, 4+5+8+0.20+20, true)
	// Cache reads are not a fixed multiple of input: Sonnet 5 reads at 0.20, Sonnet 5.5 at 0.10, Fable 5 at 1.
	near("sonnet 5 read", Row{Model: "claude-sonnet-5", CacheRead: m}, 0.20, true)
	near("sonnet 5.5 read", Row{Model: "claude-sonnet-5-5", CacheRead: m}, 0.10, true)
	near("fable 5 read", Row{Model: "claude-fable-5", CacheRead: m}, 1, true)
	near("dated id", Row{Model: "claude-haiku-4-5-20251001", Output: m}, 5, true)
	// Claude Haiku 5.5 switches to the long-prompt prices above 100,000 prompt tokens.
	near("haiku 5.5 short", Row{Model: "claude-haiku-5-5", Input: 100_000, Output: m}, 0.01+0.50, true)
	near("haiku 5.5 long", Row{Model: "claude-haiku-5-5", Input: 1, CacheRead: 100_000, Output: m}, 0.50/1e6+0.05*0.1+2.50, true)
	near("fast", Row{Model: "claude-opus-5-5", Speed: "fast", Input: m, Output: m}, 8+40, true)
	near("fast ignored where not offered", Row{Model: "claude-sonnet-5-5", Speed: "fast", Output: m}, 10, true)
	near("us geo", Row{Model: "claude-opus-5-5", Geo: "us", Output: m}, 22, true)
	near("web search", Row{Model: "claude-opus-5-5", WebSearch: 3}, 0.03, true)
	near("local model", Row{Model: "qwen3-coder:30b", Input: m, Output: m}, 0, true)
	near("unknown claude", Row{Model: "claude-nova-9", Input: m, Output: m}, 0, false)
}

func TestAggregate(t *testing.T) {
	recs := []Rec{
		{Row: Row{MessageID: "1", Part: PartMain, Model: "claude-opus-5-5", Input: 10, CacheRead: 80, CacheWrite5m: 10, Output: 5}, SessionID: "s1", Cost: 2, Priced: true},
		{Row: Row{MessageID: "1", Part: PartAdvisor, Model: "claude-fable-5-2", Input: 100, Output: 50}, SessionID: "s1", Cost: 3, Priced: true},
		{Row: Row{MessageID: "2", Part: PartMain, Model: "claude-opus-5-5", AgentType: "Explore", Output: 7}, SessionID: "s2", Cost: 1, Priced: true},
		{Row: Row{MessageID: "3", Part: PartMain, Model: "claude-nova-9", Output: 9}, SessionID: "s2"},
	}
	groups, total, err := Aggregate(recs, []string{"agent", "model"})
	if err != nil {
		t.Fatal(err)
	}
	if total.Requests != 3 || total.Sessions != 2 || total.Cost != 6 || total.UnpricedTokens != 9 || total.Output != 71 {
		t.Fatalf("total %+v", total)
	}
	if len(groups) != 4 || groups[0].Key != "main | claude-fable-5-2" || groups[0].Requests != 0 ||
		groups[1].Key != "main | claude-opus-5-5" || groups[1].Requests != 1 || groups[1].CacheHitRate != 0.8 ||
		groups[2].Key != "Explore | claude-opus-5-5" {
		t.Fatalf("groups %+v", groups)
	}
	if _, _, err := Aggregate(recs, []string{"nope"}); err == nil {
		t.Fatal("unknown dimension accepted")
	}
}
