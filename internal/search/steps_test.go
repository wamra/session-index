package search

import (
	"context"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
)

// Reusable steps for search tests: given an index in a known state and an
// embedder that answers or is down, when a query runs, then the route and the
// chunks that came back.

// Index states of givenIndex.
const (
	indexEmpty   = "empty"        // an archive with no chunk
	indexText    = "text-only"    // the fixture chunks, none embedded yet
	indexVectors = "text+vectors" // the fixture chunks, all embedded
)

// fixtureChunk is one chunk of the fixture; every chunk is its own session.
type fixtureChunk struct {
	id                        int64
	session, project, profile string
	kind, role                string
	ts                        time.Time
	text                      string
	axis                      int // the chunk's vector is the unit vector of this axis
}

// sinceBound is the --since value of the filter tests. Chunk 4 is written
// exactly at it (and must be kept), chunk 5 one second before.
var sinceBound = t0.Add(24 * time.Hour)

// The fixture. The texts tell the stages of a full-text query apart:
//
//	1, 2  hold the phrase "database migration" and the path; 1 is the shorter text
//	3     holds neither ("gardening" is its only word in common with a query)
//	4     holds both words, but not next to each other, and no path
//	5     holds only the path, in the shortest text
//
// queryVector is nearest to chunk 1, then 2, then 3; chunks 4 and 5 are
// equally far, so the lower id comes first.
var fixture = []fixtureChunk{
	{id: 1, session: "sA", project: "alpha", profile: "laptop", kind: "main", role: "user", ts: t0,
		text: "database migration plan for internal/store/store.go", axis: 0},
	{id: 2, session: "sB", project: "beta", profile: "desktop", kind: "main", role: "assistant", ts: t0.Add(48 * time.Hour),
		text: "database migration notes about internal/store/store.go and every one of its many callers", axis: 1},
	{id: 3, session: "sC", project: "alpha", profile: "desktop", kind: "subagent", role: "user", ts: t0,
		text: "unrelated gardening notes", axis: 2},
	{id: 4, session: "sD", project: "beta", profile: "laptop", kind: "subagent", role: "assistant", ts: sinceBound,
		text: "migration of the old database", axis: 3},
	{id: 5, session: "sE", project: "alpha", profile: "desktop", kind: "main", role: "assistant", ts: sinceBound.Add(-time.Second),
		text: "see internal/store/store.go", axis: 4},
}

// queryVector is what the answering embedder returns for every query. Its
// squared distances to the fixture vectors are 0.11, 1.31, 1.71, 1.91 and 1.91.
func queryVector() []float32 {
	v := make([]float32, store.VecDim)
	v[0], v[1], v[2] = 0.9, 0.3, 0.1
	return v
}

// givenIndex opens a temp archive in the given state.
func givenIndex(t *testing.T, state string) *store.Store {
	t.Helper()
	st := newStore(t)
	if state == indexEmpty {
		return st
	}
	for _, c := range fixture {
		seedSession(t, st, c.session, c.project, "title of "+c.session, "")
		setProfile(t, st, c.session, c.profile)
		var v []float32
		if state == indexVectors {
			v = vec(c.axis)
		}
		seedChunk(t, st, c.id, c.session, c.project, c.kind, c.role, c.ts, c.text, v)
	}
	return st
}

// givenEmbedder returns an embedder that answers every query with
// queryVector (up) or whose server is gone (down).
func givenEmbedder(t *testing.T, up bool) provider.Embedder {
	t.Helper()
	if up {
		return fakeOllama(t, queryVector())
	}
	return deadOllama(t)
}

// searchResult is what one Run returned.
type searchResult struct {
	hits  []Hit
	route string
	err   error
}

// whenSearch runs q over st with o.
func whenSearch(t *testing.T, st *store.Store, emb provider.Embedder, q string, o Opts) searchResult {
	t.Helper()
	hits, route, err := Run(context.Background(), st, emb, q, o)
	return searchResult{hits, route, err}
}

func chunkIDs(hits []Hit) []int64 {
	out := make([]int64, len(hits))
	for i, h := range hits {
		out[i] = h.ChunkID
	}
	return out
}

// thenRoute fails unless the search succeeded by the wanted route.
func thenRoute(t *testing.T, r searchResult, want string) {
	t.Helper()
	if r.err != nil {
		t.Fatalf("search failed: %v", r.err)
	}
	if r.route != want {
		t.Fatalf("route %q, want %q (hits %v)", r.route, want, chunkIDs(r.hits))
	}
}

// thenChunksInOrder fails unless exactly the wanted chunks came back, best first.
func thenChunksInOrder(t *testing.T, r searchResult, want []int64) {
	t.Helper()
	got := chunkIDs(r.hits)
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("chunks %v, want %v in that order (route %s)", got, want, r.route)
	}
}

// thenChunkSet fails unless exactly the wanted chunks came back, in any order.
func thenChunkSet(t *testing.T, r searchResult, want []int64) {
	t.Helper()
	got := chunkIDs(r.hits)
	sort.Slice(got, func(i, j int) bool { return got[i] < got[j] })
	w := append([]int64{}, want...)
	sort.Slice(w, func(i, j int) bool { return w[i] < w[j] })
	if len(got) == 0 && len(w) == 0 {
		return
	}
	if !reflect.DeepEqual(got, w) {
		t.Fatalf("chunks %v, want the set %v (route %s)", got, w, r.route)
	}
}
