package usage

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Filter narrows Load. Zero fields match everything; string fields other than
// Session are case-insensitive substrings.
type Filter struct {
	Since, Until                                  time.Time
	Project, Model, Kind, Session, Profile, Agent string
}

// Rec is one usage row with its session context and list-price cost.
type Rec struct {
	Row
	SessionID, Kind, AgentID, Profile, Project, Title string
	Time                                              time.Time // local; zero when the line had no timestamp
	Cost                                              float64
	Priced                                            bool
}

// Load reads the usage rows matching f, oldest first.
func Load(ctx context.Context, db *sql.DB, f Filter) ([]Rec, error) {
	q := `SELECT u.message_id, u.part, u.session_id, COALESCE(u.ts,''), COALESCE(u.model,''), COALESCE(u.agent_type,''),
		COALESCE(u.skill,''), COALESCE(u.effort,''), COALESCE(u.speed,''), COALESCE(u.geo,''),
		u.input_tokens, u.output_tokens, u.cache_read_tokens, u.cache_write_5m_tokens, u.cache_write_1h_tokens,
		u.thinking_tokens, u.web_search, u.web_fetch,
		COALESCE(f.kind,''), COALESCE(f.agent_id,''), COALESCE(f.profile, s.profile, ''), COALESCE(s.project,''),
		COALESCE(NULLIF(s.custom_title,''), s.title, '')
		FROM usage u LEFT JOIN files f ON f.id=u.file_id LEFT JOIN sessions s ON s.session_id=u.session_id`
	var where []string
	var args []any
	add := func(cond string, v any) { where = append(where, cond); args = append(args, v) }
	if !f.Since.IsZero() {
		add(`u.ts >= ?`, f.Since.UTC().Format("2006-01-02T15:04:05"))
	}
	if !f.Until.IsZero() {
		add(`u.ts < ?`, f.Until.UTC().Format("2006-01-02T15:04:05"))
	}
	if f.Session != "" {
		add(`u.session_id LIKE ?`, f.Session+"%")
	}
	like := func(col, v string) {
		if v != "" {
			add(`instr(lower(`+col+`), ?) > 0`, strings.ToLower(v))
		}
	}
	like(`COALESCE(s.project,'')`, f.Project)
	like(`COALESCE(u.model,'')`, f.Model)
	like(`COALESCE(f.profile, s.profile, '')`, f.Profile)
	if f.Kind != "" {
		add(`f.kind = ?`, f.Kind)
	}
	if f.Agent != "" {
		if strings.EqualFold(f.Agent, "main") {
			where = append(where, `COALESCE(u.agent_type,'') = ''`)
		} else {
			like(`COALESCE(u.agent_type,'')`, f.Agent)
		}
	}
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}
	q += ` ORDER BY u.ts, u.message_id, u.part`
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rec
	for rows.Next() {
		var r Rec
		if err := rows.Scan(&r.MessageID, &r.Part, &r.SessionID, &r.TS, &r.Model, &r.AgentType, &r.Skill, &r.Effort, &r.Speed, &r.Geo,
			&r.Input, &r.Output, &r.CacheRead, &r.CacheWrite5m, &r.CacheWrite1h, &r.Thinking, &r.WebSearch, &r.WebFetch,
			&r.Kind, &r.AgentID, &r.Profile, &r.Project, &r.Title); err != nil {
			return nil, err
		}
		if t, err := time.Parse(time.RFC3339Nano, r.TS); err == nil {
			r.Time = t.Local()
		}
		r.Cost, r.Priced = Cost(r.Row)
		out = append(out, r)
	}
	return out, rows.Err()
}

// Dims are the names Aggregate groups by.
var Dims = []string{"day", "week", "month", "model", "family", "session", "project", "kind", "agent", "agent_id", "skill", "effort", "profile", "part"}

// Totals sums usage. Requests counts API responses (main parts only).
type Totals struct {
	Requests       int64   `json:"requests"`
	Sessions       int     `json:"sessions"`
	Input          int64   `json:"input_tokens"`
	Output         int64   `json:"output_tokens"`
	CacheRead      int64   `json:"cache_read_tokens"`
	CacheWrite5m   int64   `json:"cache_write_5m_tokens"`
	CacheWrite1h   int64   `json:"cache_write_1h_tokens"`
	Thinking       int64   `json:"thinking_tokens"`
	WebSearch      int64   `json:"web_search_requests"`
	Cost           float64 `json:"cost_usd"`
	UnpricedTokens int64   `json:"unpriced_tokens"`
	// CacheHitRate is cache reads over all prompt tokens (reads, writes and
	// uncached input): the share of the prompt served from cache.
	CacheHitRate     float64 `json:"cache_hit_rate"`
	CostPerRequest   float64 `json:"cost_per_request_usd"`
	OutputPerRequest float64 `json:"output_per_request"`

	sessions map[string]struct{}
}

// Group is the totals of one key. Label is set for session keys (the title).
type Group struct {
	Key   string `json:"key"`
	Label string `json:"label,omitempty"`
	Totals
}

func (t *Totals) add(r Rec) {
	if r.Part == PartMain {
		t.Requests++
	}
	t.Input += r.Input
	t.Output += r.Output
	t.CacheRead += r.CacheRead
	t.CacheWrite5m += r.CacheWrite5m
	t.CacheWrite1h += r.CacheWrite1h
	t.Thinking += r.Thinking
	t.WebSearch += r.WebSearch
	t.Cost += r.Cost
	if !r.Priced {
		t.UnpricedTokens += r.Input + r.Output + r.CacheRead + r.CacheWrite5m + r.CacheWrite1h
	}
	if t.sessions == nil {
		t.sessions = map[string]struct{}{}
	}
	t.sessions[r.SessionID] = struct{}{}
}

func (t *Totals) finish() {
	t.Sessions = len(t.sessions)
	if p := t.Input + t.CacheRead + t.CacheWrite5m + t.CacheWrite1h; p > 0 {
		t.CacheHitRate = float64(t.CacheRead) / float64(p)
	}
	if t.Requests > 0 {
		t.CostPerRequest = t.Cost / float64(t.Requests)
		t.OutputPerRequest = float64(t.Output) / float64(t.Requests)
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// KeyOf is r's value for dimension dim; ok is false for an unknown dimension.
func KeyOf(r Rec, dim string) (key string, ok bool) {
	day := func(layout string) string {
		if r.Time.IsZero() {
			return "-"
		}
		return r.Time.Format(layout)
	}
	switch dim {
	case "day":
		return day("2006-01-02"), true
	case "month":
		return day("2006-01"), true
	case "week":
		if r.Time.IsZero() {
			return "-", true
		}
		t := r.Time
		return t.AddDate(0, 0, -((int(t.Weekday()) + 6) % 7)).Format("2006-01-02"), true
	case "model":
		return orDash(r.Model), true
	case "family":
		return Family(r.Model), true
	case "session":
		return r.SessionID, true
	case "project":
		return orDash(r.Project), true
	case "kind":
		return orDash(r.Kind), true
	case "agent":
		if r.AgentType == "" {
			return "main", true
		}
		return r.AgentType, true
	case "agent_id":
		return orDash(r.AgentID), true
	case "skill":
		return orDash(r.Skill), true
	case "effort":
		return orDash(r.Effort), true
	case "profile":
		return orDash(r.Profile), true
	case "part":
		return r.Part, true
	}
	return "", false
}

// Aggregate groups recs by dims (keys joined with " | ") and returns the
// groups and the grand total. Time dimensions sort ascending; others by cost,
// then tokens, descending.
func Aggregate(recs []Rec, dims []string) ([]Group, Totals, error) {
	for _, d := range dims {
		if _, ok := KeyOf(Rec{}, d); !ok {
			return nil, Totals{}, fmt.Errorf("unknown dimension %q (want %s)", d, strings.Join(Dims, ", "))
		}
	}
	var total Totals
	idx := map[string]*Group{}
	var order []*Group
	parts := make([]string, len(dims))
	for _, r := range recs {
		total.add(r)
		if len(dims) == 0 {
			continue
		}
		for i, d := range dims {
			parts[i], _ = KeyOf(r, d)
		}
		k := strings.Join(parts, " | ")
		g := idx[k]
		if g == nil {
			g = &Group{Key: k}
			if len(dims) == 1 && dims[0] == "session" {
				g.Label = r.Title
			}
			idx[k] = g
			order = append(order, g)
		}
		g.add(r)
	}
	total.finish()
	groups := make([]Group, len(order))
	for i, g := range order {
		g.finish()
		groups[i] = *g
	}
	byTime := len(dims) > 0 && (dims[0] == "day" || dims[0] == "week" || dims[0] == "month")
	sort.SliceStable(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if byTime {
			return a.Key < b.Key
		}
		if a.Cost != b.Cost {
			return a.Cost > b.Cost
		}
		at, bt := a.Input+a.Output+a.CacheRead, b.Input+b.Output+b.CacheRead
		if at != bt {
			return at > bt
		}
		return a.Key < b.Key
	})
	return groups, total, nil
}
