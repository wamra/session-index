package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
)

// Search knobs that change no stored data; SetTuning replaces them from config.json.
var (
	rrfK         = 60
	embedTimeout = 3 * time.Second
	defaultK     = 10
	maxTerms     = 24
)

// SetTuning sets the default result count, the fusion constant, the query
// embedding timeout and the full-text term limit. A non-positive value keeps the current one.
func SetTuning(k, rrf int, embedWait time.Duration, terms int) {
	if k > 0 {
		defaultK = k
	}
	if rrf > 0 {
		rrfK = rrf
	}
	if embedWait > 0 {
		embedTimeout = embedWait
	}
	if terms > 0 {
		maxTerms = terms
	}
}

// Opts are the search options. Mode is auto|vector|fts|hybrid (empty = auto).
type Opts struct {
	NoToolFTS bool // skip the tool_fts leg (eval/diagnostics)
	// PerSession is the number of hits kept per session (<= 0 means 1, the
	// best chunk). Raise it to see every place a token occurs in a session.
	PerSession int
	// Oldest returns the matching hits oldest first (by timestamp) instead of
	// best first: the way to find where a token first appeared.
	Oldest              bool
	Mode                string
	K                   int
	Since               time.Time
	Project, Role, Kind string
	// Profile keeps only hits whose session belongs to this profile.
	Profile string
	// Peers are other archive databases opened read-only and searched in
	// addition to st. Peers that fail to open are skipped with a Warn.
	Peers []paths.Peer
	// OwnFingerprint is the embedder fingerprint peers are compared with when
	// st is nil (no own archive yet): the query embedder'"'"'s.
	OwnFingerprint string
	// OwnName labels hits of st whose sessions carry no profile.
	OwnName string
	// Warn receives non-fatal problems (skipped peers, fingerprint mismatch).
	Warn func(msg string)
	// Timing, when non-nil, receives how long the query embedding took.
	Timing *Timing
	// Explain, when non-nil, is filled with how the search ran (stages, legs,
	// raw scores, vectors). It changes nothing about the ranking.
	Explain *Explain
	// ExplainTerms also embeds each query term on its own (needs Explain).
	ExplainTerms bool
}

// Timing is what a Run measured about itself.
type Timing struct {
	Embedded bool          // a query embedding was asked for
	Embed    time.Duration // how long that took, failed or not
}

func (o Opts) warn(format string, a ...any) {
	if o.Warn != nil {
		o.Warn(fmt.Sprintf(format, a...))
	}
}

// Hit is the best chunk of one session.
type Hit struct {
	SessionID, Project, Title string
	Profile                   string
	Score                     float64
	Chunk                     string
	ChunkID                   int64
	TS                        string
	Role, Kind                string
	UUID                      string // uuid of the record the hit text comes from
	// Tag marks hit text the person did not write: TagCompactSummary for a
	// compaction summary, TagMeta for a line the client injected (a skill
	// body, hook feedback). Empty otherwise, and for an archive without the
	// message flags.
	Tag string
	// ByteLen is the archived length of the record the hit text comes from
	// (records.byte_len). 0 for a hit on a file kept whole (a plan, a memory
	// file): that record carries no line.
	ByteLen int64
	// Legs names the legs that found the hit when the search ran both
	// ("vector", "fts"): hybrid mode. Empty when one leg answered alone, which
	// the route already says.
	Legs []string
	// Key identifies the hit in an explanation: the chunk id, prefixed with the
	// archive name for a hit of a peer archive.
	Key string
	ck  ckey
}

// Hit tags.
const (
	TagCompactSummary = "compact_summary"
	TagMeta           = "meta"
)

// filter holds the optional metadata predicates.
type filter struct {
	Since               time.Time
	Project, Role, Kind string
}

func (f filter) set() bool {
	return !f.Since.IsZero() || f.Project != "" || f.Role != "" || f.Kind != ""
}

// cand is a leg result: a chunk id with a leg-local score (higher is better).
type cand struct {
	src    int // index into the sources slice (0 = own archive)
	id     int64
	score  float64
	snip   string  // record-level hits (id < 0): tool text snippet
	found  uint8   // set by fuse: which of its two lists held the candidate (1 = first, 2 = second)
	raw    float64 // the leg's own number (bm25) when the search is explained
	hasRaw bool
}

type ckey struct {
	src int
	id  int64
}

func ids(cs []cand) []int64 {
	out := make([]int64, len(cs))
	for i, c := range cs {
		out[i] = c.id
	}
	return out
}

// source is one searched archive database.
type source struct {
	name       string
	db         *sql.DB
	own        bool
	hasProfile bool
	hasFlags   bool   // messages has the flag columns (see store.HasMessageFlags)
	vecSkip    string // non-empty: reason the vector leg is skipped
}

// tagExpr is the SQL expression for Hit.Tag of the record whose id is the
// expression rec.
func (s *source) tagExpr(rec string) string {
	if !s.hasFlags {
		return `''`
	}
	return `COALESCE((SELECT CASE WHEN mf.is_compact_summary = 1 THEN '` + TagCompactSummary + `' WHEN mf.is_meta = 1 THEN '` + TagMeta + `' ELSE '' END FROM messages mf WHERE mf.record_id = ` + rec + `), '')`
}

// profileExpr is the SQL expression for the session's profile (alias s).
func (s *source) profileExpr() string {
	if s.hasProfile {
		return `COALESCE(NULLIF(s.profile,''),'')`
	}
	return `''`
}

// key is the explanation key of the chunk (or record, negative) id of s.
func (s *source) key(id int64) string {
	if s.own {
		return fmt.Sprintf("%d", id)
	}
	return fmt.Sprintf("%s:%d", s.name, id)
}

// openSources returns the own archive followed by every peer that opens.
func openSources(ctx context.Context, st *store.Store, o Opts) ([]*source, func()) {
	var srcs []*source
	ownFP := o.OwnFingerprint // no own archive (st == nil): the query embedder's
	seen := map[string]bool{}
	if st != nil {
		ownHas, _ := store.HasColumn(st.DB(), "sessions", "profile")
		srcs = append(srcs, &source{name: o.OwnName, db: st.DB(), own: true, hasProfile: ownHas, hasFlags: store.HasMessageFlags(st.DB())})
		ownFP = ""
		st.DB().QueryRowContext(ctx, `SELECT value FROM meta WHERE key='embedder_fingerprint'`).Scan(&ownFP)
		seen[realPath(st.Path())] = true
	}
	var opened []*store.Store
	for _, p := range o.Peers {
		real := realPath(p.Path)
		if seen[real] {
			continue
		}
		seen[real] = true
		ps, err := store.OpenReadOnly(p.Path)
		if err == nil {
			var n int
			err = ps.DB().QueryRowContext(ctx, `SELECT count(*) FROM chunks`).Scan(&n)
			if err != nil {
				ps.Close()
			}
		}
		if err != nil {
			o.warn("skipping peer %s (%s): %v", p.Name, p.Path, err)
			continue
		}
		opened = append(opened, ps)
		has, _ := store.HasColumn(ps.DB(), "sessions", "profile")
		src := &source{name: p.Name, db: ps.DB(), hasProfile: has, hasFlags: store.HasMessageFlags(ps.DB())}
		var fp string
		ps.DB().QueryRowContext(ctx, `SELECT value FROM meta WHERE key='embedder_fingerprint'`).Scan(&fp)
		if fp != ownFP {
			src.vecSkip = fmt.Sprintf("peer %s embedder fingerprint %q differs from own %q; vector leg skipped (fts still used)", p.Name, fp, ownFP)
		}
		srcs = append(srcs, src)
	}
	return srcs, func() {
		for _, ps := range opened {
			ps.Close()
		}
	}
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	if a, err := filepath.Abs(p); err == nil {
		p = a
	}
	return p
}

// legErr handles a per-source leg failure: the own archive's error is fatal,
// a peer is warned about and skipped.
func legErr(o Opts, s *source, err error) error {
	if s.own {
		return err
	}
	o.warn("skipping peer %s: %v", s.name, err)
	return nil
}

// merge combines per-source legs best-first (stable across sources) and keeps
// n. Vector scores are 1-distance (distance ascending across databases); fts
// scores are 1/(rrfK+rank+1) of the in-database rank, so sorting them merges
// by reciprocal rank fusion across databases.
func merge(legs [][]cand, n int) []cand {
	var all []cand
	for _, l := range legs {
		all = append(all, l...)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].score > all[j].score })
	if len(all) > n {
		all = all[:n]
	}
	return all
}

func ftsAll(ctx context.Context, srcs []*source, o Opts, q string, n int, f filter, withTools bool) ([]cand, error) {
	var legs [][]cand
	for i, s := range srcs {
		r, err := ftsLeg(ctx, s.db, q, n, f, withTools, o.Explain != nil)
		if err != nil {
			if e := legErr(o, s, err); e != nil {
				return nil, e
			}
			continue
		}
		for j := range r {
			r[j].src = i
		}
		legs = append(legs, r)
	}
	return merge(legs, n), nil
}

// vectorAll embeds q once (3 s deadline) and runs the filtered KNN on every
// source whose embedder fingerprint matches.
func vectorAll(ctx context.Context, srcs []*source, o Opts, qv *queryVec, n int, f filter) ([]cand, error) {
	v, err := qv.get(ctx)
	if err != nil {
		return nil, err
	}
	var legs [][]cand
	limit := n
	scanned := 0
	defer func() { qv.scanned = scanned }()
	for i, s := range srcs {
		if s.vecSkip != "" {
			o.warn("%s", s.vecSkip)
			continue
		}
		var r []cand
		var err error
		exact := false
		if o.Profile != "" {
			r, exact, err = exactProfileLeg(ctx, s, o.Profile, v, f, &scanned)
		}
		qv.exact = qv.exact || exact
		if !exact && err == nil {
			var sc int
			r, sc, err = vecLegN(ctx, s.db, v, min(n, maxVecK), f)
			scanned += sc
		}
		if err != nil {
			if e := legErr(o, s, err); e != nil {
				return nil, e
			}
			continue
		}
		for j := range r {
			r[j].src = i
		}
		if exact && len(r) > limit {
			limit = len(r) // an exact scan returns the whole profile
		}
		legs = append(legs, r)
	}
	return merge(legs, limit), nil
}

// Run searches q over st (nil: peers only) and every readable peer in o.Peers and returns hits
// grouped (deduplicated) by session plus the route used (vector, fts, hybrid,
// fts-fallback).
func Run(ctx context.Context, st *store.Store, emb provider.Embedder, q string, o Opts) ([]Hit, string, error) {
	k := o.K
	if k <= 0 {
		k = defaultK
	}
	n := 5 * k * max(o.PerSession, 1)
	if n < 100 {
		n = 100
	}
	f := filter{Since: o.Since, Project: o.Project, Role: o.Role, Kind: o.Kind}
	srcs, closeAll := openSources(ctx, st, o)
	defer closeAll()
	if len(srcs) == 0 {
		return nil, "", errors.New("no archive: there is no own archive and no peer archive could be opened")
	}

	qv := &queryVec{emb: emb, q: q, timing: o.Timing, ex: o.Explain}
	if o.Mode == "" || o.Mode == "auto" {
		qv.warn = o.warn // the other modes return the error
	}
	start := time.Now()
	hits, route, err := runPool(ctx, srcs, qv, q, o, f, n, k)
	if err != nil || o.Profile == "" {
		if err == nil {
			o.Explain.finish(ctx, srcs, qv, emb, q, o, hits, route, time.Since(start))
		}
		return hits, route, err
	}
	// The profile filter is applied after ranking, so a small profile can
	// yield fewer than k hits from a pool of n candidates: grow the pool until
	// k hits are found or it covers every chunk.
	total := 0
	for _, s := range srcs {
		var c int
		if s.db.QueryRowContext(ctx, `SELECT count(*) FROM chunks`).Scan(&c) == nil {
			total += c
		}
	}
	for len(hits) < k && n < total {
		// An exact scan already returned every profile chunk, and a KNN-only
		// vector route cannot gain candidates beyond maxVecK.
		if route == "vector" && (qv.exact || n >= maxVecK) {
			break
		}
		n *= 2
		if hits, route, err = runPool(ctx, srcs, qv, q, o, f, n, k); err != nil {
			return nil, "", err
		}
	}
	o.Explain.finish(ctx, srcs, qv, emb, q, o, hits, route, time.Since(start))
	return hits, route, nil
}

// queryVec embeds the query at most once per Run (3 s deadline); the vector
// or the error is reused by every pass of the pool-growth loop.
type queryVec struct {
	emb    provider.Embedder
	q      string
	done   bool
	v      []float32
	err    error
	exact  bool // an exact-scan leg ran (its pool still grows past maxVecK)
	warn   func(string, ...any)
	timing *Timing
	// For an explanation: the time the embedding took, how many vectors the
	// last vector leg compared, and where to record the embedding.
	embedDur time.Duration
	scanned  int
	ex       *Explain
}

func (c *queryVec) get(ctx context.Context) ([]float32, error) {
	if c.done {
		return c.v, c.err
	}
	c.done = true
	if c.emb == nil {
		c.err = fmt.Errorf("%w: no embedder configured", provider.ErrDown)
		return nil, c.err
	}
	ectx, cancel := context.WithTimeout(ctx, embedTimeout)
	defer cancel()
	start := time.Now()
	c.v, c.err = provider.Query(ectx, c.emb, c.q)
	c.embedDur = time.Since(start)
	if c.timing != nil {
		c.timing.Embedded, c.timing.Embed = true, c.embedDur
	}
	c.ex.recordEmbed(c.emb, c.v, c.err, c.embedDur)
	if c.warn != nil && errors.Is(c.err, provider.ErrRemoteModel) {
		c.warn("%v; using full-text search", c.err)
	}
	return c.v, c.err
}

// maxVecK caps the KNN k. It was sqlite-vec's limit; the Go ranking that
// replaced vec0 keeps it so candidate pools grow as before.
const maxVecK = 4096

// runPool runs the routed legs with candidate pool n and groups the result.
func runPool(ctx context.Context, srcs []*source, qv *queryVec, q string, o Opts, f filter, n, k int) ([]Hit, string, error) {
	ex := o.Explain
	ex.reset()
	tRoute := time.Now()
	mode := o.Mode
	switch mode {
	case "", "auto":
		mode = "auto"
	case "vector", "fts", "hybrid":
	default:
		return nil, "", fmt.Errorf("search: unknown mode %q", o.Mode)
	}

	// The legs, each timed and recorded when the search is explained.
	runFTS := func(withTools bool) ([]cand, error) {
		t := time.Now()
		r, err := ftsAll(ctx, srcs, o, q, n, f, withTools)
		if err == nil {
			ex.recordFTS(ctx, srcs, r, time.Since(t), withTools)
		}
		return r, err
	}
	runVec := func() ([]cand, error) {
		t, wasDone := time.Now(), qv.done
		r, err := vectorAll(ctx, srcs, o, qv, n, f)
		d := time.Since(t)
		if !wasDone && qv.done {
			d -= qv.embedDur // the embedding is its own stage
		}
		if err == nil {
			ex.recordVector(r, qv.scanned, max(d, 0))
		}
		return r, err
	}

	var ranked []cand
	route := mode
	reason := ""
	words := len(strings.Fields(q))
	switch mode {
	case "fts":
		reason = "mode fts: full text only"
		ex.routeDone(time.Since(tRoute))
		r, err := runFTS(!o.NoToolFTS)
		if err != nil {
			return nil, "", err
		}
		ranked = r
	case "vector":
		reason = "mode vector: nearest stored vectors only"
		ex.routeDone(time.Since(tRoute))
		r, err := runVec()
		if err != nil {
			return nil, "", err
		}
		ranked = r
	case "hybrid":
		reason = "mode hybrid: full text and vector fused"
		ex.routeDone(time.Since(tRoute))
		fr, err := runFTS(!o.NoToolFTS)
		if err != nil {
			return nil, "", err
		}
		vr, err := runVec()
		if err != nil {
			return nil, "", err
		}
		t := time.Now()
		ranked = fuse(vr, fr, rrfK)
		ex.recordFuse(len(vr)+len(fr), len(ranked), time.Since(t))
	case "auto":
		if LooksLikeIdentifier(q) {
			route = "fts"
			reason = fmt.Sprintf("%s, identifier-shaped: full text", plural(words, "word"))
			ex.routeDone(time.Since(tRoute))
			r, err := runFTS(!o.NoToolFTS)
			if err != nil {
				return nil, "", err
			}
			ranked = r
			if len(ranked) == 0 {
				vr, err := runVec()
				switch {
				case err == nil:
					ranked, route = vr, "vector"
					reason += " found nothing; vector instead"
				case ctx.Err() != nil:
					return nil, "", ctx.Err()
				case !isDown(err):
					return nil, "", err
				default:
					reason += " found nothing; embedder unavailable"
				}
			}
		} else {
			route = "vector"
			reason = fmt.Sprintf("%s, not identifier-shaped: vector", plural(words, "word"))
			ex.routeDone(time.Since(tRoute))
			vr, err := runVec()
			switch {
			case err == nil:
				ranked = vr
			case ctx.Err() != nil:
				return nil, "", ctx.Err()
			case isDown(err):
				route = "fts-fallback"
				reason += "; embedder unavailable, full text instead"
				r, ferr := runFTS(false)
				if ferr != nil {
					return nil, "", ferr
				}
				ranked = r
			default:
				return nil, "", err
			}
		}
	}
	tGroup := time.Now()
	hits, err := group(ctx, srcs, o, ranked, k)
	ex.recordGroup(time.Since(tGroup), len(ranked), len(hits), o.PerSession)
	ex.keep(ranked, reason)
	return hits, route, err
}

func plural(n int, w string) string {
	if n == 1 {
		return "1 " + w
	}
	return fmt.Sprintf("%d %ss", n, w)
}

// isDown reports whether err leaves search without an embedder: the full-text
// legs still answer.
func isDown(err error) bool {
	return errors.Is(err, provider.ErrDown) || errors.Is(err, provider.ErrRemoteModel) || errors.Is(err, context.DeadlineExceeded)
}

// vecLeg is a standalone KNN over chunk_vec (never joined); filters run
// inside the KNN through the metadata columns. Score is 1 - distance.
func vecLeg(ctx context.Context, db *sql.DB, v []float32, n int, f filter) ([]cand, error) {
	out, _, err := vecLegN(ctx, db, v, n, f)
	return out, err
}

// vecLegN is vecLeg that also reports how many vectors were compared.
func vecLegN(ctx context.Context, db *sql.DB, v []float32, n int, f filter) ([]cand, int, error) {
	vf := store.VecFilter{Project: f.Project, Kind: f.Kind, Role: f.Role, Dims: len(v)}
	if !f.Since.IsZero() {
		vf.Since = f.Since.Unix()
	}
	out, scanned, err := rankVectorsN(ctx, db, v, n, vf)
	if err != nil {
		return nil, 0, fmt.Errorf("vector search: %w", err)
	}
	return out, scanned, nil
}

var (
	tokRe     = regexp.MustCompile(`[A-Za-z0-9_]{2,}`)
	stopwords = map[string]bool{
		"the": true, "and": true, "for": true, "are": true, "was": true, "were": true, "with": true,
		"that": true, "this": true, "have": true, "has": true, "had": true, "not": true, "but": true,
		"from": true, "how": true, "what": true, "when": true, "where": true, "why": true, "who": true,
		"did": true, "does": true, "can": true, "you": true, "your": true, "our": true, "its": true,
		"is": true, "in": true, "on": true, "of": true, "to": true, "it": true, "an": true, "at": true,
		"be": true, "as": true, "or": true, "by": true, "do": true, "we": true,
	}
)

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// ftsQuery builds the FTS5 cascade [phrase of the raw query, AND, OR]; every
// term is quoted so FTS5 syntax in the input cannot raise an error. Trigram
// needs >= 3 chars per quoted term, so the raw phrase is used only when the
// trimmed query has >= 3 characters and tokens shorter than 3 are dropped
// from the AND/OR forms.
func ftsQuery(q string) []string {
	var toks []string
	for _, t := range tokRe.FindAllString(q, -1) {
		if stopwords[strings.ToLower(t)] {
			continue
		}
		toks = append(toks, t)
		if len(toks) == maxTerms {
			break
		}
	}
	var long []string
	for _, t := range toks {
		if len(t) >= 3 {
			long = append(long, quote(t))
		}
	}
	var out []string
	add := func(s string) {
		for _, o := range out {
			if o == s {
				return
			}
		}
		out = append(out, s)
	}
	if raw := strings.TrimSpace(q); len(raw) >= 3 {
		add(quote(raw))
	}
	if len(long) > 0 {
		add(strings.Join(long, " AND "))
		add(strings.Join(long, " OR "))
	}
	return out
}

// allowedCTE builds the MATERIALIZED scope CTE for the filters ("" if none).
func allowedCTE(f filter) (string, []any) {
	if !f.set() {
		return "", nil
	}
	sqlText := `WITH allowed(id) AS MATERIALIZED (SELECT c.id FROM chunks c`
	var where []string
	var args []any
	if f.Project != "" {
		sqlText += ` JOIN sessions s ON s.session_id = c.session_id`
		where = append(where, `s.project = ?`)
		args = append(args, f.Project)
	}
	if f.Kind != "" {
		where = append(where, `c.kind = ?`)
		args = append(args, f.Kind)
	}
	if f.Role != "" {
		where = append(where, `c.role = ?`)
		args = append(args, f.Role)
	}
	if !f.Since.IsZero() {
		where = append(where, `c.ts >= ?`)
		args = append(args, f.Since.UTC().Format(time.RFC3339))
	}
	sqlText += ` WHERE ` + strings.Join(where, ` AND `) + `) `
	return sqlText, args
}

// ftsLeg runs the cascade on chunk_fts (and tool_fts when withTools),
// unioning tool hits into the leg. Score is the RRF contribution of the
// rank within the leg.
func ftsLeg(ctx context.Context, db *sql.DB, q string, n int, f filter, withTools, raw bool) ([]cand, error) {
	cascade := ftsQuery(q)
	if len(cascade) == 0 {
		return nil, nil
	}
	cte, cargs := allowedCTE(f)
	join := ""
	if cte != "" {
		join = ` JOIN allowed ON allowed.id = chunk_fts.rowid`
	}
	var chunkIDs []int64
	chunkRaw := map[int64]float64{} // bm25 per chunk, kept only when the search is explained
	for _, m := range cascade {
		args := append(append([]any{}, cargs...), m, n)
		var got []int64
		var err error
		if raw {
			var sc []float64
			got, sc, err = queryScored(ctx, db, cte+`SELECT chunk_fts.rowid, bm25(chunk_fts) FROM chunk_fts`+join+` WHERE chunk_fts MATCH ? ORDER BY bm25(chunk_fts) LIMIT ?`, args)
			for i, id := range got {
				chunkRaw[id] = sc[i]
			}
		} else {
			got, err = queryIDs(ctx, db, cte+`SELECT chunk_fts.rowid FROM chunk_fts`+join+` WHERE chunk_fts MATCH ? ORDER BY bm25(chunk_fts) LIMIT ?`, args)
		}
		if err != nil {
			return nil, fmt.Errorf("fts search: %w", err)
		}
		if len(got) > 0 {
			chunkIDs = got
			break
		}
	}
	var toolIDs []int64
	snips := map[int64]string{}
	toolRaw := map[int64]float64{} // bm25 of the tool text a chunk was found through, when explained
	if withTools {
		for _, m := range cascade {
			recs, texts, scores, err := queryToolHits(ctx, db, m, n, raw)
			if err != nil {
				return nil, fmt.Errorf("tool fts search: %w", err)
			}
			if len(recs) == 0 {
				continue
			}
			var err2 error
			var recOf map[int64]int64
			toolIDs, recOf, err2 = toolChunks(ctx, db, recs, f)
			if err2 != nil {
				return nil, err2
			}
			if raw {
				best := map[int64]float64{}
				for i, r := range recs {
					if _, ok := best[r]; !ok {
						best[r] = scores[i]
					}
				}
				for id, r := range recOf {
					toolRaw[id] = best[r]
				}
			}
			for i, r := range recs {
				if _, ok := snips[r]; !ok {
					snips[r] = texts[i]
				}
			}
			break
		}
	}
	order := chunkIDs
	if len(toolIDs) > 0 {
		order = rrf(chunkIDs, toolIDs, rrfK)
	}
	if len(order) > n {
		order = order[:n]
	}
	out := make([]cand, len(order))
	for i, id := range order {
		out[i] = cand{id: id, score: 1 / float64(rrfK+i+1)}
		if id < 0 {
			out[i].snip = snips[-id]
		}
		if raw {
			if v, ok := chunkRaw[id]; ok {
				out[i].raw, out[i].hasRaw = v, true
			} else if v, ok := toolRaw[id]; ok {
				out[i].raw, out[i].hasRaw = v, true
			}
		}
	}
	return out, nil
}

const maxSnipRunes = 2000

func snippet(s string) string {
	if len(s) <= maxSnipRunes { // bytes >= runes, so this is safe
		return s
	}
	rs := []rune(s)
	if len(rs) > maxSnipRunes {
		rs = rs[:maxSnipRunes]
	}
	return string(rs)
}

// queryToolHits returns the best-first tool_fts record ids for match m with
// the (snippet-trimmed) tool text of each row.
func queryToolHits(ctx context.Context, db *sql.DB, m string, n int, raw bool) ([]int64, []string, []float64, error) {
	q := `SELECT record_id, text, 0 FROM tool_fts WHERE tool_fts MATCH ? ORDER BY bm25(tool_fts) LIMIT ?`
	if raw { // the bm25 of each row, for an explanation
		q = `SELECT record_id, text, bm25(tool_fts) FROM tool_fts WHERE tool_fts MATCH ? ORDER BY bm25(tool_fts) LIMIT ?`
	}
	rows, err := db.QueryContext(ctx, q, m, n)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	var recs []int64
	var texts []string
	var scores []float64
	for rows.Next() {
		var id int64
		var t string
		var sc float64
		if err := rows.Scan(&id, &t, &sc); err != nil {
			return nil, nil, nil, err
		}
		recs = append(recs, id)
		texts = append(texts, snippet(t))
		scores = append(scores, sc)
	}
	return recs, texts, scores, rows.Err()
}

// queryScored is queryIDs for a query that selects an id and a score.
func queryScored(ctx context.Context, db *sql.DB, q string, args []any) ([]int64, []float64, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var ids []int64
	var scores []float64
	for rows.Next() {
		var id int64
		var sc float64
		if err := rows.Scan(&id, &sc); err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
		scores = append(scores, sc)
	}
	return ids, scores, rows.Err()
}

func queryIDs(ctx context.Context, db *sql.DB, q string, args []any) ([]int64, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// rrf fuses two ranked id lists with reciprocal rank fusion
// (score += 1/(k+rank+1), rank 0-based) and returns ids best-first.
func rrf(a, b []int64, k int) []int64 {
	return ids(fuse(asCands(a), asCands(b), k))
}

func asCands(a []int64) []cand {
	out := make([]cand, len(a))
	for i, id := range a {
		out[i] = cand{id: id}
	}
	return out
}

func fuse(a, b []cand, k int) []cand {
	score := map[ckey]float64{}
	first := map[ckey]int{}
	snip := map[ckey]string{}
	found := map[ckey]uint8{}
	for li, leg := range [][]cand{a, b} {
		for r, c := range leg {
			key := ckey{c.src, c.id}
			found[key] |= 1 << li
			if c.snip != "" {
				snip[key] = c.snip
			}
			score[key] += 1 / float64(k+r+1)
			if _, ok := first[key]; !ok {
				first[key] = len(first)
			}
		}
	}
	out := make([]cand, 0, len(score))
	for key, s := range score {
		out = append(out, cand{src: key.src, id: key.id, score: s, snip: snip[key], found: found[key]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return first[ckey{out[i].src, out[i].id}] < first[ckey{out[j].src, out[j].id}]
	})
	return out
}

// group fetches chunk/session details for ranked candidates (per source) in
// second statements, drops hits outside o.Profile, keeps the best o.PerSession chunks
// per session id across all sources and returns at most k hits.
func group(ctx context.Context, srcs []*source, o Opts, ranked []cand, k int) ([]Hit, error) {
	if len(ranked) == 0 {
		return nil, nil
	}
	bySrc := make([][]cand, len(srcs))
	for _, c := range ranked {
		bySrc[c.src] = append(bySrc[c.src], c)
	}
	byKey := map[ckey]Hit{}
	for i, s := range srcs {
		if len(bySrc[i]) == 0 {
			continue
		}
		tHydrate := time.Now()
		m, err := details(ctx, s, bySrc[i])
		o.Explain.addHydrate(time.Since(tHydrate), len(m))
		if err != nil {
			if e := legErr(o, s, err); e != nil {
				return nil, e
			}
			continue
		}
		for id, h := range m {
			if h.Profile == "" {
				h.Profile = s.name
			}
			byKey[ckey{i, id}] = h
		}
	}
	per := max(o.PerSession, 1)
	seen := map[string]int{}
	var out []Hit
	for _, c := range ranked { // ranked is best-first
		h, ok := byKey[ckey{c.src, c.id}]
		if !ok || seen[h.SessionID] >= per {
			continue
		}
		if o.Profile != "" && h.Profile != o.Profile {
			continue
		}
		seen[h.SessionID]++
		h.Score = c.score
		if o.Explain != nil {
			h.Key, h.ck = srcs[c.src].key(c.id), ckey{c.src, c.id}
		}
		if c.found&1 != 0 {
			h.Legs = append(h.Legs, "vector")
		}
		if c.found&2 != 0 {
			h.Legs = append(h.Legs, "fts")
		}
		if c.id < 0 {
			h.Chunk = c.snip
		}
		out = append(out, h)
		if len(out) == k && !o.Oldest {
			break
		}
	}
	if o.Oldest {
		// Records without a timestamp (raw API request blobs) go last.
		sort.SliceStable(out, func(i, j int) bool {
			a, b := out[i].TS, out[j].TS
			if a == "" || b == "" {
				return a != "" && b == ""
			}
			return a < b
		})
		if len(out) > k {
			out = out[:k]
		}
	}
	return out, nil
}

// details loads the Hit rows for one source's candidates, keyed by cand id.
func details(ctx context.Context, src *source, ranked []cand) (map[int64]Hit, error) {
	db := src.db
	byID := make(map[int64]Hit, len(ranked))
	var chunkRanked []cand
	var recIDs []int64
	for _, c := range ranked {
		if c.id < 0 {
			recIDs = append(recIDs, -c.id)
		} else {
			chunkRanked = append(chunkRanked, c)
		}
	}
	if err := recordHits(ctx, src, recIDs, byID); err != nil {
		return nil, err
	}
	const batch = 500
	for i := 0; i < len(chunkRanked); i += batch {
		end := min(i+batch, len(chunkRanked))
		ph := strings.TrimSuffix(strings.Repeat("?,", end-i), ",")
		args := make([]any, 0, end-i)
		for _, c := range chunkRanked[i:end] {
			args = append(args, c.id)
		}
		rows, err := db.QueryContext(ctx, `SELECT c.id, c.session_id, COALESCE(s.project,''), `+src.profileExpr()+`, COALESCE(NULLIF(s.custom_title,''), s.title, ''),
			c.text, COALESCE(c.ts,''), COALESCE(c.role,''), COALESCE(c.kind,''), COALESCE(r.uuid,''), `+src.tagExpr("c.record_id")+`, `+byteLenExpr+`
			FROM chunks c LEFT JOIN sessions s ON s.session_id = c.session_id LEFT JOIN records r ON r.id = c.record_id WHERE c.id IN (`+ph+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var h Hit
			var sid sql.NullString
			if err := rows.Scan(&h.ChunkID, &sid, &h.Project, &h.Profile, &h.Title, &h.Chunk, &h.TS, &h.Role, &h.Kind, &h.UUID, &h.Tag, &h.ByteLen); err != nil {
				rows.Close()
				return nil, err
			}
			h.SessionID = sid.String
			byID[h.ChunkID] = h
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return byID, nil
}

// byteLenExpr is Hit.ByteLen of the record r: its archived line length. An
// asset record (a plan, a memory file) carries no line and has 0.
const byteLenExpr = `COALESCE(r.byte_len, 0)`

// recordHits fills byID (keyed by the negative record id) with record-level
// hits: session, kind, role and ts come from the record itself.
func recordHits(ctx context.Context, src *source, recIDs []int64, byID map[int64]Hit) error {
	db := src.db
	const batch = 500
	for i := 0; i < len(recIDs); i += batch {
		part := recIDs[i:min(i+batch, len(recIDs))]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		args := make([]any, len(part))
		for j, r := range part {
			args[j] = r
		}
		rows, err := db.QueryContext(ctx, `SELECT r.id, COALESCE(r.session_id,''), COALESCE(s.project,''), `+src.profileExpr()+`, COALESCE(NULLIF(s.custom_title,''), s.title, ''),
			COALESCE(r.ts,''), COALESCE(m.role, r.type, ''), COALESCE(f.kind,''), COALESCE(r.uuid,''), `+src.tagExpr("r.id")+`, `+byteLenExpr+`
			FROM records r LEFT JOIN sessions s ON s.session_id = r.session_id
			LEFT JOIN messages m ON m.record_id = r.id LEFT JOIN files f ON f.id = r.file_id
			WHERE r.id IN (`+ph+`)`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var h Hit
			var rid int64
			if err := rows.Scan(&rid, &h.SessionID, &h.Project, &h.Profile, &h.Title, &h.TS, &h.Role, &h.Kind, &h.UUID, &h.Tag, &h.ByteLen); err != nil {
				rows.Close()
				return err
			}
			h.ChunkID = -rid
			byID[-rid] = h
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// toolChunks maps ranked tool_fts record ids to candidate ids in tool-hit
// rank order: the record's chunk ids (scoped by the filters) or, when the
// record has no chunk rows at all, the negative record id (a record-level
// hit, scoped by the same filters through records/sessions/files/messages).
func toolChunks(ctx context.Context, db *sql.DB, recs []int64, f filter) ([]int64, map[int64]int64, error) {
	cte, cargs := allowedCTE(f)
	seen := map[int64]bool{}
	var uniq []int64
	for _, r := range recs {
		if !seen[r] {
			seen[r] = true
			uniq = append(uniq, r)
		}
	}
	extra := ""
	if cte != "" {
		extra = ` AND id IN (SELECT id FROM allowed)`
	}
	rjoin, rwhere := "", ""
	var rargs []any
	if f.Project != "" {
		rjoin += ` JOIN sessions s ON s.session_id = r.session_id`
		rwhere += ` AND s.project = ?`
		rargs = append(rargs, f.Project)
	}
	if f.Kind != "" {
		rjoin += ` JOIN files f ON f.id = r.file_id`
		rwhere += ` AND f.kind = ?`
		rargs = append(rargs, f.Kind)
	}
	if f.Role != "" {
		rjoin += ` LEFT JOIN messages m ON m.record_id = r.id`
		rwhere += ` AND COALESCE(m.role, r.type) = ?`
		rargs = append(rargs, f.Role)
	}
	if !f.Since.IsZero() {
		rwhere += ` AND r.ts >= ?`
		rargs = append(rargs, f.Since.UTC().Format(time.RFC3339))
	}
	const batch = 500
	byRec := map[int64][]int64{}
	recLevel := map[int64]bool{}
	for i := 0; i < len(uniq); i += batch {
		part := uniq[i:min(i+batch, len(uniq))]
		ph := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		idArgs := make([]any, len(part))
		for j, r := range part {
			idArgs[j] = r
		}
		args := append(append([]any{}, cargs...), idArgs...)
		rows, err := db.QueryContext(ctx, cte+`SELECT id, record_id FROM chunks WHERE record_id IN (`+ph+`)`+extra+` ORDER BY id`, args...)
		if err != nil {
			return nil, nil, fmt.Errorf("tool fts chunks: %w", err)
		}
		for rows.Next() {
			var id, rec int64
			if err := rows.Scan(&id, &rec); err != nil {
				rows.Close()
				return nil, nil, err
			}
			byRec[rec] = append(byRec[rec], id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, nil, err
		}
		rargsAll := append(append([]any{}, rargs...), idArgs...)
		rrows, err := db.QueryContext(ctx, `SELECT r.id FROM records r`+rjoin+` WHERE r.superseded = 0`+rwhere+
			` AND r.id IN (`+ph+`) AND NOT EXISTS (SELECT 1 FROM chunks c WHERE c.record_id = r.id)`, rargsAll...)
		if err != nil {
			return nil, nil, fmt.Errorf("tool fts records: %w", err)
		}
		for rrows.Next() {
			var id int64
			if err := rrows.Scan(&id); err != nil {
				rrows.Close()
				return nil, nil, err
			}
			recLevel[id] = true
		}
		err = rrows.Err()
		rrows.Close()
		if err != nil {
			return nil, nil, err
		}
	}
	var out []int64
	recOf := map[int64]int64{} // candidate id -> the tool record it came through
	for _, r := range uniq {
		out = append(out, byRec[r]...)
		for _, id := range byRec[r] {
			if _, ok := recOf[id]; !ok {
				recOf[id] = r
			}
		}
		if recLevel[r] {
			out = append(out, -r)
			recOf[-r] = r
		}
	}
	return out, recOf, nil
}

// exactScanMax is the largest profile (in chunks) searched by exact scan; it
// is a var so tests can force the KNN path.
//
// Measured on the live archive (30,089 chunks, vector search end to end):
// unfiltered 190 ms; --profile default (250 chunks, 0.8%) 162 ms by exact
// scan; a mid-sized profile (8,288 chunks, 27%) 2,021 ms p50 by exact scan because
// every profile vector was fetched from vec0 by rowid in 500-id batches. The
// 4096 KNN cap only starves tiny profiles (0.8% of 4096 is about 34
// candidates), whereas a 27% profile gets about 1,100 candidates in the first
// KNN pass, so larger profiles use the KNN with the pool-doubling loop.
var exactScanMax = 2000

// exactProfileLeg replaces the KNN for a profile filter: KNN cannot filter by
// profile (chunk_vec has no profile column) and caps k at maxVecK, so a small
// profile can be missing entirely from the top candidates. When the source's
// chunks of profile number at most exactScanMax, their embeddings are read and
// ranked in Go by L2 distance (score 1-distance, as vecLeg). exact is false
// when the KNN should be used instead. A source whose sessions carry no
// profile column holds only its own profile (named s.name).
func exactProfileLeg(ctx context.Context, s *source, profile string, v []float32, f filter, scanned *int) (out []cand, exact bool, err error) {
	if !s.hasProfile {
		return nil, false, nil // all of the source is s.name; KNN + label filter
	}
	q := `SELECT c.id FROM chunks c JOIN sessions s ON s.session_id = c.session_id WHERE s.profile = ?`
	args := []any{profile}
	if f.Project != "" {
		q += ` AND s.project = ?`
		args = append(args, f.Project)
	}
	if f.Kind != "" {
		q += ` AND c.kind = ?`
		args = append(args, f.Kind)
	}
	if f.Role != "" {
		q += ` AND c.role = ?`
		args = append(args, f.Role)
	}
	if !f.Since.IsZero() {
		q += ` AND c.ts >= ?`
		args = append(args, f.Since.UTC().Format(time.RFC3339))
	}
	q += ` LIMIT ?`
	args = append(args, exactScanMax+1)
	ids, err := queryIDs(ctx, s.db, q, args)
	if err != nil {
		return nil, false, err
	}
	if len(ids) > exactScanMax {
		return nil, false, nil
	}
	set := make(map[int64]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	var n int
	out, n, err = rankVectorsN(ctx, s.db, v, 0, store.VecFilter{IDs: set})
	*scanned += n
	if err != nil {
		return nil, false, fmt.Errorf("exact scan: %w", err)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].score > out[j].score })
	return out, true, nil // every profile chunk: n does not truncate an exact scan
}
