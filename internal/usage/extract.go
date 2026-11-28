// Package usage derives per-API-response token usage from transcript lines,
// prices it at list rates and aggregates it for reports and the dashboard.
package usage

import (
	"encoding/json"
	"strings"
)

// Parts of one API response. Claude Code reports the attempt that produced the
// message at the top level of message.usage; usage.iterations lists every
// attempt, including advisor calls and attempts a fallback model replaced.
const (
	PartMain     = "main"     // the model that produced the message
	PartAdvisor  = "advisor"  // advisor model calls made inside the response
	PartDeclined = "declined" // an attempt a fallback model replaced
)

// Row is the usage of one part of one API response.
type Row struct {
	MessageID, Part, Model                   string
	TS, AgentType, Skill, Effort, Speed, Geo string
	Forked                                   bool
	Input, Output, CacheRead                 int64
	CacheWrite5m, CacheWrite1h               int64
	Thinking, WebSearch, WebFetch            int64
}

type rawTokens struct {
	Input         int64 `json:"input_tokens"`
	Output        int64 `json:"output_tokens"`
	CacheRead     int64 `json:"cache_read_input_tokens"`
	CacheCreation int64 `json:"cache_creation_input_tokens"`
	Split         struct {
		H1 int64 `json:"ephemeral_1h_input_tokens"`
		M5 int64 `json:"ephemeral_5m_input_tokens"`
	} `json:"cache_creation"`
}

// add accumulates t into r. A write without a 5m/1h split counts as 5m.
func (t rawTokens) add(r *Row) {
	r.Input += t.Input
	r.Output += t.Output
	r.CacheRead += t.CacheRead
	total := max(t.CacheCreation, t.Split.H1+t.Split.M5)
	h1 := min(t.Split.H1, total)
	r.CacheWrite1h += h1
	r.CacheWrite5m += total - h1
}

type rawLine struct {
	Type       string          `json:"type"`
	UUID       string          `json:"uuid"`
	Timestamp  string          `json:"timestamp"`
	Effort     json.RawMessage `json:"effort"`
	TurnEffort json.RawMessage `json:"perTurnEffort"`
	Agent      json.RawMessage `json:"attributionAgent"`
	Skill      json.RawMessage `json:"attributionSkill"`
	ForkedFrom json.RawMessage `json:"forkedFrom"`
	Message    json.RawMessage `json:"message"`
}

type rawMessage struct {
	ID    string          `json:"id"`
	Model string          `json:"model"`
	Usage json.RawMessage `json:"usage"`
}

type rawUsage struct {
	rawTokens
	Details struct {
		Thinking int64 `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
	Tools struct {
		Search int64 `json:"web_search_requests"`
		Fetch  int64 `json:"web_fetch_requests"`
	} `json:"server_tool_use"`
	Speed      string `json:"speed"`
	Geo        string `json:"inference_geo"`
	Iterations []struct {
		rawTokens
		Type  string `json:"type"`
		Model string `json:"model"`
	} `json:"iterations"`
}

func str(b json.RawMessage) string {
	var s string
	if len(b) > 0 && b[0] == '"' {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

// Extract returns the usage rows of one transcript line: none unless it is an
// assistant line with message.usage from a real model. Claude Code writes one
// line per content block and repeats the usage on each, so rows of the same
// MessageID and Part describe the same API response and must be stored once.
func Extract(line []byte) []Row {
	if !strings.Contains(string(line), `"usage"`) {
		return nil
	}
	var l rawLine
	_ = json.Unmarshal(line, &l) // type errors still fill what decoded
	if l.Type != "assistant" || len(l.Message) == 0 || l.Message[0] != '{' {
		return nil
	}
	var m rawMessage
	_ = json.Unmarshal(l.Message, &m)
	if len(m.Usage) == 0 || m.Usage[0] != '{' || m.Model == "" || m.Model == "<synthetic>" {
		return nil
	}
	var u rawUsage
	_ = json.Unmarshal(m.Usage, &u)
	id := m.ID
	if id == "" {
		id = l.UUID
	}
	if id == "" {
		return nil
	}
	base := Row{
		MessageID: id, TS: l.Timestamp, AgentType: str(l.Agent), Skill: str(l.Skill),
		Effort: str(l.TurnEffort), Speed: u.Speed, Geo: u.Geo,
		Forked: len(l.ForkedFrom) > 0 && string(l.ForkedFrom) != "null",
	}
	if base.Effort == "" {
		base.Effort = str(l.Effort)
	}
	main := base
	main.Part, main.Model = PartMain, m.Model
	var extra []Row
	hasMain := false
	for _, it := range u.Iterations {
		part, model := PartMain, m.Model
		switch {
		case it.Type == "advisor_message":
			part, model = PartAdvisor, it.Model
		case it.Type == "message" && it.Model != "" && it.Model != m.Model:
			part, model = PartDeclined, it.Model
		}
		if part == PartMain {
			it.add(&main)
			hasMain = true
			continue
		}
		if model == "" {
			model = m.Model
		}
		found := false
		for i := range extra {
			if extra[i].Part == part && extra[i].Model == model {
				it.add(&extra[i])
				found = true
			}
		}
		if !found {
			r := base
			r.Part, r.Model = part, model
			it.add(&r)
			extra = append(extra, r)
		}
	}
	if !hasMain {
		u.rawTokens.add(&main)
	}
	main.Thinking = u.Details.Thinking
	main.WebSearch, main.WebFetch = u.Tools.Search, u.Tools.Fetch
	// One row per part: several advisor models in one response are rare, and
	// the key is (message, part), so the largest one keeps the model name.
	rows := []Row{main}
	for _, part := range []string{PartAdvisor, PartDeclined} {
		var agg *Row
		for i := range extra {
			e := &extra[i]
			if e.Part != part {
				continue
			}
			if agg == nil {
				c := *e
				agg = &c
				continue
			}
			if e.Output > agg.Output {
				agg.Model = e.Model
			}
			agg.Input += e.Input
			agg.Output += e.Output
			agg.CacheRead += e.CacheRead
			agg.CacheWrite5m += e.CacheWrite5m
			agg.CacheWrite1h += e.CacheWrite1h
		}
		if agg != nil {
			rows = append(rows, *agg)
		}
	}
	return rows
}
