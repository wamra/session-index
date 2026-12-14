package search

import (
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/matrixtest"
	"github.com/wamra/session-index/internal/provider"
)

// runExpect is what a search of the fixture must return.
type runExpect struct {
	down    bool    // the search fails because no embedder answers
	route   string  // the route reported
	chunks  []int64 // the chunks returned
	ordered bool    // chunks is the exact order (best first), not just the set
}

// textHits is what full text finds for each query shape in the whole
// fixture. A query is tried as one phrase first, then as all of its words,
// then as any of them, and the first stage that finds something answers
// (trigram index: a phrase or word matches as a substring). Within a stage
// the best match comes first; for one phrase that is the shortest text
// holding it (bm25 length normalisation), so those results are ordered.
var textHits = map[string]struct {
	ids     []int64
	ordered bool
}{
	// the phrase is in 1 and 2; 4 has the words apart and is not reached
	"words": {[]int64{1, 2}, true},
	// the words in the other order are no phrase of the fixture: all words
	"words reversed": {[]int64{1, 2, 4}, false},
	// no text has both words: any word
	"any word": {[]int64{1, 2, 3, 4}, false},
	// the path is one phrase; shortest text first
	"identifier": {[]int64{5, 1, 2}, true},
	// PINS CURRENT BEHAVIOUR: the quotes are part of the phrase stage's
	// text, which no chunk holds, so a quoted query falls through to "all
	// words" and finds more than the same words unquoted. Whether quotes
	// should instead force the phrase is a question for the owner.
	"quoted phrase":      {[]int64{1, 2, 4}, false},
	"unknown identifier": {nil, true},
	"punctuation":        {nil, true},
}

// vectorOrder is the fixture by distance to queryVector; 4 and 5 tie and
// the lower id wins.
var vectorOrder = []int64{1, 2, 3, 4, 5}

// fused is reciprocal rank fusion of two ranked lists as documented: an id
// scores 1/(60+rank) in each list that holds it, and the sum orders the result.
func fused(a, b []int64) []int64 {
	score := map[int64]float64{}
	var ids []int64
	for _, list := range [][]int64{a, b} {
		for i, id := range list {
			if _, seen := score[id]; !seen {
				ids = append(ids, id)
			}
			score[id] += 1 / float64(60+i+1)
		}
	}
	sort.SliceStable(ids, func(i, j int) bool { return score[ids[i]] > score[ids[j]] })
	return ids
}

// expectRun is the oracle of the search matrices. It is written from the
// documented behaviour of Run: fts and hybrid return an error only for their
// vector leg; auto sends an identifier-shaped query to full text and falls
// back to vectors when that finds nothing; auto sends any other query to
// vectors and falls back to full text when the embedder is down; filters
// keep only chunks whose metadata match (a chunk written exactly at the
// since time is kept); vector results come nearest first.
func expectRun(c matrixtest.Combo, filterName string) runExpect {
	allowed := map[int64]bool{}
	if !c.Is("index", indexEmpty) {
		for _, ch := range fixture {
			keep := true
			switch filterName {
			case "since":
				keep = !ch.ts.Before(sinceBound)
			case "project":
				keep = ch.project == "alpha"
			case "role":
				keep = ch.role == "assistant"
			case "kind":
				keep = ch.kind == "subagent"
			case "profile":
				keep = ch.profile == "desktop"
			}
			allowed[ch.id] = keep
		}
	}
	only := func(ids []int64) []int64 {
		var out []int64
		for _, id := range ids {
			if allowed[id] {
				out = append(out, id)
			}
		}
		return out
	}
	// A filter narrows what each stage of the text query can find, so the
	// stage that answers is the first one with an allowed hit.
	th := textHits[c.Get("query")]
	text, textOrdered := only(th.ids), th.ordered
	if q := c.Get("query"); len(text) == 0 && (q == "words" || q == "identifier") {
		// no allowed chunk holds the phrase: the words stage (for the path,
		// its parts "internal", "store" and "store.go") finds the same texts
		// plus, for the words, chunk 4.
		if q == "words" {
			text, textOrdered = only([]int64{1, 2, 4}), false
		}
	}
	var vectors []int64
	if c.Is("index", indexVectors) {
		vectors = only(vectorOrder)
	}
	up := c.Is("embedder", "up")
	identifier := c.Is("query", "identifier") || c.Is("query", "unknown identifier")
	switch c.Get("mode") {
	case "fts":
		return runExpect{route: "fts", chunks: text, ordered: textOrdered}
	case "vector":
		if !up {
			return runExpect{down: true}
		}
		return runExpect{route: "vector", chunks: vectors, ordered: true}
	case "hybrid":
		if !up {
			return runExpect{down: true}
		}
		if !textOrdered {
			// the order inside the text leg is not stated, so neither is the fusion
			return runExpect{route: "hybrid", chunks: fused(vectors, text), ordered: false}
		}
		return runExpect{route: "hybrid", chunks: fused(vectors, text), ordered: true}
	}
	// auto
	if identifier {
		if len(text) > 0 || !up {
			return runExpect{route: "fts", chunks: text, ordered: textOrdered}
		}
		return runExpect{route: "vector", chunks: vectors, ordered: true}
	}
	if up {
		return runExpect{route: "vector", chunks: vectors, ordered: true}
	}
	return runExpect{route: "fts-fallback", chunks: text, ordered: textOrdered}
}

// fixtureQueries are the query shapes of the matrices.
var fixtureQueries = map[string]string{
	"words":              "database migration",
	"words reversed":     "migration database",
	"any word":           "database gardening",
	"quoted phrase":      `"database migration"`,
	"identifier":         "internal/store/store.go",
	"unknown identifier": "my_missing_ident",
	"punctuation":        "?!",
}

var (
	modeDim     = matrixtest.Dim{Name: "mode", Levels: []string{"auto", "fts", "vector", "hybrid"}}
	queryDim    = matrixtest.Dim{Name: "query", Levels: []string{"words", "words reversed", "any word", "quoted phrase", "identifier", "unknown identifier", "punctuation"}}
	embedderDim = matrixtest.Dim{Name: "embedder", Levels: []string{"up", "down"}}
)

// runCombination searches the fixture under the combination's conditions
// and the named filter, and checks the result against expectRun.
func runCombination(t *testing.T, c matrixtest.Combo, filterName string) {
	st := givenIndex(t, c.Get("index"))
	emb := givenEmbedder(t, c.Is("embedder", "up"))
	o := Opts{Mode: c.Get("mode"), K: 10, OwnName: "laptop"}
	switch filterName {
	case "since":
		o.Since = sinceBound
	case "project":
		o.Project = "alpha"
	case "role":
		o.Role = "assistant"
	case "kind":
		o.Kind = "subagent"
	case "profile":
		o.Profile = "desktop"
	}
	r := whenSearch(t, st, emb, fixtureQueries[c.Get("query")], o)
	want := expectRun(c, filterName)
	if want.down {
		if !errors.Is(r.err, provider.ErrDown) {
			t.Fatalf("error %v, want one that is provider.ErrDown (route %q, hits %v)", r.err, r.route, chunkIDs(r.hits))
		}
		return
	}
	thenRoute(t, r, want.route)
	if want.ordered {
		thenChunksInOrder(t, r, want.chunks)
	} else {
		thenChunkSet(t, r, want.chunks)
	}
	for _, h := range r.hits {
		f := fixture[h.ChunkID-1]
		if h.SessionID != f.session || h.Project != f.project || h.Profile != f.profile || h.Chunk != f.text || h.Role != f.role || h.Kind != f.kind {
			t.Fatalf("hit %+v does not describe fixture chunk %+v", h, f)
		}
	}
}

// TestRunRoutingMatrix runs the combinations of the conditions that decide
// the route and the result: the mode, the shape of the query, whether the
// embedder answers and whether the chunks are embedded yet.
func TestRunRoutingMatrix(t *testing.T) {
	notWords := func(c matrixtest.Combo) bool { return !c.Is("query", "words") }
	m := matrixtest.Matrix{
		Name: "search routing",
		Dims: []matrixtest.Dim{
			modeDim,
			{Name: "index", Levels: []string{indexVectors, indexText}},
			queryDim,
			embedderDim,
		},
		// Full over what remains: the route depends on all four conditions at once.
		Strategy: matrixtest.Full,
		Exclude: []matrixtest.Exclusion{
			{Reason: "full-text mode never asks the embedder, so its answer cannot depend on it (TestFullTextModeNeverAsksTheEmbedder checks that once)",
				Match: func(c matrixtest.Combo) bool { return c.Is("mode", "fts") && c.Is("embedder", "down") }},
			{Reason: "vector mode embeds the query whatever its shape, and the fake embedder answers every query with one vector: the shape cannot change the result",
				Match: func(c matrixtest.Combo) bool { return c.Is("mode", "vector") && notWords(c) }},
			{Reason: "hybrid mode fails for its vector leg when the embedder is down, whatever the query",
				Match: func(c matrixtest.Combo) bool {
					return c.Is("mode", "hybrid") && c.Is("embedder", "down") && notWords(c)
				}},
			{Reason: "with the embedder up, auto sends every query that is not identifier-shaped to vectors; words and punctuation stand for the other shapes",
				Match: func(c matrixtest.Combo) bool {
					return c.Is("mode", "auto") && c.Is("embedder", "up") &&
						(c.Is("query", "words reversed") || c.Is("query", "any word") || c.Is("query", "quoted phrase"))
				}},
		},
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) { runCombination(t, c, "none") })
}

// TestRunFilterMatrix puts every filter together with every mode, index
// state, query shape and embedder state at least once.
func TestRunFilterMatrix(t *testing.T) {
	m := matrixtest.Matrix{
		Name: "search filters",
		Dims: []matrixtest.Dim{
			modeDim,
			{Name: "index", Levels: []string{indexVectors, indexText, indexEmpty}},
			{Name: "filter", Levels: []string{"since", "project", "role", "kind", "profile", "none"}},
			queryDim,
			embedderDim,
		},
		// Pairwise: the full product is 1,008 searches, each on its own archive.
		Strategy: matrixtest.Pairwise,
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) { runCombination(t, c, c.Get("filter")) })
}

// Full-text mode works with the embedder gone, with the same ordered result.
func TestFullTextModeNeverAsksTheEmbedder(t *testing.T) {
	st := givenIndex(t, indexVectors)
	for _, q := range []string{"words", "identifier"} {
		r := whenSearch(t, st, givenEmbedder(t, false), fixtureQueries[q], Opts{Mode: "fts", K: 10})
		thenRoute(t, r, "fts")
		thenChunksInOrder(t, r, textHits[q].ids)
	}
}

// The text leg's order decides the fused order: the path query finds 5, 1, 2
// by text (shortest first) and 1, 2, 5 by vector, and the fusion puts 1
// first, then 2, then 5, ahead of the chunks only the vector leg found.
func TestHybridFusesTextRankWithVectorRank(t *testing.T) {
	st := givenIndex(t, indexVectors)
	r := whenSearch(t, st, givenEmbedder(t, true), fixtureQueries["identifier"], Opts{Mode: "hybrid", K: 10})
	thenRoute(t, r, "hybrid")
	// 1: 1/61+1/62  2: 1/62+1/63  5: 1/65+1/61  3: 1/63  4: 1/64
	thenChunksInOrder(t, r, []int64{1, 2, 5, 3, 4})
	// With K=2 only the best two of that order come back.
	r = whenSearch(t, st, givenEmbedder(t, true), fixtureQueries["identifier"], Opts{Mode: "hybrid", K: 2})
	thenChunksInOrder(t, r, []int64{1, 2})
}

// The since time is inclusive on every route: chunk 4 was written exactly at
// sinceBound and is kept, chunk 5 one second earlier is not, and one second
// later chunk 4 is gone as well. Chunk 2 is a day later than the bound.
func TestSinceKeepsAChunkWrittenAtTheBound(t *testing.T) {
	st := givenIndex(t, indexVectors)
	for _, tc := range []struct {
		mode, query string
	}{
		{"fts", "any word"},
		{"fts", "words reversed"},
		{"vector", "words"},
		{"hybrid", "any word"},
	} {
		t.Run(tc.mode+" "+tc.query, func(t *testing.T) {
			r := whenSearch(t, st, givenEmbedder(t, true), fixtureQueries[tc.query], Opts{Mode: tc.mode, K: 10, Since: sinceBound})
			thenChunkSet(t, r, []int64{2, 4})
			r = whenSearch(t, st, givenEmbedder(t, true), fixtureQueries[tc.query], Opts{Mode: tc.mode, K: 10, Since: sinceBound.Add(time.Second)})
			thenChunkSet(t, r, []int64{2})
		})
	}
}
