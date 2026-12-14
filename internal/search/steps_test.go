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
	axis                      int  // the chunk's vector is the unit vector of this axis
	matchesMigration          bool // holds "database migration" and the store.go path
}

// The fixture. Chunks 1 and 2 hold the words "database migration" and the
// path internal/store/store.go; chunk 3 holds neither. queryVector is nearest
// to chunk 1, then 2, then 3.
var fixture = []fixtureChunk{
	{id: 1, session: "sA", project: "alpha", profile: "laptop", kind: "main", role: "user", ts: t0,
		text: "database migration plan for internal/store/store.go", axis: 0, matchesMigration: true},
	{id: 2, session: "sB", project: "beta", profile: "desktop", kind: "main", role: "assistant", ts: t0.Add(48 * time.Hour),
		text: "database migration notes about internal/store/store.go", axis: 1, matchesMigration: true},
	{id: 3, session: "sC", project: "alpha", profile: "desktop", kind: "subagent", role: "user", ts: t0,
		text: "unrelated gardening notes", axis: 2},
}

// queryVector is what the answering embedder returns for every query. Its
// squared distances to the three fixture vectors are 0.11, 1.31 and 1.71.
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
