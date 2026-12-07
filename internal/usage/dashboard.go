package usage

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"sort"
	"time"
)

//go:embed dashboard.html
var dashboardHTML []byte

// dashboardMarker is replaced by the data in dashboard.html.
var dashboardMarker = []byte("/*USAGE_DATA*/null")

type dashSession struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Project string `json:"project"`
	Profile string `json:"profile"`
}

// dashData is the payload the page aggregates in the browser. Cube rows are
// [day, model, agent, effort, requests, input, output, cacheRead, write5m,
// write1h, thinking, cost, project, profile] with the first four and the last
// two as indexes into the name lists;
// SessionCube rows are [day, session, requests, output, cost].
type dashData struct {
	Generated     string        `json:"generated"`
	PricingAsOf   string        `json:"pricing_as_of"`
	PricingSource string        `json:"pricing_source"`
	Unpriced      []string      `json:"unpriced_models"`
	Days          []string      `json:"days"`
	Models        []string      `json:"models"`
	Families      []string      `json:"families"` // parallel to Models
	Agents        []string      `json:"agents"`
	Efforts       []string      `json:"efforts"`
	Projects      []string      `json:"projects"`
	Profiles      []string      `json:"profiles"`
	Cube          [][]float64   `json:"cube"`
	Sessions      []dashSession `json:"sessions"`
	SessionCube   [][]float64   `json:"session_cube"`
}

type interner struct {
	idx   map[string]int
	names []string
}

func (in *interner) of(s string) int {
	if in.idx == nil {
		in.idx = map[string]int{}
	}
	i, ok := in.idx[s]
	if !ok {
		i = len(in.names)
		in.idx[s] = i
		in.names = append(in.names, s)
	}
	return i
}

// Dashboard renders a self-contained HTML page (no network access needed) of
// recs: history by day and model, efficiency by model, and who used what.
func Dashboard(recs []Rec, now time.Time) ([]byte, error) {
	daySet := map[string]bool{}
	for _, r := range recs {
		if !r.Time.IsZero() {
			daySet[r.Time.Format("2006-01-02")] = true
		}
	}
	d := dashData{Generated: now.Format("2006-01-02 15:04"), PricingAsOf: PricingAsOf, PricingSource: PricingSource,
		Unpriced: []string{}, Days: []string{}, Cube: [][]float64{}, Sessions: []dashSession{}, SessionCube: [][]float64{}}
	for day := range daySet {
		d.Days = append(d.Days, day)
	}
	sort.Strings(d.Days)
	dayIdx := map[string]int{}
	for i, day := range d.Days {
		dayIdx[day] = i
	}
	var models, agents, efforts, projects, profiles, sessions interner
	type ck struct{ day, model, agent, effort, project, profile int }
	type sk struct{ day, session int }
	cube := map[ck][]float64{}
	scube := map[sk][]float64{}
	var corder []ck
	var sorder []sk
	unpriced := map[string]bool{}
	for _, r := range recs {
		if r.Time.IsZero() {
			continue
		}
		if !r.Priced {
			unpriced[r.Model] = true
		}
		agent, _ := KeyOf(r, "agent")
		effort, _ := KeyOf(r, "effort")
		day := dayIdx[r.Time.Format("2006-01-02")]
		k := ck{day, models.of(r.Model), agents.of(agent), efforts.of(effort), projects.of(r.Project), profiles.of(r.Profile)}
		c := cube[k]
		if c == nil {
			c = []float64{float64(k.day), float64(k.model), float64(k.agent), float64(k.effort), 0, 0, 0, 0, 0, 0, 0, 0, float64(k.project), float64(k.profile)}
			cube[k] = c
			corder = append(corder, k)
		}
		req := 0.0
		if r.Part == PartMain {
			req = 1
		}
		c[4] += req
		c[5] += float64(r.Input)
		c[6] += float64(r.Output)
		c[7] += float64(r.CacheRead)
		c[8] += float64(r.CacheWrite5m)
		c[9] += float64(r.CacheWrite1h)
		c[10] += float64(r.Thinking)
		c[11] += r.Cost
		if len(sessions.names) == sessions.of(r.SessionID) {
			d.Sessions = append(d.Sessions, dashSession{ID: r.SessionID, Title: r.Title, Project: r.Project, Profile: r.Profile})
		}
		s := sk{day, sessions.of(r.SessionID)}
		sc := scube[s]
		if sc == nil {
			sc = []float64{float64(s.day), float64(s.session), 0, 0, 0}
			scube[s] = sc
			sorder = append(sorder, s)
		}
		sc[2] += req
		sc[3] += float64(r.Output)
		sc[4] += r.Cost
	}
	for _, k := range corder {
		c := cube[k]
		c[11] = float64(int64(c[11]*1e6+0.5)) / 1e6
		d.Cube = append(d.Cube, c)
	}
	for _, k := range sorder {
		sc := scube[k]
		sc[4] = float64(int64(sc[4]*1e6+0.5)) / 1e6
		d.SessionCube = append(d.SessionCube, sc)
	}
	d.Models, d.Agents, d.Efforts, d.Projects, d.Profiles = models.names, agents.names, efforts.names, projects.names, profiles.names
	for _, m := range d.Models {
		d.Families = append(d.Families, Family(m))
	}
	for m := range unpriced {
		d.Unpriced = append(d.Unpriced, m)
	}
	sort.Strings(d.Unpriced)
	// encoding/json escapes <, > and &, so a title cannot close the script tag.
	b, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	return bytes.Replace(dashboardHTML, dashboardMarker, b, 1), nil
}
