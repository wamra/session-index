package search

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

func stageIDs(e *Explain) []string {
	var ids []string
	for _, s := range e.Stages {
		ids = append(ids, s.ID)
	}
	return ids
}

func hybridFixture(t *testing.T) (*Explain, []Hit, Opts) {
	st := newStore(t)
	for _, s := range []string{"s1", "s2", "s3", "s4"} {
		seedSession(t, st, s, "p", "t"+s, "")
	}
	// 1: vector only (closest), 2: fts only, 3: both legs, 4: filler.
	seedChunk(t, st, 1, "s1", "p", "text", "user", t0, "unrelated words", vec(0))
	seedChunk(t, st, 2, "s2", "p", "text", "user", t0, "quokka marsupial", nil)
	v3 := vec(0)
	v3[1] = 0.5
	seedChunk(t, st, 3, "s3", "p", "text", "user", t0, "quokka habitat", v3)
	seedChunk(t, st, 4, "s4", "p", "text", "user", t0, "filler", vec(7))
	ex := &Explain{}
	o := Opts{Mode: "hybrid", K: 10, Explain: ex, ExplainTerms: true}
	hits, route, err := Run(context.Background(), st, fakeOllama(t, vec(0)), "quokka", o)
	if err != nil || route != "hybrid" {
		t.Fatalf("route=%s err=%v", route, err)
	}
	return ex, hits, o
}

func TestExplainHybrid(t *testing.T) {
	ex, hits, _ := hybridFixture(t)
	if ex.Schema != ExplainSchema || ex.Mode != "hybrid" || ex.Route != "hybrid" || ex.Reason == "" || ex.TotalMS <= 0 {
		t.Fatalf("header: %+v", ex)
	}
	want := []string{"route", "embed", "leg:fts", "leg:vector", "fuse", "hydrate", "filter"}
	if got := stageIDs(ex); !reflect.DeepEqual(got, want) {
		t.Fatalf("stages %v, want %v", got, want)
	}
	for _, s := range ex.Stages {
		if s.Label == "" || s.MS < 0 {
			t.Fatalf("stage %+v", s)
		}
	}
	byID := map[string]ExStage{}
	for _, s := range ex.Stages {
		byID[s.ID] = s
	}
	if s := byID["leg:fts"]; s.RowsIn != 4 || s.RowsOut != 2 {
		t.Fatalf("fts stage %+v", s)
	}
	if s := byID["leg:vector"]; s.RowsIn != 3 || s.RowsOut != 3 {
		t.Fatalf("vector stage %+v", s)
	}
	if s := byID["fuse"]; s.RowsIn != 5 || s.RowsOut != 4 || s.Note != "RRF k=60" {
		t.Fatalf("fuse stage %+v", s)
	}
	if s := byID["filter"]; s.RowsOut != len(hits) {
		t.Fatalf("filter stage %+v, %d hits", s, len(hits))
	}
	// Every edge joins two stages, and every stage but the route has an inbound edge.
	in := map[string]bool{}
	for _, e := range ex.Edges {
		if _, ok := byID[e[0]]; !ok {
			t.Fatalf("edge from %q", e[0])
		}
		if _, ok := byID[e[1]]; !ok {
			t.Fatalf("edge to %q", e[1])
		}
		in[e[1]] = true
	}
	for id := range byID {
		if id != "route" && !in[id] {
			t.Fatalf("stage %s has no inbound edge in %v", id, ex.Edges)
		}
	}
	if ex.Embed == nil || !ex.Embed.OK || ex.Embed.Dims != 768 || ex.Embed.Error != "" {
		t.Fatalf("embed %+v", ex.Embed)
	}
	if len(ex.Legs) != 2 || ex.Legs[0].ID != "fts" || ex.Legs[0].Metric != "bm25" || ex.Legs[1].ID != "vector" || ex.Legs[1].Metric != "l2" ||
		ex.Legs[0].HigherIsBetter || ex.Legs[1].HigherIsBetter || ex.Legs[1].Scanned != 3 {
		t.Fatalf("legs %+v", ex.Legs)
	}
	if ex.Normalized == nil || *ex.Normalized { // chunk 3 has length sqrt(1.25)
		t.Fatalf("mixed lengths reported as %v", ex.Normalized)
	}

	if len(ex.Hits) != len(hits) {
		t.Fatalf("%d explain hits, %d hits", len(ex.Hits), len(hits))
	}
	for i, h := range ex.Hits {
		if h.Key != hits[i].Key || h.Key == "" || h.Rank != i+1 || math.Abs(h.Score-hits[i].Score) > 1e-6 {
			t.Fatalf("hit %d: %+v vs %+v", i, h, hits[i])
		}
	}
	// Chunk 3 is in both legs and ranks first; its vector raw is the L2 distance.
	top := ex.Hits[0]
	if top.Key != "3" {
		t.Fatalf("top hit %+v", top)
	}
	f, v := top.Legs["fts"], top.Legs["vector"]
	if f.Rank != 1 || f.Raw == nil || *f.Raw >= 0 {
		t.Fatalf("fts leg %+v (bm25 is negative)", f)
	}
	wantL2 := math.Sqrt(0.5 * 0.5) // vec(0) against vec(0) + 0.5 on axis 1
	if v.Rank != 2 || v.Raw == nil || math.Abs(*v.Raw-wantL2) > 1e-5 || v.Cosine == nil {
		t.Fatalf("vector leg %+v", v)
	}
	if want := 1 / math.Sqrt(1.25); math.Abs(*v.Cosine-want) > 1e-5 {
		t.Fatalf("cosine %v, want %v", *v.Cosine, want)
	}
	// Candidates are every fused candidate, best first.
	if len(ex.Candidates) != 4 || ex.Candidates[0].Key != "3" {
		t.Fatalf("candidates %+v", ex.Candidates)
	}

	// The cosine block: the hits that have a vector, query cosine and a symmetric matrix with a unit diagonal.
	c := ex.Cosine
	if c == nil || len(c.Keys) != 3 || len(c.Query) != 3 || len(c.Matrix) != 3 {
		t.Fatalf("cosine %+v", c)
	}
	for i := range c.Matrix {
		if len(c.Matrix[i]) != 3 || c.Matrix[i][i] != 1 {
			t.Fatalf("matrix %v", c.Matrix)
		}
		for j := range c.Matrix {
			if c.Matrix[i][j] != c.Matrix[j][i] {
				t.Fatalf("matrix not symmetric: %v", c.Matrix)
			}
		}
	}
	for i, k := range c.Keys {
		if k == "1" && math.Abs(c.Query[i]-1) > 1e-6 {
			t.Fatalf("query vs its own vector: %v", c.Query[i])
		}
	}
	if len(ex.QueryVec) != 768 || len(ex.HitVecs) != 3 {
		t.Fatalf("vectors for the map: %d query, %d hits", len(ex.QueryVec), len(ex.HitVecs))
	}
	// Terms: the fake embedder answers every term with the query vector.
	tm := ex.Terms
	if tm == nil || len(tm.Terms) != 1 || tm.Terms[0] != "quokka" || len(tm.Matrix) != 1 || len(tm.Matrix[0]) != 3 {
		t.Fatalf("terms %+v", tm)
	}
	if b, err := json.Marshal(ex); err != nil || len(b) == 0 {
		t.Fatalf("marshal: %v", err)
	}
}

// Explaining changes neither the hits nor their order.
func TestExplainDoesNotChangeTheRanking(t *testing.T) {
	st := newStore(t)
	for i, s := range []string{"s1", "s2", "s3", "s4", "s5"} {
		seedSession(t, st, s, "p", "t", "")
		v := vec(0)
		v[1] = float32(i) * 0.2
		seedChunk(t, st, int64(i+1), s, "p", "text", "user", t0, "quokka text number", v)
	}
	for _, mode := range []string{"fts", "vector", "hybrid", "auto"} {
		emb := fakeOllama(t, vec(0))
		plain, r1, err := Run(context.Background(), st, emb, "quokka text", Opts{Mode: mode, K: 3})
		if err != nil {
			t.Fatal(err)
		}
		expl, r2, err := Run(context.Background(), st, emb, "quokka text", Opts{Mode: mode, K: 3, Explain: &Explain{}})
		if err != nil {
			t.Fatal(err)
		}
		if r1 != r2 || len(plain) != len(expl) {
			t.Fatalf("%s: %s/%d vs %s/%d", mode, r1, len(plain), r2, len(expl))
		}
		for i := range plain {
			e := expl[i]
			e.Key, e.ck = "", ckey{}
			if !reflect.DeepEqual(plain[i], e) {
				t.Fatalf("%s: hit %d: %+v vs %+v", mode, i, plain[i], e)
			}
		}
	}
}

func TestExplainFtsRouteHasNoEmbedding(t *testing.T) {
	st := newStore(t)
	seedSession(t, st, "s1", "p", "t", "")
	seedChunk(t, st, 1, "s1", "p", "text", "user", t0, "look at internal/store/store.go now", vec(0))
	ex := &Explain{}
	_, route, err := Run(context.Background(), st, deadOllama(t), "internal/store/store.go", Opts{K: 5, Explain: ex})
	if err != nil || route != "fts" {
		t.Fatalf("route=%s err=%v", route, err)
	}
	if ex.Embed != nil || ex.Route != "fts" || ex.Mode != "auto" || ex.Cosine == nil {
		t.Fatalf("explain: embed %+v route %s mode %s cosine %v", ex.Embed, ex.Route, ex.Mode, ex.Cosine)
	}
	if ex.Cosine.Query != nil {
		t.Fatal("a query cosine without a query vector")
	}
	if ex.Normalized == nil || !*ex.Normalized {
		t.Fatalf("unit vectors reported as %v", ex.Normalized)
	}
	if got, want := stageIDs(ex), []string{"route", "leg:fts", "hydrate", "filter"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stages %v", got)
	}
	if len(ex.Legs) != 1 || ex.Legs[0].ID != "fts" {
		t.Fatalf("legs %+v", ex.Legs)
	}
}

func TestExplainEmbedFailureFallsBackAndSaysWhy(t *testing.T) {
	st := newStore(t)
	seedSession(t, st, "s1", "p", "t", "")
	seedChunk(t, st, 1, "s1", "p", "text", "user", t0, "database migration plan", vec(0))
	ex := &Explain{}
	_, route, err := Run(context.Background(), st, deadOllama(t), "database migration", Opts{K: 5, Explain: ex, ExplainTerms: true})
	if err != nil || route != "fts-fallback" || ex.Route != "fts-fallback" {
		t.Fatalf("route=%s err=%v explain route %s", route, err, ex.Route)
	}
	if ex.Embed == nil || ex.Embed.OK || ex.Embed.Error == "" {
		t.Fatalf("embed %+v", ex.Embed)
	}
	if ex.Terms != nil || ex.QueryVec != nil {
		t.Fatal("terms or a query vector after a failed embedding")
	}
	if got, want := stageIDs(ex), []string{"route", "embed", "leg:fts", "hydrate", "filter"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stages %v", got)
	}
	if ex.Stages[1].RowsOut != 0 {
		t.Fatalf("embed stage %+v", ex.Stages[1])
	}
}

func TestExplainNormalizedIsMeasured(t *testing.T) {
	st := newStore(t)
	seedSession(t, st, "s1", "p", "t", "")
	v := vec(0)
	v[0] = 3 // length 3
	seedChunk(t, st, 1, "s1", "p", "text", "user", t0, "alpha", v)
	ex := &Explain{}
	if _, _, err := Run(context.Background(), st, fakeOllama(t, vec(0)), "alpha beta gamma", Opts{Mode: "vector", K: 5, Explain: ex}); err != nil {
		t.Fatal(err)
	}
	if ex.Normalized == nil || *ex.Normalized {
		t.Fatalf("a vector of length 3 reported as normalized: %v", ex.Normalized)
	}
}

func TestExplainCandidatesAreCapped(t *testing.T) {
	st := newStore(t)
	for i := 1; i <= 250; i++ {
		sid := "s" + string(rune('A'+i%26)) + string(rune('a'+i/26))
		if i <= 250 {
			st.DB().Exec(`INSERT OR IGNORE INTO sessions(session_id, project, title) VALUES (?,?,?)`, sid, "p", "t")
		}
		v := vec(0)
		v[1] = float32(i) * 0.001
		seedChunk(t, st, int64(i), sid, "p", "text", "user", t0, "alpha", v)
	}
	ex := &Explain{}
	if _, _, err := Run(context.Background(), st, fakeOllama(t, vec(0)), "alpha beta gamma", Opts{Mode: "vector", K: 60, Explain: ex}); err != nil {
		t.Fatal(err)
	}
	if len(ex.Candidates) != maxExplainCandidates {
		t.Fatalf("%d candidates, want %d", len(ex.Candidates), maxExplainCandidates)
	}
}

func TestQueryTerms(t *testing.T) {
	got := QueryTerms("How do I limit the rate of requests, rate!")
	want := []string{"limit", "rate", "requests"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if n := len(QueryTerms("aa bb cc dd ee ff gg hh ii jj kk")); n != maxExplainTerms {
		t.Fatalf("%d terms", n)
	}
}
