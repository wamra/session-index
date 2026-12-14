package usage

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/matrixtest"
)

// The records of the aggregate matrix. 2026-03-02 is a Monday, 2026-03-04
// the Wednesday of the same week, 2026-04-07 a Tuesday (its week starts on
// Monday 2026-04-06); the last record has no timestamp.
func aggregateRecs() []Rec {
	return []Rec{
		{Row: Row{MessageID: "m1", Part: PartMain, Model: "claude-opus-5-5", Effort: "high", Input: 100, Output: 10},
			SessionID: "s1", Title: "First", Project: "/w/alpha", Kind: "main", Profile: "mac", Time: localTime(2026, 3, 2, 10), Cost: 3, Priced: true},
		{Row: Row{MessageID: "m1", Part: PartAdvisor, Model: "claude-fable-5-2", Effort: "high", Input: 50, Output: 5},
			SessionID: "s1", Title: "First", Project: "/w/alpha", Kind: "main", Profile: "mac", Time: localTime(2026, 3, 4, 23), Cost: 5, Priced: true},
		{Row: Row{MessageID: "m2", Part: PartMain, Model: "claude-haiku-4-5", AgentType: "Explore", Skill: "dataviz", Input: 10, Output: 1},
			SessionID: "s2", Title: "Second", Project: "/w/beta", Kind: "subagent", AgentID: "ag1", Profile: "mbp", Time: localTime(2026, 4, 7, 0), Cost: 1, Priced: true},
		{Row: Row{MessageID: "m3", Part: PartMain, Model: "qwen3:30b", Input: 7, Output: 3},
			SessionID: "s2", Title: "Second", Priced: true},
	}
}

// wantGroup is the part of a group the oracle states.
type wantGroup struct {
	key      string
	requests int64
	cost     float64
}

// aggregateMany is the expected grouping of all four records by each
// dimension, in the documented order: time dimensions ascending, the others
// by cost, descending. A missing value shows as "-", a main-session request
// as agent "main", and an advisor part is not a request.
var aggregateMany = map[string][]wantGroup{
	"day":      {{"-", 1, 0}, {"2026-03-02", 1, 3}, {"2026-03-04", 0, 5}, {"2026-04-07", 1, 1}},
	"week":     {{"-", 1, 0}, {"2026-03-02", 1, 8}, {"2026-04-06", 1, 1}},
	"month":    {{"-", 1, 0}, {"2026-03", 1, 8}, {"2026-04", 1, 1}},
	"model":    {{"claude-fable-5-2", 0, 5}, {"claude-opus-5-5", 1, 3}, {"claude-haiku-4-5", 1, 1}, {"qwen3:30b", 1, 0}},
	"family":   {{"Fable", 0, 5}, {"Opus", 1, 3}, {"Haiku", 1, 1}, {"Local", 1, 0}},
	"session":  {{"s1", 1, 8}, {"s2", 2, 1}},
	"project":  {{"/w/alpha", 1, 8}, {"/w/beta", 1, 1}, {"-", 1, 0}},
	"kind":     {{"main", 1, 8}, {"subagent", 1, 1}, {"-", 1, 0}},
	"agent":    {{"main", 2, 8}, {"Explore", 1, 1}},
	"agent_id": {{"-", 2, 8}, {"ag1", 1, 1}},
	"skill":    {{"-", 2, 8}, {"dataviz", 1, 1}},
	"effort":   {{"high", 1, 8}, {"-", 2, 1}},
	"profile":  {{"mac", 1, 8}, {"mbp", 1, 1}, {"-", 1, 0}},
	"part":     {{"advisor", 0, 5}, {"main", 3, 4}},
}

// aggregateOne is the key of the first record alone, by dimension.
var aggregateOne = map[string]string{
	"day": "2026-03-02", "week": "2026-03-02", "month": "2026-03", "model": "claude-opus-5-5", "family": "Opus",
	"session": "s1", "project": "/w/alpha", "kind": "main", "agent": "main", "agent_id": "-", "skill": "-",
	"effort": "high", "profile": "mac", "part": "main",
}

// Every dimension the report documents, over no, one and several records.
// Full factorial: 14 x 3 is small.
var aggregateMatrix = matrixtest.Matrix{
	Name: "usage aggregate",
	Dims: []matrixtest.Dim{
		{Name: "by", Levels: []string{"day", "week", "month", "model", "family", "session", "project", "kind", "agent", "agent_id", "skill", "effort", "profile", "part"}},
		{Name: "records", Levels: []string{"none", "one", "many"}},
	},
	Strategy: matrixtest.Full,
}

func TestAggregateMatrix(t *testing.T) {
	matrixtest.Run(t, aggregateMatrix, func(t *testing.T, c matrixtest.Combo) {
		by := c.Get("by")
		all := aggregateRecs()
		var recs []Rec
		var want []wantGroup
		wantTotal := Totals{}
		switch c.Get("records") {
		case "one":
			recs = all[:1]
			want = []wantGroup{{aggregateOne[by], 1, 3}}
			wantTotal = Totals{Requests: 1, Sessions: 1, Input: 100, Output: 10, Cost: 3, CostPerRequest: 3, OutputPerRequest: 10}
		case "many":
			recs = all
			want = aggregateMany[by]
			wantTotal = Totals{Requests: 3, Sessions: 2, Input: 167, Output: 19, Cost: 9, CostPerRequest: 3, OutputPerRequest: 19.0 / 3}
		}
		groups, total, err := Aggregate(recs, []string{by})
		if err != nil {
			t.Fatal(err)
		}
		var got []wantGroup
		for _, g := range groups {
			got = append(got, wantGroup{g.Key, g.Requests, g.Cost})
			wantLabel := ""
			if by == "session" {
				wantLabel = map[string]string{"s1": "First", "s2": "Second"}[g.Key]
			}
			if g.Label != wantLabel {
				t.Errorf("group %s has label %q, want %q", g.Key, g.Label, wantLabel)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("groups\n got %v\nwant %v", got, want)
		}
		total.sessions = nil
		if !reflect.DeepEqual(total, wantTotal) {
			t.Errorf("total\n got %+v\nwant %+v", total, wantTotal)
		}
	})
}

func TestAggregateSeveralDimensionsTotalsAndErrors(t *testing.T) {
	recs := aggregateRecs()
	groups, _, err := Aggregate(recs, []string{"agent", "family"})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, g := range groups {
		keys = append(keys, g.Key)
		if g.Label != "" {
			t.Errorf("only a grouping by session alone carries a label: %+v", g)
		}
	}
	if want := []string{"main | Fable", "main | Opus", "Explore | Haiku", "main | Local"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("keys %v, want %v", keys, want)
	}

	// No dimension: only the grand total.
	groups, total, err := Aggregate(recs, nil)
	if err != nil || len(groups) != 0 || total.Requests != 3 {
		t.Errorf("no dimension: %v %v %+v", err, groups, total)
	}

	_, _, err = Aggregate(recs, []string{"model", "colour"})
	if err == nil || !strings.Contains(err.Error(), `unknown dimension "colour"`) || !strings.Contains(err.Error(), strings.Join(Dims, ", ")) {
		t.Errorf("unknown dimension: %v", err)
	}
	if _, ok := KeyOf(recs[0], "colour"); ok {
		t.Error("KeyOf must refuse an unknown dimension")
	}
	for _, d := range Dims {
		if _, ok := KeyOf(recs[0], d); !ok {
			t.Errorf("KeyOf refuses the documented dimension %s", d)
		}
	}

	// Rates: cache reads over the whole prompt; unpriced tokens are counted.
	rated := []Rec{
		{Row: Row{Part: PartMain, Input: 100, CacheRead: 600, CacheWrite5m: 200, CacheWrite1h: 100, Output: 40, Thinking: 9, WebSearch: 2}, SessionID: "a", Cost: 2, Priced: true},
		{Row: Row{Part: PartMain, Model: "claude-nova-9", Input: 1, CacheRead: 2, CacheWrite5m: 3, CacheWrite1h: 4, Output: 20}, SessionID: "a"},
	}
	_, total, _ = Aggregate(rated, nil)
	total.sessions = nil
	want := Totals{Requests: 2, Sessions: 1, Input: 101, Output: 60, CacheRead: 602, CacheWrite5m: 203, CacheWrite1h: 104, Thinking: 9, WebSearch: 2,
		Cost: 2, UnpricedTokens: 30, CacheHitRate: 602.0 / 1010, CostPerRequest: 1, OutputPerRequest: 30}
	if !reflect.DeepEqual(total, want) {
		t.Errorf("total\n got %+v\nwant %+v", total, want)
	}

	// Equal cost: more tokens first, then the key.
	tied := []Rec{
		{Row: Row{Part: PartMain, Model: "b", Input: 1}, SessionID: "a"},
		{Row: Row{Part: PartMain, Model: "c", Input: 5}, SessionID: "a"},
		{Row: Row{Part: PartMain, Model: "a", Input: 1}, SessionID: "a"},
	}
	groups, _, _ = Aggregate(tied, []string{"model"})
	if groups[0].Key != "c" || groups[1].Key != "a" || groups[2].Key != "b" {
		t.Errorf("tie order: %v %v %v", groups[0].Key, groups[1].Key, groups[2].Key)
	}
}

// The archive of the load matrix: two sessions on two profiles, three
// requests.
func givenLoadArchive(t *testing.T) (ids func(Filter) []string) {
	t.Helper()
	db := givenArchive(t)
	givenSession(t, db, "s1-aaaa", "/w/Alpha", "First", "")
	givenSession(t, db, "s2-bbbb", "/w/beta", "generated", "Custom")
	givenFile(t, db, 1, "s1-aaaa", "main", "", "mac")
	givenFile(t, db, 2, "s2-bbbb", "subagent", "ag1", "mbp")
	givenUsage(t, db, Row{MessageID: "m1", Part: PartMain, Model: "claude-opus-5-5", TS: "2026-03-02T10:00:00Z", Input: 1_000_000}, 1, 1, "s1-aaaa")
	givenUsage(t, db, Row{MessageID: "m2", Part: PartMain, Model: "claude-fable-5-2", TS: "2026-03-04T10:00:00Z", Output: 1_000_000}, 2, 1, "s1-aaaa")
	givenUsage(t, db, Row{MessageID: "m3", Part: PartMain, Model: "claude-haiku-4-5", TS: "2026-04-07T10:00:00.5Z", AgentType: "Explore", Skill: "dataviz", Effort: "low",
		Speed: "standard", Geo: "global", Input: 1, Output: 2, CacheRead: 3, CacheWrite5m: 4, CacheWrite1h: 5, Thinking: 6, WebSearch: 7, WebFetch: 8}, 3, 2, "s2-bbbb")
	return func(f Filter) []string {
		got := []string{}
		for _, r := range whenLoaded(t, db, f) {
			got = append(got, r.MessageID)
		}
		return got
	}
}

func utc(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

// loadCases is, per filter field, a filter that matches some rows with the
// rows it must return (oldest first), and a filter that matches none.
// Session matches a prefix of the id; the other text fields match a
// substring, whatever the case; "main" as the agent means no agent.
var loadCases = map[string]struct {
	some Filter
	want []string
	none Filter
}{
	"since":      {Filter{Since: utc(2026, 3, 3)}, []string{"m2", "m3"}, Filter{Since: utc(2027, 1, 1)}},
	"until":      {Filter{Until: utc(2026, 3, 3)}, []string{"m1"}, Filter{Until: utc(2026, 1, 1)}},
	"session":    {Filter{Session: "s1"}, []string{"m1", "m2"}, Filter{Session: "1-aaaa"}},
	"project":    {Filter{Project: "ALPHA"}, []string{"m1", "m2"}, Filter{Project: "gamma"}},
	"model":      {Filter{Model: "Haiku"}, []string{"m3"}, Filter{Model: "sonnet"}},
	"kind":       {Filter{Kind: "subagent"}, []string{"m3"}, Filter{Kind: "workflow"}},
	"profile":    {Filter{Profile: "MBP"}, []string{"m3"}, Filter{Profile: "linux"}},
	"agent":      {Filter{Agent: "expl"}, []string{"m3"}, Filter{Agent: "plan"}},
	"agent-main": {Filter{Agent: "MAIN"}, []string{"m1", "m2"}, Filter{}},
	"all":        {Filter{}, []string{"m1", "m2", "m3"}, Filter{}},
}

// Every filter of the report, matching some rows and matching none.
// Full factorial: 10 x 2 is small.
var loadMatrix = matrixtest.Matrix{
	Name: "usage load filter",
	Dims: []matrixtest.Dim{
		{Name: "filter", Levels: []string{"all", "since", "until", "session", "project", "model", "kind", "profile", "agent", "agent-main"}},
		{Name: "matches", Levels: []string{"some", "none"}},
	},
	Strategy: matrixtest.Full,
	Exclude: []matrixtest.Exclusion{
		{Reason: "an empty filter matches every row, so it cannot match none of a populated archive",
			Match: func(c matrixtest.Combo) bool { return c.Is("filter", "all") && c.Is("matches", "none") }},
		{Reason: "the archive of this matrix always holds main-session requests, which agent \"main\" selects",
			Match: func(c matrixtest.Combo) bool { return c.Is("filter", "agent-main") && c.Is("matches", "none") }},
	},
}

func TestLoadFilterMatrix(t *testing.T) {
	matrixtest.Run(t, loadMatrix, func(t *testing.T, c matrixtest.Combo) {
		ids := givenLoadArchive(t)
		lc := loadCases[c.Get("filter")]
		f, want := lc.some, lc.want
		if c.Is("matches", "none") {
			f, want = lc.none, []string{}
		}
		if got := ids(f); !reflect.DeepEqual(got, want) {
			t.Errorf("rows %v, want %v", got, want)
		}
	})
}

// A loaded row carries its session context, its local time and its cost.
func TestLoadFillsContextAndCost(t *testing.T) {
	db := givenArchive(t)
	givenSession(t, db, "s2-bbbb", "/w/beta", "generated", "Custom")
	givenFile(t, db, 2, "s2-bbbb", "subagent", "ag1", "mbp")
	row := Row{MessageID: "m3", Part: PartMain, Model: "claude-haiku-4-5", TS: "2026-04-07T10:00:00.5Z", AgentType: "Explore", Skill: "dataviz", Effort: "low",
		Speed: "standard", Geo: "global", Input: 1_000_000, Output: 2, CacheRead: 3, CacheWrite5m: 4, CacheWrite1h: 5, Thinking: 6, WebSearch: 7, WebFetch: 8}
	givenUsage(t, db, row, 3, 2, "s2-bbbb")
	// A row whose session and file are unknown, without a timestamp.
	givenUsage(t, db, Row{MessageID: "m4", Part: PartAdvisor, Model: "claude-nova-9", Input: 5}, 4, 99, "gone")

	recs := whenLoaded(t, db, Filter{})
	if len(recs) != 2 {
		t.Fatalf("%d rows, want 2", len(recs))
	}
	// Rows without a timestamp sort first.
	orphan, got := recs[0], recs[1]
	if got.Row != row {
		t.Errorf("row\n got %+v\nwant %+v", got.Row, row)
	}
	if got.SessionID != "s2-bbbb" || got.Kind != "subagent" || got.AgentID != "ag1" || got.Profile != "mbp" || got.Project != "/w/beta" || got.Title != "Custom" {
		t.Errorf("context %+v", got)
	}
	wantTime := time.Date(2026, 4, 7, 10, 0, 0, 500_000_000, time.UTC)
	if !got.Time.Equal(wantTime) || got.Time.Location() != time.Local {
		t.Errorf("time %v, want %v in the local zone", got.Time, wantTime)
	}
	// Haiku 4.5: $1 per million input tokens, $5 output, $0.10 cache read,
	// $1.25 and $2 cache writes, and seven web searches at a cent each.
	thenUSD(t, "cost", got.Cost, 1+(2*5+3*0.10+4*1.25+5*2)/1e6+0.07)
	if !got.Priced {
		t.Error("a built-in model is priced")
	}
	if orphan.MessageID != "m4" || !orphan.Time.IsZero() || orphan.Priced || orphan.Cost != 0 || orphan.Project != "" || orphan.Title != "" || orphan.Kind != "" || orphan.SessionID != "gone" {
		t.Errorf("orphan %+v", orphan)
	}
}

func TestLoadReportsAClosedArchive(t *testing.T) {
	db := givenArchive(t)
	db.Close()
	if _, err := Load(context.Background(), db, Filter{}); err == nil {
		t.Error("a closed archive must be an error")
	}
}

// The time bounds: a row exactly at Since is included, a row exactly at
// Until is not (the report covers [since, until)).
func TestLoadTimeBoundsAreHalfOpen(t *testing.T) {
	ids := givenLoadArchive(t)
	at := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC) // the timestamp of m2
	for name, tc := range map[string]struct {
		f    Filter
		want []string
	}{
		"since the row's own time":  {Filter{Since: at}, []string{"m2", "m3"}},
		"since a second later":      {Filter{Since: at.Add(time.Second)}, []string{"m3"}},
		"until the row's own time":  {Filter{Until: at}, []string{"m1"}},
		"until a second later":      {Filter{Until: at.Add(time.Second)}, []string{"m1", "m2"}},
		"exactly the row's instant": {Filter{Since: at, Until: at.Add(time.Second)}, []string{"m2"}},
		"an empty interval":         {Filter{Since: at, Until: at}, []string{}},
	} {
		if got := ids(tc.f); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: rows %v, want %v", name, got, tc.want)
		}
	}
}

// The kind filter matches the whole kind, in its own case, as the command
// line's --kind takes it. NOTE: the doc comment of Filter says every text
// field other than Session is a case-insensitive substring; for Kind the
// code disagrees with that comment. This test pins what the code does.
func TestLoadKindFilterIsAnExactMatch(t *testing.T) {
	ids := givenLoadArchive(t)
	for kind, want := range map[string][]string{
		"main":     {"m1", "m2"},
		"subagent": {"m3"},
		"MAIN":     {},
		"Subagent": {},
		"sub":      {},
		"agent":    {},
	} {
		if got := ids(Filter{Kind: kind}); !reflect.DeepEqual(got, want) {
			t.Errorf("kind %q: rows %v, want %v", kind, got, want)
		}
	}
}

// The bounds hold for a timestamp written without a fraction or a zone mark
// as well: such a row is at its instant, so "since" that instant keeps it
// and "until" that instant ("only usage before") does not.
func TestLoadTimeBoundsOnABareTimestamp(t *testing.T) {
	db := givenArchive(t)
	givenSession(t, db, "s1-aaaa", "/w/Alpha", "First", "")
	givenFile(t, db, 1, "s1-aaaa", "main", "", "mac")
	givenUsage(t, db, Row{MessageID: "bare", Part: PartMain, Model: "claude-opus-5-5", TS: "2026-03-04T10:00:00", Input: 1}, 1, 1, "s1-aaaa")
	at := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		f    Filter
		want int
	}{
		"since its instant":      {Filter{Since: at}, 1},
		"since a second later":   {Filter{Since: at.Add(time.Second)}, 0},
		"until its instant":      {Filter{Until: at}, 0},
		"until a second later":   {Filter{Until: at.Add(time.Second)}, 1},
		"until a second earlier": {Filter{Until: at.Add(-time.Second)}, 0},
	} {
		if got := len(whenLoaded(t, db, tc.f)); got != tc.want {
			t.Errorf("%s: %d rows, want %d", name, got, tc.want)
		}
	}
}
