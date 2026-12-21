package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/wamra/session-index/internal/ingest"
	"github.com/wamra/session-index/internal/metrics"
	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/restore"
	"github.com/wamra/session-index/internal/search"
	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/vecmap"
)

type jsonHit struct {
	SessionID string  `json:"session_id"`
	Profile   string  `json:"profile"`
	Project   string  `json:"project"`
	Title     string  `json:"title"`
	Score     float64 `json:"score"`
	Chunk     string  `json:"chunk"`
	ChunkID   int64   `json:"chunk_id"`
	TS        string  `json:"ts"`
	Role      string  `json:"role"`
	Kind      string  `json:"kind"`
	UUID      string  `json:"record_uuid,omitempty"`
	Tag       string  `json:"tag,omitempty"`
	// Key names the hit in the explanation; set only with --explain.
	Key string `json:"key,omitempty"`
}

// roleMarker prefixes a recap hit.
func roleMarker(role string) string {
	if role == ingest.RecapRole {
		return "[recap] "
	}
	return ""
}

// tagMarker prefixes hit text the person did not write (search.Hit.Tag).
func tagMarker(tag string) string {
	switch tag {
	case search.TagCompactSummary:
		return "[compaction summary] "
	case search.TagMeta:
		return "[injected] "
	}
	return ""
}

// kindMarker prefixes hits that are not plain transcript text.
func kindMarker(kind string) string {
	switch kind {
	case "summary":
		return "[summary] "
	case "memory":
		return "[memory] "
	case "plan":
		return "[plan] "
	case "filechange":
		return "[file] "
	}
	return ""
}

func snippet(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// repeatFlag is a repeatable string flag.
type repeatFlag []string

func (r *repeatFlag) String() string     { return strings.Join(*r, ",") }
func (r *repeatFlag) Set(v string) error { *r = append(*r, v); return nil }

// peerName labels an explicit archive path: <profile> for
// <profile>/cache/session-archive/archive.db (or archive.sqlite), else the file stem.
func peerName(p string) string {
	for _, rel := range []string{paths.ArchiveRel, paths.LegacyArchiveRel} {
		suffix := string(filepath.Separator) + rel
		if strings.HasSuffix(p, suffix) {
			return filepath.Base(strings.TrimSuffix(p, suffix))
		}
	}
	b := filepath.Base(p)
	return strings.TrimSuffix(b, filepath.Ext(b))
}

// searchPeers lists the peer archives to search: SESSION_INDEX_PEERS
// (colon-separated paths) or paths.peers of config.json replaces automatic discovery of
// <profiles>/*/cache/session-archive/archive.db (or archive.sqlite); --db paths are added.
func searchPeers(extra []string, errw io.Writer) []paths.Peer {
	var peers []paths.Peer
	if list := resolvedPaths().Peers; len(list) > 0 {
		for _, p := range list {
			peers = append(peers, paths.Peer{Name: peerName(p), Path: p})
		}
	} else if own, pdir := ownProfile(); pdir != "" {
		peers = paths.DiscoverPeers(pdir, own)
	} else if len(extra) == 0 {
		fmt.Fprintln(errw, "search: no profiles tree found; searching own archive only")
	}
	for _, p := range extra {
		peers = append(peers, paths.Peer{Name: peerName(p), Path: p})
	}
	return usablePeers(peers, "search", errw)
}

func cmdSearch(args []string, out, errw io.Writer) int {
	fs := newFlags("search", errw)
	mode := fs.String("mode", "auto", "auto|vector|fts|hybrid")
	k := fs.Int("k", 10, "max sessions")
	since := fs.String("since", "", "7d, 24h or YYYY-MM-DD")
	project := fs.String("project", "", "project substring")
	role := fs.String("role", "", "user|assistant|recap (recap: the client's own short accounts of where a session stood)")
	kind := fs.String("kind", "", "main|subagent|workflow|plan")
	asJSON := fs.Bool("json", false, "print JSON")
	profile := fs.String("profile", "", "only sessions of this profile")
	perSession := fs.Int("per-session", 1, "hits kept per session (default 1: the best chunk; raise to see every place a token occurs in a session)")
	explain := fs.Bool("explain", false, "with --json: add an explain object (stages, legs, raw scores, cosines); the search is not written to the metrics log")
	explainTerms := fs.Bool("explain-terms", false, "with --explain: also embed each query term on its own and report its cosine to the hits")
	oldest := fs.Bool("oldest", false, "order hits oldest first instead of best first (finds where a token first appeared; combine with --per-session and a large --k)")
	var dbs repeatFlag
	fs.Var(&dbs, "db", "extra archive database to search (repeatable)")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) == 0 {
		fmt.Fprintln(errw, "search: QUERY is required")
		return 2
	}
	if (*explain || *explainTerms) && !*asJSON {
		fmt.Fprintln(errw, "search: --explain needs --json")
		return 2
	}
	if *explainTerms && !*explain {
		fmt.Fprintln(errw, "search: --explain-terms needs --explain")
		return 2
	}
	st0, err := parseSince(*since, time.Now())
	if err != nil {
		fmt.Fprintln(errw, err)
		return 2
	}
	peers := searchPeers(dbs, errw)
	st, err := openSearchStore(errw)
	if err != nil {
		var na errNoArchive
		if !errors.As(err, &na) || len(peers) == 0 {
			fmt.Fprintf(errw, "open archive: %v\n", err)
			return 1
		}
		fmt.Fprintf(errw, "search: no own archive at %s yet (nothing is created); searching the peer archives only\n", na.path)
		st = nil
	} else {
		defer st.Close()
	}
	ownName, _ := ownProfile()
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(errw, "search: %v\n", err)
		return 1
	}
	emb, err := newEmbedder(cfg, st)
	if err != nil {
		fmt.Fprintf(errw, "search: %v\n", err)
		return 1
	}
	// EffectiveVecDims reads the chunk_vec DDL when meta.vec_dims is not set
	// (a read-only open cannot migrate an older archive).
	fallback, ownDims, userMode := false, 0, *mode
	if sd, derr := ownVecDims(st); derr == nil && sd > 0 && emb.Dims() > 0 && sd != emb.Dims() && *mode != "fts" {
		ownDims = sd
		me := &store.DimsMismatchError{Stored: sd, Config: emb.Dims()}
		if *mode == "vector" {
			fmt.Fprintf(errw, "search: %v (try --mode fts)\n", me)
			return 1
		}
		fmt.Fprintf(errw, "search: %v; skipping the vector leg, using FTS\n", me)
		fallback = true
		m := "fts"
		mode = &m
	}
	asked, started, timing := *mode, time.Now(), search.Timing{}
	var ex *search.Explain
	if *explain {
		ex = &search.Explain{}
	}
	hits, route, err := search.Run(context.Background(), st, emb, strings.Join(pos, " "), search.Opts{
		Mode: *mode, K: *k, Since: st0, Project: *project, Role: *role, Kind: *kind, PerSession: *perSession, Oldest: *oldest,
		Profile: *profile, Peers: peers, OwnName: ownName, OwnFingerprint: emb.Fingerprint(),
		Warn:   func(m string) { fmt.Fprintf(errw, "search: warning: %s\n", m) },
		Timing: &timing, Explain: ex, ExplainTerms: *explainTerms,
	})
	if err != nil {
		if errors.Is(err, provider.ErrAuth) {
			fmt.Fprintf(errw, "search: %s (try --mode fts)\n", authLine(err, cfg.Embed.Provider, cfg.Embed.BaseURL, cfg.Embed.APIKeyEnv))
		} else if errors.Is(err, provider.ErrDown) {
			fmt.Fprintf(errw, "search: %s unreachable at %s (try --mode fts)\n", cfg.Embed.Provider, embedEndpoint(cfg.Embed))
		} else {
			fmt.Fprintf(errw, "search: %v\n", err)
		}
		return 1
	}
	if fallback {
		route = "fts-fallback"
	}
	if ex == nil { // an explained search is a test query: it stays out of the statistics
		// Logged on the way out, after the answer is written, so the event
		// can say how many bytes the answer was.
		cw, by, took := metrics.NewCountingWriter(out), callerTag(out), time.Since(started)
		out = cw
		defer func() {
			logSearch(metricsFor(st, errw), asked, route, *k, took, timing, hits, searchSaving(hits, cw.N(), by))
		}()
	}
	if *asJSON {
		jh := make([]jsonHit, 0, len(hits))
		for _, h := range hits {
			jh = append(jh, jsonHit{h.SessionID, h.Profile, h.Project, h.Title, h.Score, h.Chunk, h.ChunkID, h.TS, h.Role, h.Kind, h.UUID, h.Tag, h.Key})
		}
		doc := map[string]any{"hits": jh, "route": route}
		if ex != nil {
			ex.Mode = userMode
			if ex.Mode == "" {
				ex.Mode = "auto"
			}
			if fallback {
				ex.Route, ex.Reason = route, fmt.Sprintf("the archive stores %d-dimension vectors but %d are configured: vector leg skipped, full text instead", ownDims, emb.Dims())
			}
			placeOnMap(ex, st, errw)
			doc["explain"] = ex
		}
		b, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			fmt.Fprintf(errw, "search: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, string(b))
		return 0
	}
	for _, h := range hits {
		date := h.TS
		if len(date) > 10 {
			date = date[:10]
		}
		sid := h.SessionID
		if len(sid) > 8 && !strings.Contains(sid, ":") { // synthetic ids (plans:..., memory:...) stay whole
			sid = sid[:8]
		}
		fmt.Fprintf(out, "[%.3f] %s %s %s %s — %s — %s%s\n", h.Score, date, h.Profile, sid, h.Project, h.Title, kindMarker(h.Kind)+tagMarker(h.Tag)+roleMarker(h.Role), snippet(h.Chunk, 160))
	}
	fmt.Fprintf(out, "route: %s\n", route)
	return 0
}

// logSearch notes one answered search in the metrics log: its mode, route,
// timings and the hashed ids of the sessions it returned, never the query.
func logSearch(rec *metrics.Recorder, asked, route string, k int, dur time.Duration, timing search.Timing, hits []search.Hit, saving metrics.Savings) {
	if rec == nil {
		return
	}
	s := metrics.Search{Mode: asked, Route: route, K: k, Dur: dur, Embedded: timing.Embedded, EmbedDur: timing.Embed, Saving: &saving}
	for _, h := range hits {
		s.IDs = append(s.IDs, h.SessionID)
		if len(h.Legs) > 0 {
			if s.Legs == nil {
				s.Legs = map[string][]string{}
			}
			s.Legs[h.SessionID] = h.Legs
		}
	}
	rec.Search(s)
}

// searchSaving is the savings data of a search that wrote outBytes to stdout:
// what a grep over the transcript lines would have put into context (see
// metrics.BaselineLines), measured with the archived length of the record
// behind each hit, best first. A hit on a file kept whole (a plan, a memory
// file) has no line length; the stored text of the hit, the chunk the search
// matched, stands in for what a grep would have printed from it.
func searchSaving(hits []search.Hit, outBytes int64, by string) metrics.Savings {
	lens := make([]int64, 0, len(hits))
	for _, h := range hits {
		n := h.ByteLen
		if n <= 0 {
			n = int64(len(h.Chunk))
		}
		if n > 0 {
			lens = append(lens, n)
		}
	}
	b, c := metrics.BaselineLines(lens)
	return metrics.Savings{OutB: outBytes, BaseB: b, BaseC: c, By: by}
}

// openSearchStore opens the own archive read-only (see openReadOnly): search
// never creates, migrates or writes the archive.
func openSearchStore(errw io.Writer) (*store.Store, error) {
	return openReadOnly("search", errw)
}

type shownMsg struct {
	recID                int64
	uuid, ts, role, text string
	summaries            []string
}

// showDoc prints an archived text file of a profile folder (a plan) by its
// per-file session id.
func showDoc(ctx context.Context, st *store.Store, sid, rel string, out, errw io.Writer) int {
	if !ingest.IsTextAsset(rel) {
		fmt.Fprintf(errw, "show: %s is not a text file; use `session-index restore %s --to DIR`\n", sid, sid)
		return 1
	}
	data, err := restore.Doc(ctx, st, sid)
	if err != nil {
		fmt.Fprintf(errw, "show: %v\n", err)
		return 1
	}
	text := strings.ToValidUTF8(string(data), "")
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	fmt.Fprint(out, text)
	return 0
}

func cmdShow(args []string, out, errw io.Writer) int {
	fs := newFlags("show", errw)
	around := fs.String("around", "", "record UUID to center on")
	n := fs.Int("n", 20, "number of messages (0 = all)")
	changes := fs.Bool("changes", false, "list the session's file changes grouped by file")
	find := fs.String("find", "", "list, oldest first, every record of the session whose tool input or output text contains TEXT, with the text around the match (the way to verify where a token first appeared)")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 1 {
		fmt.Fprintln(errw, "show: exactly one SESSION_ID is required")
		return 2
	}
	st, err := openReadOnly("show", errw)
	if err != nil {
		fmt.Fprintf(errw, "open archive: %v\n", err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()
	sid, err := resolveSession(ctx, st.DB(), pos[0])
	if err != nil {
		fmt.Fprintln(errw, err)
		return 1
	}
	// A search result that gets opened was a useful one. Logged on the way
	// out, after the text is written, so the event can say how many bytes it was.
	cw, by := metrics.NewCountingWriter(out), callerTag(out)
	out = cw
	defer func() { metricsFor(st, errw).OpenedSaving(metrics.Savings{OutB: cw.N(), By: by}, sid) }()
	if _, rel := paths.SplitDocSession(sid); rel != "" {
		return showDoc(ctx, st, sid, rel, out, errw)
	}
	if *find != "" {
		return showFind(ctx, st.DB(), sid, *find, out, errw)
	}
	if *changes {
		return showChanges(ctx, st.DB(), sid, out, errw)
	}
	rows, err := st.DB().QueryContext(ctx, `SELECT r.id, COALESCE(r.uuid,''), COALESCE(r.ts,''), COALESCE(m.role,''), COALESCE(m.text,'')
		FROM messages m JOIN records r ON r.id=m.record_id
		WHERE r.session_id=? AND r.superseded=0 AND m.role IN ('user','assistant')
			AND (m.text<>'' OR EXISTS (SELECT 1 FROM summaries s WHERE s.record_id=r.id AND s.text<>''))
		ORDER BY r.ts, r.id`, sid)
	if err != nil {
		fmt.Fprintf(errw, "show: %v\n", err)
		return 1
	}
	defer rows.Close()
	var msgs []shownMsg
	for rows.Next() {
		var m shownMsg
		if err := rows.Scan(&m.recID, &m.uuid, &m.ts, &m.role, &m.text); err != nil {
			fmt.Fprintf(errw, "show: %v\n", err)
			return 1
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		fmt.Fprintf(errw, "show: %v\n", err)
		return 1
	}
	srows, err := st.DB().QueryContext(ctx, `SELECT s.record_id, s.text FROM summaries s JOIN records r ON r.id=s.record_id
		WHERE r.session_id=? AND r.superseded=0 AND s.text<>'' ORDER BY s.record_id, s.idx`, sid)
	if err != nil {
		fmt.Fprintf(errw, "show: %v\n", err)
		return 1
	}
	defer srows.Close()
	byRec := map[int64][]string{}
	for srows.Next() {
		var id int64
		var txt string
		if err := srows.Scan(&id, &txt); err != nil {
			fmt.Fprintf(errw, "show: %v\n", err)
			return 1
		}
		byRec[id] = append(byRec[id], txt)
	}
	for i := range msgs {
		msgs[i].summaries = byRec[msgs[i].recID]
	}
	if len(msgs) == 0 {
		fmt.Fprintf(errw, "show: no messages for session %s\n", sid)
		return 1
	}
	lo, hi := 0, len(msgs)
	if *around != "" {
		idx := -1
		for i, m := range msgs {
			if m.uuid == *around {
				idx = i
				break
			}
		}
		if idx < 0 {
			// A hit on a record without message text (a tool result, a
			// summary source): centre on the nearest message after it.
			var rid int64
			if st.DB().QueryRowContext(ctx, `SELECT id FROM records WHERE uuid=? AND session_id=? ORDER BY superseded, id LIMIT 1`, *around, sid).Scan(&rid) == nil {
				for i, m := range msgs {
					idx = i
					if m.recID >= rid {
						break
					}
				}
			}
		}
		if idx < 0 {
			fmt.Fprintf(errw, "show: uuid %s has no user/assistant text in session %s\n", *around, sid)
			return 1
		}
		if *n > 0 {
			lo = idx - *n/2
			if lo < 0 {
				lo = 0
			}
			hi = lo + *n
			if hi > len(msgs) {
				hi = len(msgs)
				if lo = hi - *n; lo < 0 {
					lo = 0
				}
			}
		}
	} else if *n > 0 && *n < len(msgs) {
		hi = *n
	}
	for _, m := range msgs[lo:hi] {
		fmt.Fprintf(out, "%s %s [%s]\n", m.ts, m.uuid, m.role)
		if m.text != "" {
			fmt.Fprintf(out, "%s\n", m.text)
		}
		for _, sm := range m.summaries {
			fmt.Fprintf(out, "  [tool output summary] %s\n", snippet(sm, 400))
		}
		fmt.Fprintln(out)
	}
	return 0
}

// showFind prints every record of the session whose indexed tool text
// contains needle, oldest first, with the text around the first match.
func showFind(ctx context.Context, db *sql.DB, sid, needle string, out, errw io.Writer) int {
	rows, err := db.QueryContext(ctx, `SELECT COALESCE(r.ts,''), COALESCE(r.uuid,''), COALESCE(r.type,''), t.text
		FROM tool_fts t JOIN records r ON r.id=t.record_id
		WHERE r.session_id=? AND r.superseded=0 AND instr(t.text, ?) > 0
		ORDER BY (r.ts IS NULL OR r.ts=''), r.ts, r.id`, sid, needle)
	if err != nil {
		fmt.Fprintf(errw, "show: %v\n", err)
		return 1
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var ts, uuid, typ, text string
		if err := rows.Scan(&ts, &uuid, &typ, &text); err != nil {
			fmt.Fprintf(errw, "show: %v\n", err)
			return 1
		}
		i := strings.Index(text, needle)
		lo, hi := max(i-160, 0), min(i+len(needle)+160, len(text))
		fmt.Fprintf(out, "%s %s [%s]\n  %s\n", ts, uuid, typ, strings.ReplaceAll(strings.ToValidUTF8(text[lo:hi], ""), "\n", " "))
		n++
	}
	if err := rows.Err(); err != nil {
		fmt.Fprintf(errw, "show: %v\n", err)
		return 1
	}
	if n == 0 {
		fmt.Fprintf(errw, "show: %q not found in the tool text of session %s\n", needle, sid)
		return 1
	}
	return 0
}

// ownVecDims is the vector size of the own archive, 0 when there is none.
func ownVecDims(st *store.Store) (int, error) {
	if st == nil {
		return 0, nil
	}
	return store.EffectiveVecDims(st.DB())
}

// placeOnMap adds the position of the query and of the hits in the
// two-dimensional map of `vectors`, when an export left its basis beside the
// archive for this embedder; without one the explanation carries no xy and
// nothing is computed.
func placeOnMap(ex *search.Explain, st *store.Store, errw io.Writer) {
	if st == nil {
		return
	}
	dims := len(ex.QueryVec)
	for _, v := range ex.HitVecs {
		dims = len(v)
		break
	}
	if dims == 0 {
		return
	}
	fp, err := scalar(context.Background(), st.DB(), `SELECT value FROM meta WHERE key='embedder_fingerprint'`)
	if err != nil {
		return
	}
	b := vecmap.LoadBasis(st.Path(), fp, dims)
	if b == nil {
		return
	}
	xy := func(v []float32) []float64 {
		if len(v) != dims {
			return nil
		}
		out := make([]float64, b.Out())
		b.Project(v, out)
		for i := range out {
			out[i] = math.Round(out[i]*1e5) / 1e5
		}
		return out[:2]
	}
	ex.QueryXY = xy(ex.QueryVec)
	for i := range ex.Hits {
		ex.Hits[i].XY = xy(ex.HitVecs[ex.Hits[i].Key])
	}
}
