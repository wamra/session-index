package search

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
)

// ExplainSchema names the explanation document.
const ExplainSchema = "search-explain/1"

// maxExplainCandidates caps the fused candidates an explanation lists.
const maxExplainCandidates = 200

// maxExplainTerms caps the query terms embedded on their own.
const maxExplainTerms = 8

// normSample is how many stored vectors are measured for unit length.
const normSample = 256

// Explain says how one search ran. A search fills it when Opts.Explain points
// at one; it records timings and scores that already exist and changes
// nothing about the ranking. All the recording methods accept a nil receiver
// so the search code calls them unconditionally.
type Explain struct {
	Schema     string      `json:"schema"`
	Mode       string      `json:"mode"`  // the mode asked
	Route      string      `json:"route"` // the route answered
	Reason     string      `json:"reason"`
	TotalMS    float64     `json:"total_ms"`
	Embed      *ExEmbed    `json:"embed,omitempty"`
	Normalized *bool       `json:"normalized,omitempty"`
	Stages     []ExStage   `json:"stages"`
	Edges      [][2]string `json:"edges"`
	Legs       []ExLeg     `json:"legs"`
	Hits       []ExHit     `json:"hits"`
	Candidates []ExHit     `json:"candidates"`
	QueryXY    []float64   `json:"query_xy,omitempty"`
	Cosine     *ExCosine   `json:"cosine,omitempty"`
	Terms      *ExTerms    `json:"terms,omitempty"`

	// QueryVec and HitVecs are the vectors behind Cosine, for the caller to
	// project (xy); they are not part of the document.
	QueryVec []float32            `json:"-"`
	HitVecs  map[string][]float32 `json:"-"`

	embedStage                                *ExStage
	routeStage, ftsStage, vecStage, fuseStage *ExStage
	hydrateStage, filterStage                 *ExStage
	ftsList, vecList, ranked                  []cand
	hydrate                                   time.Duration
	hydrated, chunkTotal, vecScanned          int
	haveTotal                                 bool
	reason                                    string
	ftsNote                                   string
	perSession                                int
	ftsRan, vecRan                            bool
	embedFailed                               bool
}

// ExEmbed is the query embedding.
type ExEmbed struct {
	Model string  `json:"model"`
	Dims  int     `json:"dims"`
	MS    float64 `json:"ms"`
	OK    bool    `json:"ok"`
	Error string  `json:"error"`
}

// ExStage is one step of the search with its wall time and row counts.
type ExStage struct {
	ID      string  `json:"id"`
	Label   string  `json:"label"`
	MS      float64 `json:"ms"`
	RowsIn  int     `json:"rows_in"`
	RowsOut int     `json:"rows_out"`
	Note    string  `json:"note"`
}

// ExLeg describes a leg that ran and how to read its raw scores.
type ExLeg struct {
	ID             string `json:"id"`
	Metric         string `json:"metric"`
	HigherIsBetter bool   `json:"higher_is_better"`
	Scanned        int    `json:"scanned"`
	Candidates     int    `json:"candidates"`
}

// ExHit is a hit or a candidate with what each leg said about it.
type ExHit struct {
	Key   string              `json:"key"`
	Rank  int                 `json:"rank"`
	Score float64             `json:"score"`
	Legs  map[string]ExHitLeg `json:"legs"`
	XY    []float64           `json:"xy,omitempty"`
}

// ExHitLeg is one leg's view of a hit: its rank in that leg and its raw
// number (bm25, or L2 distance with the cosine of the stored vector).
type ExHitLeg struct {
	Rank   int      `json:"rank"`
	Raw    *float64 `json:"raw,omitempty"`
	Cosine *float64 `json:"cosine,omitempty"`
}

// ExCosine is the cosine similarity of the query to the hits and of the hits to each other.
type ExCosine struct {
	Keys   []string    `json:"keys"`
	Query  []float64   `json:"query,omitempty"`
	Matrix [][]float64 `json:"matrix"`
}

// ExTerms is the cosine of each query term, embedded on its own, to the hits.
type ExTerms struct {
	Terms  []string    `json:"terms"`
	Matrix [][]float64 `json:"matrix"`
	MS     float64     `json:"ms"`
}

func ms(d time.Duration) float64 { return math.Round(float64(d.Microseconds())/10) / 100 }

func round(x float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(x*p) / p
}

func (e *Explain) reset() {
	if e == nil {
		return
	}
	embed, failed := e.embedStage, e.embedFailed
	*e = Explain{Embed: e.Embed, QueryVec: e.QueryVec, embedStage: embed, embedFailed: failed}
}

func (e *Explain) routeDone(d time.Duration) {
	if e == nil {
		return
	}
	e.routeStage = &ExStage{ID: "route", Label: "Route", MS: ms(d)}
}

func (e *Explain) recordEmbed(emb provider.Embedder, v []float32, err error, d time.Duration) {
	if e == nil {
		return
	}
	dims := len(v)
	if dims == 0 && emb != nil {
		dims = emb.Dims()
	}
	model := ""
	if emb != nil {
		model = shortModel(emb.Fingerprint())
	}
	e.Embed = &ExEmbed{Model: model, Dims: dims, MS: ms(d), OK: err == nil}
	out := 1
	if err != nil {
		e.Embed.Error = err.Error()
		out = 0
		e.embedFailed = true
	} else {
		e.QueryVec = v
	}
	e.embedStage = &ExStage{ID: "embed", Label: "Embed query", MS: ms(d), RowsIn: 1, RowsOut: out}
}

// shortModel is "provider|model|dims" of an embedder fingerprint
// ("provider|model|dims|prefix|v1").
func shortModel(fp string) string {
	parts := strings.Split(fp, "|")
	return strings.Join(parts[:min(3, len(parts))], "|")
}

func (e *Explain) recordFTS(ctx context.Context, srcs []*source, r []cand, d time.Duration, withTools bool) {
	if e == nil {
		return
	}
	if !e.haveTotal {
		e.haveTotal = true
		for _, s := range srcs {
			var c int
			if s.db.QueryRowContext(ctx, `SELECT count(*) FROM chunks`).Scan(&c) == nil {
				e.chunkTotal += c
			}
		}
	}
	note := "bm25"
	if withTools {
		note = "bm25, chunk and tool text"
	}
	e.ftsRan, e.ftsList = true, r
	e.ftsStage = &ExStage{ID: "leg:fts", Label: "Full text", MS: ms(d), RowsIn: e.chunkTotal, RowsOut: len(r), Note: note}
}

func (e *Explain) recordVector(r []cand, scanned int, d time.Duration) {
	if e == nil {
		return
	}
	e.vecRan, e.vecList, e.vecScanned = true, r, scanned
	e.vecStage = &ExStage{ID: "leg:vector", Label: "Vector scan", MS: ms(d), RowsIn: scanned, RowsOut: len(r), Note: "exact L2"}
}

func (e *Explain) recordFuse(in, out int, d time.Duration) {
	if e == nil {
		return
	}
	e.fuseStage = &ExStage{ID: "fuse", Label: "Rank fusion", MS: ms(d), RowsIn: in, RowsOut: out, Note: "RRF k=" + strconv.Itoa(rrfK)}
}

func (e *Explain) addHydrate(d time.Duration, rows int) {
	if e == nil {
		return
	}
	e.hydrate += d
	e.hydrated += rows
}

func (e *Explain) recordGroup(total time.Duration, in, out, perSession int) {
	if e == nil {
		return
	}
	e.hydrateStage = &ExStage{ID: "hydrate", Label: "Load rows", MS: ms(e.hydrate), RowsIn: in, RowsOut: e.hydrated}
	e.filterStage = &ExStage{ID: "filter", Label: "Filter / group", MS: ms(max(total-e.hydrate, 0)), RowsIn: e.hydrated, RowsOut: out,
		Note: "per-session " + strconv.Itoa(max(perSession, 1))}
}

func (e *Explain) keep(ranked []cand, reason string) {
	if e == nil {
		return
	}
	e.ranked, e.reason = ranked, reason
}

// finish completes the explanation of a search that returned hits.
func (e *Explain) finish(ctx context.Context, srcs []*source, qv *queryVec, emb provider.Embedder, q string, o Opts, hits []Hit, route string, total time.Duration) {
	if e == nil {
		return
	}
	e.Schema, e.Route, e.Reason, e.TotalMS = ExplainSchema, route, e.reason, ms(total)
	e.Mode = o.Mode
	if e.Mode == "" {
		e.Mode = "auto"
	}
	// Stages in dependency order; the edges say what fed what.
	add := func(s *ExStage) {
		if s != nil {
			e.Stages = append(e.Stages, *s)
		}
	}
	for _, s := range []*ExStage{e.routeStage, e.embedStage, e.ftsStage, e.vecStage, e.fuseStage, e.hydrateStage, e.filterStage} {
		add(s)
	}
	e.Edges = [][2]string{}
	edge := func(a, b string) { e.Edges = append(e.Edges, [2]string{a, b}) }
	if e.embedStage != nil {
		edge("route", "embed")
		if e.vecStage != nil {
			edge("embed", "leg:vector")
		}
	}
	last := []string{}
	if e.ftsStage != nil {
		edge("route", "leg:fts")
		last = append(last, "leg:fts")
	}
	if e.vecStage != nil {
		if e.embedStage == nil {
			edge("route", "leg:vector")
		}
		last = append(last, "leg:vector")
	}
	if e.fuseStage != nil {
		for _, l := range last {
			edge(l, "fuse")
		}
		edge("fuse", "hydrate")
	} else {
		for _, l := range last {
			edge(l, "hydrate")
		}
	}
	edge("hydrate", "filter")

	e.Legs = []ExLeg{}
	if e.ftsRan {
		e.Legs = append(e.Legs, ExLeg{ID: "fts", Metric: "bm25", Scanned: e.chunkTotal, Candidates: len(e.ftsList)})
	}
	if e.vecRan {
		e.Legs = append(e.Legs, ExLeg{ID: "vector", Metric: "l2", Scanned: e.vecScanned, Candidates: len(e.vecList)})
	}

	// What each leg said about a candidate.
	type legSay struct {
		rank int
		raw  *float64
	}
	say := func(list []cand, vector bool) map[ckey]legSay {
		m := make(map[ckey]legSay, len(list))
		for i, c := range list {
			s := legSay{rank: i + 1}
			switch {
			case vector:
				v := round(1-c.score, 6)
				s.raw = &v
			case c.hasRaw:
				v := round(c.raw, 6)
				s.raw = &v
			}
			m[ckey{c.src, c.id}] = s
		}
		return m
	}
	ftsSay, vecSay := say(e.ftsList, false), say(e.vecList, true)
	legsOf := func(k ckey) map[string]ExHitLeg {
		out := map[string]ExHitLeg{}
		if s, ok := ftsSay[k]; ok {
			out["fts"] = ExHitLeg{Rank: s.rank, Raw: s.raw}
		}
		if s, ok := vecSay[k]; ok {
			out["vector"] = ExHitLeg{Rank: s.rank, Raw: s.raw}
		}
		return out
	}
	e.Hits = make([]ExHit, 0, len(hits))
	for i, h := range hits {
		e.Hits = append(e.Hits, ExHit{Key: h.Key, Rank: i + 1, Score: round(h.Score, 6), Legs: legsOf(h.ck)})
	}
	e.Candidates = make([]ExHit, 0, min(len(e.ranked), maxExplainCandidates))
	for i, c := range e.ranked {
		if i == maxExplainCandidates {
			break
		}
		e.Candidates = append(e.Candidates, ExHit{Key: srcs[c.src].key(c.id), Rank: i + 1, Score: round(c.score, 6), Legs: legsOf(ckey{c.src, c.id})})
	}

	// Everything below reads stored vectors; the search itself is done.
	e.vectorsOf(ctx, srcs, hits, qv)
	e.measureNorms(ctx, srcs)
	if o.ExplainTerms {
		e.embedTerms(ctx, emb, q, hits)
	}
}

// errEnough stops a vector scan once the sample is read.
var errEnough = errors.New("enough")

func decodeVec(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}

// vectorsOf loads the stored vectors of the hits and fills the cosine block
// and each vector leg's cosine.
func (e *Explain) vectorsOf(ctx context.Context, srcs []*source, hits []Hit, qv *queryVec) {
	byID := make([]map[int64]bool, len(srcs))
	for _, h := range hits {
		if h.ChunkID > 0 {
			if byID[h.ck.src] == nil {
				byID[h.ck.src] = map[int64]bool{}
			}
			byID[h.ck.src][h.ChunkID] = true
		}
	}
	found := map[ckey][]float32{}
	for i, ids := range byID {
		if len(ids) == 0 {
			continue
		}
		tx, err := srcs[i].db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			continue
		}
		store.ScanVectors(ctx, tx, store.VecFilter{IDs: ids}, func(r *store.VecRow) error {
			found[ckey{i, r.ID}] = decodeVec(r.Embedding)
			return nil
		})
		tx.Rollback()
	}
	var keys []string
	var vecs [][]float32
	var idx []int // position in e.Hits
	e.HitVecs = map[string][]float32{}
	for i, h := range hits {
		if v, ok := found[ckey{h.ck.src, h.ChunkID}]; ok && h.ChunkID > 0 {
			keys, vecs, idx = append(keys, h.Key), append(vecs, v), append(idx, i)
			e.HitVecs[h.Key] = v
		}
	}
	if len(vecs) == 0 {
		return
	}
	var q []float32
	if qv != nil && qv.err == nil && len(qv.v) > 0 {
		q = qv.v
	}
	c := &ExCosine{Keys: keys, Matrix: make([][]float64, len(vecs))}
	for i := range vecs {
		c.Matrix[i] = make([]float64, len(vecs))
		for j := range vecs {
			if i == j {
				c.Matrix[i][j] = 1
			} else {
				c.Matrix[i][j] = round(cosine(vecs[i], vecs[j]), 6)
			}
		}
	}
	if q != nil {
		for i, v := range vecs {
			if len(v) != len(q) {
				c.Query = nil
				break
			}
			cs := round(cosine(q, v), 6)
			c.Query = append(c.Query, cs)
			if leg, ok := e.Hits[idx[i]].Legs["vector"]; ok {
				leg.Cosine = &cs
				e.Hits[idx[i]].Legs["vector"] = leg
			}
		}
	}
	e.Cosine = c
}

func cosine(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		na += x * x
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}

// measureNorms reads the first stored vectors and says whether they are unit length.
func (e *Explain) measureNorms(ctx context.Context, srcs []*source) {
	for _, s := range srcs {
		if s.vecSkip != "" {
			continue
		}
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			continue
		}
		n, unit := 0, true
		err = store.ScanVectors(ctx, tx, store.VecFilter{}, func(r *store.VecRow) error {
			v := decodeVec(r.Embedding)
			var sum float64
			for _, x := range v {
				sum += float64(x) * float64(x)
			}
			if math.Abs(math.Sqrt(sum)-1) > 1e-3 {
				unit = false
			}
			if n++; n >= normSample {
				return errEnough
			}
			return nil
		})
		tx.Rollback()
		if err != nil && !errors.Is(err, errEnough) {
			continue
		}
		if n > 0 {
			e.Normalized = &unit
			return
		}
	}
}

// QueryTerms returns the distinct terms a query is searched by (the full-text
// tokens without stop words), at most maxExplainTerms.
func QueryTerms(q string) []string {
	var out []string
	seen := map[string]bool{}
	for _, t := range tokRe.FindAllString(q, -1) {
		l := strings.ToLower(t)
		if stopwords[l] || seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, t)
		if len(out) == maxExplainTerms {
			break
		}
	}
	return out
}

// embedTerms embeds each query term on its own and compares it with the hits
// that have a stored vector.
func (e *Explain) embedTerms(ctx context.Context, emb provider.Embedder, q string, hits []Hit) {
	if emb == nil || e.Cosine == nil || e.embedFailed {
		return
	}
	start := time.Now()
	t := &ExTerms{Terms: []string{}, Matrix: [][]float64{}}
	for _, term := range QueryTerms(q) {
		tctx, cancel := context.WithTimeout(ctx, embedTimeout)
		v, err := provider.Query(tctx, emb, term)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			continue
		}
		row := make([]float64, 0, len(e.Cosine.Keys))
		for _, k := range e.Cosine.Keys {
			row = append(row, round(cosine(v, e.HitVecs[k]), 6))
		}
		t.Terms = append(t.Terms, term)
		t.Matrix = append(t.Matrix, row)
	}
	t.MS = ms(time.Since(start))
	if len(t.Terms) > 0 {
		e.Terms = t
	}
}
