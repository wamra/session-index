package search

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/wamra/session-index/internal/embed"
	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
)

// stubEmbedder answers every query with v, or fails with err.
type stubEmbedder struct {
	v   [][]float32
	err error
}

func (s stubEmbedder) Embed(context.Context, []string, string) ([][]float32, error) {
	return s.v, s.err
}
func (stubEmbedder) Dims() int                    { return store.VecDim }
func (stubEmbedder) Fingerprint() string          { return "stub" }
func (stubEmbedder) Health(context.Context) error { return nil }

func TestSetTuningKeepsNonPositiveValues(t *testing.T) {
	k, rrfWas, wait, terms := Tuning()
	t.Cleanup(func() { SetTuning(k, rrfWas, wait, terms) })
	if k != 10 || rrfWas != 60 || wait != 3*time.Second || terms != 24 {
		t.Fatalf("defaults %d %d %v %d", k, rrfWas, wait, terms)
	}
	SetTuning(2, 7, time.Second, 3)
	if a, b, c, d := Tuning(); a != 2 || b != 7 || c != time.Second || d != 3 {
		t.Fatalf("after set: %d %d %v %d", a, b, c, d)
	}
	SetTuning(0, -1, 0, 0)
	if a, b, c, d := Tuning(); a != 2 || b != 7 || c != time.Second || d != 3 {
		t.Fatalf("a non-positive value must keep the current one: %d %d %v %d", a, b, c, d)
	}

	// The term limit caps the AND/OR forms; the result count is the default K.
	got := ftsQuery("alpha bravo charlie delta echo")
	want := []string{`"alpha bravo charlie delta echo"`, `"alpha" AND "bravo" AND "charlie"`, `"alpha" OR "bravo" OR "charlie"`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cascade %v, want %v", got, want)
	}
	st := givenIndex(t, indexVectors)
	r := whenSearch(t, st, givenEmbedder(t, true), "anything at all", Opts{Mode: "vector"})
	thenRoute(t, r, "vector")
	thenChunksInOrder(t, r, []int64{1, 2})
}

func TestFtsQueryDropsStopwordsAndShortTokens(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"?!", nil},
		{"ab", nil}, // under three characters: no phrase, no terms
		{"the and for", []string{`"the and for"`}}, // stopwords only: the phrase alone
		{"how is db migration", []string{`"how is db migration"`, `"migration"`}},
		{"same same", []string{`"same same"`, `"same" AND "same"`, `"same" OR "same"`}},
		{"word", []string{`"word"`}}, // the AND and OR forms equal the phrase: listed once
	} {
		if got := ftsQuery(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ftsQuery(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestSnippetCapsRunes(t *testing.T) {
	short := strings.Repeat("a", maxSnipRunes)
	if got := snippet(short); got != short {
		t.Fatalf("a text at the limit must be kept whole, got %d bytes", len(got))
	}
	if got := snippet(short + "tail"); got != short {
		t.Fatalf("a longer text is cut at %d runes, got %d", maxSnipRunes, len(got))
	}
	// More bytes than the limit but fewer runes: kept whole.
	wide := strings.Repeat("é", maxSnipRunes-1)
	if got := snippet(wide); got != wide {
		t.Fatalf("a text of %d runes must be kept whole", maxSnipRunes-1)
	}
	long := strings.Repeat("é", maxSnipRunes+5)
	if got := snippet(long); utf8.RuneCountInString(got) != maxSnipRunes || !utf8.ValidString(got) {
		t.Fatalf("cut at %d runes, want %d", utf8.RuneCountInString(got), maxSnipRunes)
	}
}

func TestLegErrIsFatalOnlyForTheOwnArchive(t *testing.T) {
	boom := errors.New("boom")
	var w warns
	o := Opts{Warn: w.add}
	if err := legErr(o, &source{own: true, name: "me"}, boom); err != boom {
		t.Fatalf("own archive: %v", err)
	}
	if len(w.msgs) != 0 {
		t.Fatalf("the own archive's error is returned, not warned: %v", w.msgs)
	}
	if err := legErr(o, &source{name: "peer1"}, boom); err != nil {
		t.Fatalf("peer: %v", err)
	}
	if got := w.joined(); got != "skipping peer peer1: boom" {
		t.Fatalf("warning %q", got)
	}
	// Without a Warn function the peer is skipped silently.
	if err := legErr(Opts{}, &source{name: "peer1"}, boom); err != nil {
		t.Fatal(err)
	}
}

func TestCandHeapPopsWorstFirst(t *testing.T) {
	h := &candHeap{}
	for i, d := range []float64{0.5, 2, 1, 0.1} {
		heap.Push(h, scored{int64(i), d})
	}
	var got []float64
	for h.Len() > 0 {
		got = append(got, heap.Pop(h).(scored).d)
	}
	if want := []float64{2, 1, 0.5, 0.1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pop order %v, want %v", got, want)
	}
}

func TestRunRejectsUnknownModeAndMissingArchive(t *testing.T) {
	st := givenIndex(t, indexVectors)
	r := whenSearch(t, st, givenEmbedder(t, true), "database", Opts{Mode: "fuzzy"})
	if r.err == nil || r.err.Error() != `search: unknown mode "fuzzy"` {
		t.Fatalf("unknown mode: %v", r.err)
	}
	var w warns
	r = whenSearch(t, nil, nil, "database", Opts{Mode: "fts", Warn: w.add,
		Peers: []paths.Peer{{Name: "gone", Path: t.TempDir() + "/missing/archive.sqlite"}}})
	if r.err == nil || !strings.Contains(r.err.Error(), "no archive") {
		t.Fatalf("no archive: %v", r.err)
	}
	if !strings.Contains(w.joined(), "skipping peer gone") {
		t.Fatalf("the unreadable peer must be reported: %q", w.joined())
	}
}

// Without an embedder the vector leg is down: vector and hybrid fail, auto
// falls back to full text.
func TestRunWithoutEmbedder(t *testing.T) {
	st := givenIndex(t, indexVectors)
	for _, mode := range []string{"vector", "hybrid"} {
		r := whenSearch(t, st, nil, "database migration", Opts{Mode: mode})
		if !errors.Is(r.err, provider.ErrDown) || !strings.Contains(r.err.Error(), "no embedder configured") {
			t.Fatalf("%s: %v", mode, r.err)
		}
	}
	r := whenSearch(t, st, nil, "database migration", Opts{})
	thenRoute(t, r, "fts-fallback")
	thenChunkSet(t, r, []int64{1, 2})
}

func TestAutoEmbedderFailures(t *testing.T) {
	st := givenIndex(t, indexVectors)
	two := [][]float32{queryVector(), queryVector()}
	for _, tc := range []struct {
		name, query string
		emb         provider.Embedder
		route       string  // "" when the search must fail
		is          error   // what the failure is
		chunks      []int64 // set returned on success
		warning     string
	}{
		{name: "words, remote model: full text answers and a warning says why", query: "database migration",
			emb: stubEmbedder{err: fmt.Errorf("%w: x", provider.ErrRemoteModel)}, route: "fts-fallback", chunks: []int64{1, 2}, warning: "using full-text search"},
		{name: "words, embedder timed out: full text answers", query: "database migration",
			emb: stubEmbedder{err: context.DeadlineExceeded}, route: "fts-fallback", chunks: []int64{1, 2}},
		{name: "words, malformed answer: the error is returned", query: "database migration",
			emb: stubEmbedder{v: two}, is: provider.ErrMalformed},
		{name: "words, bad credentials: the error is returned", query: "database migration",
			emb: stubEmbedder{err: &provider.AuthError{Code: 401}}, is: provider.ErrAuth},
		{name: "unknown identifier, malformed answer: the error is returned", query: "my_missing_ident",
			emb: stubEmbedder{v: two}, is: provider.ErrMalformed},
		{name: "unknown identifier, remote model: no hits by full text", query: "my_missing_ident",
			emb: stubEmbedder{err: fmt.Errorf("%w: x", provider.ErrRemoteModel)}, route: "fts", warning: "using full-text search"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w warns
			r := whenSearch(t, st, tc.emb, tc.query, Opts{Warn: w.add})
			if tc.route == "" {
				if !errors.Is(r.err, tc.is) {
					t.Fatalf("error %v, want %v", r.err, tc.is)
				}
				return
			}
			thenRoute(t, r, tc.route)
			thenChunkSet(t, r, tc.chunks)
			if (tc.warning == "") != (len(w.msgs) == 0) || !strings.Contains(w.joined(), tc.warning) {
				t.Fatalf("warnings %q, want %q", w.msgs, tc.warning)
			}
		})
	}
}

// A cancelled search returns the cancellation, not a fallback result.
func TestAutoReturnsCancellation(t *testing.T) {
	st := givenIndex(t, indexVectors)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, q := range []string{"database migration", "my_missing_ident"} {
		_, _, err := Run(ctx, st, stubEmbedder{err: ctx.Err()}, q, Opts{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%q: %v", q, err)
		}
	}
}

// A damaged table in the own archive fails the search with the leg's name; the
// same damage in a peer is reported and the peer is left out.
func TestDamagedLegOwnFailsPeerIsSkipped(t *testing.T) {
	seed := func(st *store.Store, sid string, id int64) {
		seedSession(t, st, sid, "p", "t", "")
		seedChunk(t, st, id, sid, "p", "main", "user", t0, "database migration plan", vec(0))
	}
	for _, tc := range []struct {
		name, drop, mode, ownErr string
	}{
		{"chunk full text", `DROP TABLE chunk_fts`, "fts", "fts search:"},
		{"tool full text", `DROP TABLE tool_fts`, "fts", "tool fts search:"},
		{"session details", `DROP TABLE sessions`, "fts", "sessions"},
		{"session details, vector route", `DROP TABLE sessions`, "vector", "sessions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			emb := fakeOllama(t, vec(0))
			own := newStore(t)
			seed(own, "own", 1)
			peer := peerDB(t, "peer1", func(st *store.Store) {
				seed(st, "theirs", 1)
				if _, err := st.DB().Exec(tc.drop); err != nil {
					t.Fatal(err)
				}
			})
			var w warns
			r := whenSearch(t, own, emb, "database migration", Opts{Mode: tc.mode, OwnName: "me", Peers: []paths.Peer{peer}, Warn: w.add})
			thenRoute(t, r, tc.mode)
			if len(r.hits) != 1 || r.hits[0].SessionID != "own" {
				t.Fatalf("hits %+v, want the own session alone", r.hits)
			}
			if !strings.Contains(w.joined(), "skipping peer peer1") {
				t.Fatalf("warnings %q", w.msgs)
			}

			if _, err := own.DB().Exec(tc.drop); err != nil {
				t.Fatal(err)
			}
			r = whenSearch(t, own, emb, "database migration", Opts{Mode: tc.mode})
			if r.err == nil || !strings.Contains(r.err.Error(), tc.ownErr) {
				t.Fatalf("own archive: error %v, want one naming %q", r.err, tc.ownErr)
			}
		})
	}
}

// A peer written before sessions had a profile column holds one profile, the
// peer's name: its hits carry that name and a profile filter keeps or drops
// all of them.
func TestPeerWithoutProfileColumn(t *testing.T) {
	own := newStore(t)
	seedSession(t, own, "mine", "p", "t", "")
	setProfile(t, own, "mine", "desktop")
	seedChunk(t, own, 1, "mine", "p", "main", "user", t0, "database migration plan", vec(0))
	fp := "ollama|m|768||v1"
	if _, err := own.DB().Exec(`INSERT INTO meta(key,value) VALUES('embedder_fingerprint',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, fp); err != nil {
		t.Fatal(err)
	}
	peer := peerDB(t, "oldmac", func(st *store.Store) {
		seedSession(t, st, "theirs", "p", "t", "")
		seedChunk(t, st, 1, "theirs", "p", "main", "user", t0, "database migration plan", vec(1))
		for _, q := range []string{`DROP INDEX IF EXISTS sessions_profile`, `ALTER TABLE sessions DROP COLUMN profile`} {
			if _, err := st.DB().Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := st.DB().Exec(`INSERT INTO meta(key,value) VALUES('embedder_fingerprint',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, fp); err != nil {
			t.Fatal(err)
		}
	})
	emb := fakeOllama(t, vec(0))
	for _, mode := range []string{"fts", "vector"} {
		for profile, want := range map[string][]string{"": {"mine", "theirs"}, "oldmac": {"theirs"}, "desktop": {"mine"}, "nobody": nil} {
			r := whenSearch(t, own, emb, "database migration", Opts{Mode: mode, Profile: profile, OwnName: "desktop", Peers: []paths.Peer{peer}})
			thenRoute(t, r, mode)
			var got []string
			for _, h := range r.hits {
				got = append(got, h.SessionID)
				if wantProfile := map[string]string{"mine": "desktop", "theirs": "oldmac"}[h.SessionID]; h.Profile != wantProfile {
					t.Fatalf("%s: session %s has profile %q, want %q", mode, h.SessionID, h.Profile, wantProfile)
				}
			}
			if mode == "fts" {
				// both rank first in their own archive: order between them is not fixed
				if len(got) == 2 && got[0] == "theirs" {
					got[0], got[1] = got[1], got[0]
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s, profile %q: sessions %v, want %v", mode, profile, got, want)
			}
		}
	}
}

// The exact scan of a profile applies the other filters too, and a profile
// larger than exactScanMax is searched by the nearest-neighbour leg instead.
func TestProfileScanWithOtherFilters(t *testing.T) {
	st := givenIndex(t, indexVectors)
	emb := givenEmbedder(t, true)
	for _, tc := range []struct {
		name string
		o    Opts
		want []int64
	}{
		{"profile alone", Opts{Profile: "desktop"}, []int64{2, 3, 5}},
		{"profile and project", Opts{Profile: "desktop", Project: "alpha"}, []int64{3, 5}},
		{"profile and kind", Opts{Profile: "desktop", Kind: "main"}, []int64{2, 5}},
		{"profile and role", Opts{Profile: "desktop", Role: "user"}, []int64{3}},
		{"profile and since", Opts{Profile: "desktop", Since: t0.Add(time.Hour)}, []int64{2, 5}},
		{"profile and since, a second after chunk 5", Opts{Profile: "desktop", Since: sinceBound}, []int64{2}},
		{"profile and every filter, none left", Opts{Profile: "laptop", Project: "alpha", Kind: "main", Role: "user", Since: t0.Add(time.Hour)}, nil},
		{"unknown profile", Opts{Profile: "nobody"}, nil},
	} {
		for _, scanMax := range []int{exactScanMax, 0} {
			t.Run(fmt.Sprintf("%s, scan limit %d", tc.name, scanMax), func(t *testing.T) {
				// exactScanMax is a package variable: this test must not call t.Parallel.
				old := exactScanMax
				exactScanMax = scanMax
				t.Cleanup(func() { exactScanMax = old })
				o := tc.o
				o.Mode, o.K, o.OwnName = "vector", 10, "laptop"
				r := whenSearch(t, st, emb, "anything", o)
				thenRoute(t, r, "vector")
				thenChunksInOrder(t, r, tc.want)
			})
		}
	}
}

// Vectors of another size than the query's are an error of the own archive.
func TestVectorSizeMismatch(t *testing.T) {
	st := givenIndex(t, indexVectors)
	short := stubEmbedder{v: [][]float32{{1, 0, 0}}}
	r := whenSearch(t, st, short, "anything", Opts{Mode: "vector"})
	if r.err == nil || !strings.Contains(r.err.Error(), "vector search: vector size 3") {
		t.Fatalf("error %v", r.err)
	}
}

// The nearest n are kept whatever order the rows are read in, and vectors
// whose size is not a multiple of four are compared whole.
func TestRankVectorsKeepsNearest(t *testing.T) {
	st := givenIndex(t, indexVectors)
	// The query is nearest to chunk 3, which is read last, then to chunk 2.
	q := make([]float32, store.VecDim)
	q[0], q[1], q[2] = 0.1, 0.3, 0.9
	got, err := rankVectors(context.Background(), st.DB(), q, 2, store.VecFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ids(got), []int64{3, 2}) || got[0].score <= got[1].score || got[0].score < 0.66 || got[0].score > 0.67 {
		t.Fatalf("nearest two: %+v, want chunk 3 (score 1-sqrt(0.11)) then chunk 2", got)
	}
	if d := l2sq(embed.VecBytes([]float32{1, 2, 3, 4, 5}), []float32{0, 0, 0, 0, 3}); d != 34 {
		t.Fatalf("squared distance %v, want 1+4+9+16+4 = 34", d)
	}
}

// A hit both legs found outranks one found by a single leg and keeps the
// tool snippet; merge keeps the n best across archives.
func TestFuseAndMerge(t *testing.T) {
	got := fuse([]cand{{id: 7}, {id: -9}}, []cand{{id: -9, snip: "tool output"}, {id: 8}}, 60)
	if !reflect.DeepEqual(ids(got), []int64{-9, 7, 8}) || got[0].snip != "tool output" {
		t.Fatalf("fused %+v", got)
	}
	m := merge([][]cand{{{src: 0, id: 1, score: 0.9}, {src: 0, id: 2, score: 0.1}}, {{src: 1, id: 1, score: 0.5}}}, 2)
	if len(m) != 2 || m[0] != (cand{src: 0, id: 1, score: 0.9}) || m[1] != (cand{src: 1, id: 1, score: 0.5}) {
		t.Fatalf("merged %+v", m)
	}
}
