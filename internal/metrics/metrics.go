// Package metrics keeps a small log of how the index's models and its search
// perform, beside the index, for the status command to summarize: how long
// embedding and summarizing took, how many tokens went in and out, which
// search route answered, how long it took and whether a result was then
// opened.
//
// The log is one append-only file of JSON lines (metrics.jsonl). It never
// holds query text or content: a search is its time, mode, route, timings and
// short hashes of the ids it returned. Recording never fails a command: a
// write error is reported once through Warn and the command goes on. A nil
// *Recorder records nothing.
//
// The package uses only the standard library and is the same file in
// session-index, code-index and specs-index.
package metrics

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// FileName is the log's name inside the index folder. A tool whose index
// folder is shared with another index sets its own name before the first use.
var FileName = "metrics.jsonl"

// maxBytes is the size at which the older half of the log is dropped.
var maxBytes int64 = 4 << 20

// flushEvery is how often a long model run writes what it has so far.
const flushEvery = 30 * time.Second

// OpenWindow is how long after a search an opened result still counts as
// opened from that search.
const OpenWindow = 30 * time.Minute

// maxIDs is the number of result ids a search event keeps.
const maxIDs = 20

// Stages of model work.
const (
	StageEmbed     = "embed"     // documents embedded while indexing
	StageSummarize = "summarize" // summaries written while indexing
)

// event is one line of the log. Fields that do not apply are left out.
type event struct {
	T string `json:"t"` // RFC 3339, UTC
	E string `json:"e"` // model | search | open | call

	// model
	Stage    string `json:"stage,omitempty"`
	Model    string `json:"model,omitempty"` // the model's fingerprint, as the index records it
	Calls    int64  `json:"calls,omitempty"`
	Items    int64  `json:"items,omitempty"`
	Failed   int64  `json:"failed,omitempty"`
	CharsIn  int64  `json:"chars_in,omitempty"`
	CharsOut int64  `json:"chars_out,omitempty"`
	TokIn    int64  `json:"tok_in,omitempty"`
	TokOut   int64  `json:"tok_out,omitempty"`
	Ms       int64  `json:"ms,omitempty"`      // time spent in model calls (parallel calls add up)
	WallMs   int64  `json:"wall_ms,omitempty"` // clock time from the first call's start to the last call's end

	// search
	Mode    string            `json:"mode,omitempty"`  // as asked
	Route   string            `json:"route,omitempty"` // as answered
	K       int               `json:"k,omitempty"`
	N       *int              `json:"n,omitempty"`        // results returned
	EmbedMs *int64            `json:"embed_ms,omitempty"` // the query embedding alone; absent when none was made
	Legs    map[string]string `json:"legs,omitempty"`     // result id hash -> the legs that found it, "+"-joined

	// search and open
	IDs []string `json:"ids,omitempty"` // short hashes of result or opened ids

	// savings: present only on events that carry a baseline (rv > 0)
	Op    string `json:"op,omitempty"`     // call: which command
	OutB  int64  `json:"out_b,omitempty"`  // bytes the command wrote to stdout
	BaseB int64  `json:"base_b,omitempty"` // baseline bytes
	BaseC int    `json:"base_c,omitempty"` // baseline tool calls
	By    string `json:"by,omitempty"`     // caller: agent | human | lab | other
	Rv    int    `json:"rv,omitempty"`     // baseline rule version
}

// Recorder appends events to one index's log.
type Recorder struct {
	path string
	// Warn receives the first write problem (nil: dropped).
	Warn func(msg string)
	// Now is the clock (nil: time.Now).
	Now func() time.Time

	mu      sync.Mutex
	warned  bool
	pending map[string]*event // model events not yet written, by stage and model
	first   map[string]time.Time
	last    map[string]time.Time
	flushed time.Time
}

// New returns a recorder for the index folder dir. An empty dir, or a value of
// off, 0, false or no in the environment variable named by offEnv, gives nil:
// nothing is recorded.
func New(dir, offEnv string) *Recorder {
	if dir == "" {
		return nil
	}
	if offEnv != "" {
		switch strings.ToLower(strings.TrimSpace(os.Getenv(offEnv))) {
		case "off", "0", "false", "no":
			return nil
		}
	}
	return &Recorder{path: filepath.Join(dir, FileName)}
}

type ctxKey struct{}

// With returns ctx carrying r, for code that runs models far from where the
// recorder was made.
func With(ctx context.Context, r *Recorder) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, r)
}

// From returns the recorder ctx carries (nil for none).
func From(ctx context.Context) *Recorder {
	r, _ := ctx.Value(ctxKey{}).(*Recorder)
	return r
}

func (r *Recorder) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Hash is the short form an id is logged in.
func Hash(id string) string {
	s := sha256.Sum256([]byte(id))
	return hex.EncodeToString(s[:5])
}

// Call is one model call, or several counted together.
type Call struct {
	Stage    string
	Model    string // fingerprint
	Items    int    // inputs sent
	Failed   int    // of those, the ones that got no result
	CharsIn  int
	CharsOut int
	TokIn    int64 // 0 when the provider does not report tokens
	TokOut   int64
	Start    time.Time
	Dur      time.Duration
}

// Model counts a model call. Calls are added up and written at most every 30
// seconds and by Flush, so a long run stays a few lines.
func (r *Recorder) Model(c Call) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending == nil {
		r.pending, r.first, r.last = map[string]*event{}, map[string]time.Time{}, map[string]time.Time{}
		r.flushed = r.now()
	}
	key := c.Stage + "\x00" + c.Model
	e := r.pending[key]
	if e == nil {
		e = &event{E: "model", Stage: c.Stage, Model: c.Model}
		r.pending[key] = e
	}
	e.Calls++
	e.Items += int64(c.Items)
	e.Failed += int64(c.Failed)
	e.CharsIn += int64(c.CharsIn)
	e.CharsOut += int64(c.CharsOut)
	e.TokIn += c.TokIn
	e.TokOut += c.TokOut
	e.Ms += c.Dur.Milliseconds()
	end := c.Start.Add(c.Dur)
	if f, ok := r.first[key]; !ok || c.Start.Before(f) {
		r.first[key] = c.Start
	}
	if end.After(r.last[key]) {
		r.last[key] = end
	}
	if r.now().Sub(r.flushed) >= flushEvery {
		r.flushLocked()
	}
}

// Flush writes the model calls counted so far. Call it when a run ends.
func (r *Recorder) Flush() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flushLocked()
}

func (r *Recorder) flushLocked() {
	keys := make([]string, 0, len(r.pending))
	for k := range r.pending {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var evs []event
	for _, k := range keys {
		e := r.pending[k]
		e.T = r.last[k].UTC().Format(time.RFC3339)
		e.WallMs = r.last[k].Sub(r.first[k]).Milliseconds()
		evs = append(evs, *e)
	}
	r.pending, r.first, r.last = map[string]*event{}, map[string]time.Time{}, map[string]time.Time{}
	r.flushed = r.now()
	r.write(evs...)
}

// Search is one answered search.
type Search struct {
	Mode  string // as asked
	Route string // as answered
	K     int
	Dur   time.Duration
	// EmbedDur is the time the query embedding took; Embedded says one was made.
	EmbedDur time.Duration
	Embedded bool
	// IDs are the ids of the results, best first.
	IDs []string
	// Legs names, per result id, the legs that found it ("vector", "fts", ...).
	// Leave it nil when the route already says so.
	Legs map[string][]string
	// Saving, when set, adds the savings data to the event.
	Saving *Savings
}

// Search logs one search. It keeps no query text.
func (r *Recorder) Search(s Search) {
	if r == nil {
		return
	}
	n := len(s.IDs)
	e := event{T: r.now().UTC().Format(time.RFC3339), E: "search", Mode: s.Mode, Route: s.Route, K: s.K, N: &n, Ms: s.Dur.Milliseconds()}
	if s.Embedded {
		ms := s.EmbedDur.Milliseconds()
		e.EmbedMs = &ms
	}
	ids := s.IDs
	if len(ids) > maxIDs {
		ids = ids[:maxIDs]
	}
	for _, id := range ids {
		h := Hash(id)
		e.IDs = append(e.IDs, h)
		if legs := s.Legs[id]; len(legs) > 0 {
			if e.Legs == nil {
				e.Legs = map[string]string{}
			}
			sorted := append([]string(nil), legs...)
			sort.Strings(sorted)
			e.Legs[h] = strings.Join(sorted, "+")
		}
	}
	if s.Saving != nil {
		e.setSavings(*s.Saving)
	}
	r.write(e)
}

// Opened logs that the items with these ids were opened.
func (r *Recorder) Opened(ids ...string) {
	if r == nil || len(ids) == 0 {
		return
	}
	e := event{T: r.now().UTC().Format(time.RFC3339), E: "open"}
	for _, id := range ids {
		e.IDs = append(e.IDs, Hash(id))
	}
	r.write(e)
}

// write appends the events, each as one line in one write call, so lines of
// commands running at the same time do not mix.
func (r *Recorder) write(evs ...event) {
	if len(evs) == 0 {
		return
	}
	var buf []byte
	for _, e := range evs {
		b, err := json.Marshal(e)
		if err != nil {
			r.warn("metrics: " + err.Error())
			return
		}
		buf = append(buf, b...)
		buf = append(buf, '\n')
	}
	f, err := os.OpenFile(r.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		// No index folder yet, or a read-only one: there is nothing to measure into.
		if !errors.Is(err, fs.ErrNotExist) {
			r.warn("metrics: " + err.Error())
		}
		return
	}
	_, werr := f.Write(buf)
	st, _ := f.Stat()
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		r.warn("metrics: " + werr.Error())
		return
	}
	if st != nil && st.Size() > maxBytes {
		if err := trim(r.path); err != nil {
			r.warn("metrics: " + err.Error())
		}
	}
}

func (r *Recorder) warn(msg string) {
	if r.warned || r.Warn == nil {
		return
	}
	r.warned = true
	r.Warn(msg + " (statistics only; the command is not affected)")
}

// trim drops the older half of the log, after folding the savings-bearing
// events in it into the rollup file. It runs under a lock file; when another
// process holds the lock, the trim is skipped. A line another command appends
// between the read and the rename is lost: the log is statistics, not a record.
func trim(path string) error {
	release, ok := lockTrim(path)
	if !ok {
		return nil
	}
	defer release()
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	cut := cutPoint(b)
	if cut < 0 {
		return nil
	}
	if err := foldRollup(path, b[:cut]); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b[cut:], 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---- reading ----------------------------------------------------------------

// ModelStats is what the log holds about one model in one stage.
type ModelStats struct {
	Stage    string  `json:"stage"`
	Model    string  `json:"model"`
	Since    string  `json:"since"` // first event
	Last     string  `json:"last"`  // last event
	Calls    int64   `json:"calls"`
	Items    int64   `json:"items"`
	Failed   int64   `json:"failed"`
	CharsIn  int64   `json:"chars_in"`
	CharsOut int64   `json:"chars_out"`
	TokIn    int64   `json:"tokens_in"` // 0: the provider reports none
	TokOut   int64   `json:"tokens_out"`
	Ms       int64   `json:"ms"`
	WallMs   int64   `json:"wall_ms"`
	ByDay    [][]any `json:"by_day"` // [day, items, ms, wall_ms]
}

// RouteStats is what the log holds about the searches one route answered.
type RouteStats struct {
	Route    string `json:"route"`
	Searches int64  `json:"searches"`
	Zero     int64  `json:"zero"`   // returned nothing
	Opened   int64  `json:"opened"` // a result was opened within OpenWindow
	MsP50    int64  `json:"ms_p50"`
	MsP95    int64  `json:"ms_p95"`
}

// LegStats counts results by the leg that found them, for searches that ran
// more than one leg.
type LegStats struct {
	Leg     string `json:"leg"`     // "vector", "fts", "fts+vector", ...
	Results int64  `json:"results"` // results returned that this leg combination found
	Opened  int64  `json:"opened"`  // of those, opened
}

// SearchStats is what the log holds about search.
type SearchStats struct {
	Since      string       `json:"since"`
	Last       string       `json:"last"`
	Searches   int64        `json:"searches"`
	Zero       int64        `json:"zero"`
	Opened     int64        `json:"opened"` // searches with an opened result
	Opens      int64        `json:"opens"`  // open events, matched or not
	Routes     []RouteStats `json:"routes"`
	Legs       []LegStats   `json:"legs"`
	EmbedCount int64        `json:"query_embeds"`
	EmbedMsP50 int64        `json:"query_embed_ms_p50"`
	EmbedMsP95 int64        `json:"query_embed_ms_p95"`
	ByDay      [][]any      `json:"by_day"` // [day, searches, opened]
}

// Summary is the whole log, added up.
type Summary struct {
	Models []ModelStats `json:"models"`
	Search *SearchStats `json:"search"` // nil: no search logged yet
}

// Read adds up the log of the index folder dir. A missing log is an empty
// Summary, not an error; lines that do not parse are skipped.
func Read(dir string) (Summary, error) {
	var sum Summary
	f, err := os.Open(filepath.Join(dir, FileName))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return sum, nil
		}
		return sum, err
	}
	defer f.Close()

	type search struct {
		t      time.Time
		route  string
		ids    map[string]string // hash -> legs
		opened bool
	}
	models := map[string]*ModelStats{}
	days := map[string]map[string]*[3]int64{}
	var order []string
	var searches []*search
	routes := map[string]*RouteStats{}
	routeMs := map[string][]int64{}
	legs := map[string]*LegStats{}
	var embedMs []int64
	sdays := map[string]*[2]int64{}
	ss := &SearchStats{}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var e event
		if json.Unmarshal(sc.Bytes(), &e) != nil || len(e.T) < 10 {
			continue
		}
		day := e.T[:10]
		switch e.E {
		case "model":
			key := e.Stage + "\x00" + e.Model
			m := models[key]
			if m == nil {
				m = &ModelStats{Stage: e.Stage, Model: e.Model, Since: e.T}
				models[key] = m
				days[key] = map[string]*[3]int64{}
				order = append(order, key)
			}
			m.Last = e.T
			m.Calls += e.Calls
			m.Items += e.Items
			m.Failed += e.Failed
			m.CharsIn += e.CharsIn
			m.CharsOut += e.CharsOut
			m.TokIn += e.TokIn
			m.TokOut += e.TokOut
			m.Ms += e.Ms
			m.WallMs += e.WallMs
			d := days[key][day]
			if d == nil {
				d = &[3]int64{}
				days[key][day] = d
			}
			d[0] += e.Items
			d[1] += e.Ms
			d[2] += e.WallMs
		case "search":
			t, err := time.Parse(time.RFC3339, e.T)
			if err != nil {
				continue
			}
			if ss.Since == "" {
				ss.Since = e.T
			}
			ss.Last = e.T
			ss.Searches++
			r := routes[e.Route]
			if r == nil {
				r = &RouteStats{Route: e.Route}
				routes[e.Route] = r
			}
			r.Searches++
			routeMs[e.Route] = append(routeMs[e.Route], e.Ms)
			if e.N != nil && *e.N == 0 {
				ss.Zero++
				r.Zero++
			}
			if e.EmbedMs != nil {
				embedMs = append(embedMs, *e.EmbedMs)
			}
			s := &search{t: t, route: e.Route, ids: map[string]string{}}
			for _, h := range e.IDs {
				l := e.Legs[h]
				s.ids[h] = l
				if l != "" {
					ls := legs[l]
					if ls == nil {
						ls = &LegStats{Leg: l}
						legs[l] = ls
					}
					ls.Results++
				}
			}
			searches = append(searches, s)
			d := sdays[day]
			if d == nil {
				d = &[2]int64{}
				sdays[day] = d
			}
			d[0]++
		case "open":
			t, err := time.Parse(time.RFC3339, e.T)
			if err != nil {
				continue
			}
			ss.Opens++
			// The newest search in the window that returned this id gets the credit.
			for _, h := range e.IDs {
				for i := len(searches) - 1; i >= 0; i-- {
					s := searches[i]
					if t.Sub(s.t) > OpenWindow {
						break
					}
					l, ok := s.ids[h]
					if !ok {
						continue
					}
					if l != "" {
						legs[l].Opened++
						s.ids[h] = "" // one open per result
					}
					if !s.opened {
						s.opened = true
						ss.Opened++
						routes[s.route].Opened++
						sdays[s.t.UTC().Format("2006-01-02")][1]++
					}
					break
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return sum, err
	}

	for _, key := range order {
		m := models[key]
		for _, d := range sortedKeys(days[key]) {
			v := days[key][d]
			m.ByDay = append(m.ByDay, []any{d, v[0], v[1], v[2]})
		}
		sum.Models = append(sum.Models, *m)
	}
	if ss.Searches > 0 || ss.Opens > 0 {
		for _, k := range sortedKeys(routes) {
			r := routes[k]
			r.MsP50, r.MsP95 = percentile(routeMs[k], 50), percentile(routeMs[k], 95)
			ss.Routes = append(ss.Routes, *r)
		}
		for _, k := range sortedKeys(legs) {
			ss.Legs = append(ss.Legs, *legs[k])
		}
		ss.EmbedCount = int64(len(embedMs))
		ss.EmbedMsP50, ss.EmbedMsP95 = percentile(embedMs, 50), percentile(embedMs, 95)
		for _, d := range sortedKeys(sdays) {
			ss.ByDay = append(ss.ByDay, []any{d, sdays[d][0], sdays[d][1]})
		}
		sum.Search = ss
	}
	return sum, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// percentile is the nearest-rank percentile of v (0 for none).
func percentile(v []int64, p int) int64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]int64(nil), v...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := (len(s)*p + 99) / 100
	if i < 1 {
		i = 1
	}
	return s[i-1]
}
