package search

import (
	"errors"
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
	ordered bool    // chunks is the exact order (nearest first), not just the set
}

// expectRun is the oracle of the routing matrix. It is written from the
// documented behaviour of Run: fts and hybrid return an error only for their
// vector leg; auto sends an identifier-shaped query to full text and falls
// back to vectors when that finds nothing; auto sends any other query to
// vectors and falls back to full text when the embedder is down; filters
// keep only chunks whose metadata match; vector results come nearest first.
func expectRun(c matrixtest.Combo) runExpect {
	// The chunks the filter lets through, in order of distance to queryVector.
	var allowed []fixtureChunk
	if !c.Is("index", indexEmpty) {
		for _, ch := range fixture {
			keep := true
			switch c.Get("filter") {
			case "since":
				keep = !ch.ts.Before(t0.Add(24 * time.Hour))
			case "project":
				keep = ch.project == "alpha"
			case "role":
				keep = ch.role == "assistant"
			case "kind":
				keep = ch.kind == "subagent"
			case "profile":
				keep = ch.profile == "desktop"
			}
			if keep {
				allowed = append(allowed, ch)
			}
		}
	}
	// Full text finds the chunks that hold the query's words; the two
	// queries of nothing but punctuation or of an unknown identifier find none.
	var text, vectors []int64
	textQuery := c.Is("query", "words") || c.Is("query", "quoted phrase") || c.Is("query", "identifier")
	for _, ch := range allowed {
		if textQuery && ch.matchesMigration {
			text = append(text, ch.id)
		}
		if c.Is("index", indexVectors) {
			vectors = append(vectors, ch.id)
		}
	}
	up := c.Is("embedder", "up")
	identifier := c.Is("query", "identifier") || c.Is("query", "unknown identifier")
	switch c.Get("mode") {
	case "fts":
		return runExpect{route: "fts", chunks: text}
	case "vector":
		if !up {
			return runExpect{down: true}
		}
		return runExpect{route: "vector", chunks: vectors, ordered: true}
	case "hybrid":
		if !up {
			return runExpect{down: true}
		}
		if c.Is("index", indexVectors) {
			// Every text hit is also a vector hit here, and the text hits are
			// the nearest vectors, so the fused order is the vector order.
			return runExpect{route: "hybrid", chunks: vectors, ordered: true}
		}
		return runExpect{route: "hybrid", chunks: text}
	}
	// auto
	if identifier {
		if len(text) > 0 || !up {
			return runExpect{route: "fts", chunks: text}
		}
		return runExpect{route: "vector", chunks: vectors, ordered: true}
	}
	if up {
		return runExpect{route: "vector", chunks: vectors, ordered: true}
	}
	return runExpect{route: "fts-fallback", chunks: text}
}

// fixtureQueries are the query shapes of the matrices.
var fixtureQueries = map[string]string{
	"words":              "database migration",
	"quoted phrase":      `"database migration"`,
	"identifier":         "internal/store/store.go",
	"unknown identifier": "my_missing_ident",
	"punctuation":        "?!",
}

var (
	modeDim     = matrixtest.Dim{Name: "mode", Levels: []string{"auto", "fts", "vector", "hybrid"}}
	queryDim    = matrixtest.Dim{Name: "query", Levels: []string{"words", "quoted phrase", "identifier", "unknown identifier", "punctuation"}}
	embedderDim = matrixtest.Dim{Name: "embedder", Levels: []string{"up", "down"}}
)

// runCombination searches the fixture under the combination's conditions and
// checks the result against expectRun.
func runCombination(t *testing.T, c matrixtest.Combo) {
	st := givenIndex(t, c.Get("index"))
	emb := givenEmbedder(t, c.Is("embedder", "up"))
	o := Opts{Mode: c.Get("mode"), K: 10, OwnName: "laptop"}
	switch c.Get("filter") {
	case "since":
		o.Since = t0.Add(24 * time.Hour)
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
	want := expectRun(c)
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

// TestRunRoutingMatrix runs every combination of the conditions that decide
// the route: the mode, the shape of the query, whether the embedder answers
// and whether the chunks are embedded yet.
func TestRunRoutingMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("takes several seconds")
	}
	m := matrixtest.Matrix{
		Name: "search routing",
		Dims: []matrixtest.Dim{
			modeDim,
			{Name: "index", Levels: []string{indexVectors, indexText}},
			{Name: "filter", Levels: []string{"none"}},
			queryDim,
			embedderDim,
		},
		// Full: the route depends on all four conditions at once (80 searches).
		Strategy: matrixtest.Full,
	}
	matrixtest.Run(t, m, runCombination)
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
		// Pairwise: the full product is 720 searches, each on its own archive.
		Strategy: matrixtest.Pairwise,
	}
	matrixtest.Run(t, m, runCombination)
}
