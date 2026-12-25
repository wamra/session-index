package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/wamra/session-index/internal/config"
	"github.com/wamra/session-index/internal/ingest"
	"github.com/wamra/session-index/internal/metrics"
	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/summarize"
)

// status prints the archive's state in the shared index-status/1 form that
// the index-status plugin reads: one index, its pipeline stages with done,
// pending and failed counts, its checks, and what needs attention with the
// command that fixes each. It is read-only and quick: no integrity check, no
// provider call. --detail adds the daily series and the project, kind and
// machine splits the dashboard draws.

const statusSchema = "index-status/1"

type statusStage struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Unit    string `json:"unit"`
	Total   int64  `json:"total"`
	Done    int64  `json:"done"`
	Pending int64  `json:"pending"`
	Failed  int64  `json:"failed"`
	Skipped int64  `json:"skipped,omitempty"` // left out on purpose; not part of Total
}

type statusCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok, warn, fail, info
	Detail string `json:"detail,omitempty"`
}

type statusAttention struct {
	Severity string `json:"severity"` // high, medium, low
	Text     string `json:"text"`
	Command  string `json:"command,omitempty"`
}

type statusLastRun struct {
	Finished string `json:"finished,omitempty"`
	Outcome  string `json:"outcome,omitempty"`
	Summary  string `json:"summary,omitempty"`
}

type statusIndex struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind"`
	Path      string            `json:"path"`
	State     string            `json:"state"` // ok, warn, fail, empty
	SizeBytes int64             `json:"size_bytes"`
	LastRun   *statusLastRun    `json:"last_run,omitempty"`
	Stages    []statusStage     `json:"stages"`
	Counts    map[string]int64  `json:"counts"`
	Checks    []statusCheck     `json:"checks"`
	Attention []statusAttention `json:"attention"`
	// Running lists the jobs that hold a run lock of the archive (see status_running.go).
	Running []statusRunning `json:"running"`
	// Models and Search say how the index's models and its search perform (see status_models.go).
	Models []statusModel        `json:"models,omitempty"`
	Search *metrics.SearchStats `json:"search,omitempty"`
	// Savings says what search, show and the other index calls saved against a fixed baseline (see metrics/savings.go).
	Savings *metrics.SavingsStats `json:"savings,omitempty"`
	// ToolUse says what the archive knows about the tools agents called and what followed calls of the indexes.
	// It is a cached aggregate the enrichment pass refreshes; absent while the archive has no tool calls.
	ToolUse *ingest.ToolUseBlock `json:"tool_use,omitempty"`
	Detail  map[string]any       `json:"detail,omitempty"`
}

type statusDoc struct {
	Schema  string        `json:"schema"`
	Plugin  string        `json:"plugin"`
	Version string        `json:"version"`
	Taken   string        `json:"taken"`
	Indexes []statusIndex `json:"indexes"`
}

func cmdStatus(args []string, out, errw io.Writer) int {
	fs := newFlags("status", errw)
	asJSON := fs.Bool("json", false, "print the index-status/1 JSON")
	detail := fs.Bool("detail", false, "also the daily series and the project, kind and machine splits")
	if _, err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	st, err := openReadOnly("status", errw)
	if err != nil {
		fmt.Fprintf(errw, "open archive: %v\n", err)
		return 1
	}
	defer st.Close()
	ix, err := archiveStatus(context.Background(), st, *detail)
	if err != nil {
		fmt.Fprintf(errw, "status: %v\n", err)
		return 1
	}
	doc := statusDoc{Schema: statusSchema, Plugin: "session-index", Version: version, Taken: nowFn().UTC().Format(time.RFC3339), Indexes: []statusIndex{ix}}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			fmt.Fprintf(errw, "status: %v\n", err)
			return 1
		}
		return 0
	}
	printStatus(out, doc)
	return 0
}

// printStatus is the short text form: one line per stage, then what needs
// attention.
func printStatus(out io.Writer, doc statusDoc) {
	for _, ix := range doc.Indexes {
		fmt.Fprintf(out, "%s: %s (%s, %s)\n", ix.ID, ix.State, ix.Path, humanBytes(ix.SizeBytes))
		for _, s := range ix.Stages {
			fmt.Fprintf(out, "  %-16s %d of %d", s.Label, s.Done, s.Total)
			if s.Pending > 0 {
				fmt.Fprintf(out, ", %d pending", s.Pending)
			}
			if s.Failed > 0 {
				fmt.Fprintf(out, ", %d failed", s.Failed)
			}
			if s.Skipped > 0 {
				fmt.Fprintf(out, ", %d skipped", s.Skipped)
			}
			fmt.Fprintln(out)
		}
		for _, a := range ix.Attention {
			fmt.Fprintf(out, "  %s: %s", a.Severity, a.Text)
			if a.Command != "" {
				fmt.Fprintf(out, " (%s)", a.Command)
			}
			fmt.Fprintln(out)
		}
	}
}

func archiveStatus(ctx context.Context, st *store.Store, detail bool) (statusIndex, error) {
	db := st.DB()
	ix := statusIndex{ID: "sessions", Kind: "sessions", Path: st.Path(), SizeBytes: dbSize(st.Path()), Counts: map[string]int64{},
		Checks: []statusCheck{}, Attention: []statusAttention{}, Running: runningJobs(st.Path())}
	n := func(q string) int64 {
		var v sql.NullInt64
		if err := db.QueryRowContext(ctx, q).Scan(&v); err != nil {
			return 0
		}
		return v.Int64
	}
	for _, t := range []string{"files", "records", "messages", "chunks", "sessions", "assets", "file_changes", "tool_outputs", "summaries"} {
		ix.Counts[t] = n(`SELECT count(*) FROM ` + t)
	}
	chunks := ix.Counts["chunks"]
	embedded := n(`SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at<>'failed'`)
	embFailed := n(`SELECT count(*) FROM chunks WHERE embedded_at='failed'`)
	ix.Counts["chunks_embedded"] = embedded
	c, err := summarize.Count(ctx, db)
	if err != nil {
		return ix, err
	}
	sumPending := int64(c.PendingTool + c.PendingChange + c.PendingAsset)
	ix.Stages = []statusStage{
		{ID: "files", Label: "Transcript files", Unit: "files", Total: ix.Counts["files"], Done: ix.Counts["files"]},
		{ID: "records", Label: "Lines archived", Unit: "lines", Total: ix.Counts["records"], Done: ix.Counts["records"]},
		{ID: "chunks", Label: "Chunks", Unit: "chunks", Total: chunks, Done: chunks},
		{ID: "embedded", Label: "Embedded", Unit: "chunks", Total: chunks, Done: embedded, Pending: chunks - embedded - embFailed, Failed: embFailed},
		{ID: "summarized", Label: "Summarized", Unit: "items", Total: int64(c.Done+c.Failed) + sumPending, Done: int64(c.Done), Pending: sumPending, Failed: int64(c.Failed), Skipped: int64(c.Skipped)},
	}
	ix.Counts["summaries_done"], ix.Counts["summaries_failed"], ix.Counts["summaries_pending"] = int64(c.Done), int64(c.Failed), sumPending
	ix.Counts["summaries_skipped"] = int64(c.Skipped)
	if c.Skipped > 0 {
		ix.Checks = append(ix.Checks, statusCheck{"summaries skipped", "info", fmt.Sprintf("%d binary tool-result files (not text, never summarized)", c.Skipped)})
	}
	if v, _ := scalar(ctx, db, `SELECT COALESCE(max(last_seen),'') FROM files WHERE kind IN ('main','subagent','workflow')`); v != "" {
		ix.LastRun = &statusLastRun{Finished: v, Outcome: "ok", Summary: "last transcript file ingested"}
	}
	pageSize, freePages := n(`PRAGMA page_size`), n(`PRAGMA freelist_count`)
	ix.Counts["free_bytes"] = pageSize * freePages

	e := store.Encryption(st.Path())
	switch {
	case e.Err != nil:
		ix.Checks = append(ix.Checks, statusCheck{"encryption", "warn", e.Err.Error()})
	case e.State == store.FileOpaque && e.Unlocked:
		ix.Checks = append(ix.Checks, statusCheck{"encryption", "ok", "on, key " + shortID(e.KeyID) + ", unlocked"})
	case e.State == store.FileOpaque:
		ix.Checks = append(ix.Checks, statusCheck{"encryption", "warn", "on, locked on this machine"})
		ix.Attention = append(ix.Attention, statusAttention{"medium", "The archive key is locked on this machine.", "session-index unlock"})
	default:
		ix.Checks = append(ix.Checks, statusCheck{"encryption", "info", "off (plaintext archive)"})
		ix.Attention = append(ix.Attention, statusAttention{"low", "The archive is not encrypted.", "session-index encrypt"})
	}
	if _, err := os.Stat(store.MarkerPath(st.Path())); err == nil {
		ix.Attention = append(ix.Attention, statusAttention{"high", "An encrypt or decrypt run is active or was interrupted.", "session-index encrypt --recover"})
	}
	summariesOn := true
	if cfg, err := loadConfig(); err == nil {
		ix.Checks = append(ix.Checks, statusCheck{"preset", "info", cfg.Active.Describe()})
		summariesOn = *cfg.Summarize.Enabled
		ix.Checks = append(ix.Checks, summariesCheck(cfg))
		if emb, err := newEmbedder(cfg, st); err == nil {
			fp, _ := scalar(ctx, db, `SELECT value FROM meta WHERE key='embedder_fingerprint'`)
			if provider.NormalizeFingerprint(fp) == emb.Fingerprint() {
				ix.Checks = append(ix.Checks, statusCheck{"embedder fingerprint", "ok", "matches " + cfg.Embed.Model})
			} else {
				ix.Checks = append(ix.Checks, statusCheck{"embedder fingerprint", "fail", fmt.Sprintf("stored %q, configured %q", fp, emb.Fingerprint())})
				ix.Attention = append(ix.Attention, statusAttention{"high", "The archive was embedded with a different model than the one configured.", "session-index rebuild-derived"})
			}
		}
	}

	if embFailed > 0 || chunks-embedded-embFailed > 0 {
		ix.Attention = append(ix.Attention, statusAttention{"medium", fmt.Sprintf("%d chunks are not embedded yet, %d failed.", chunks-embedded-embFailed, embFailed), "session-index embed"})
		if when, what, ok := lastEmbedComplaint(st.Path()); ok {
			ix.Attention = append(ix.Attention, statusAttention{"medium", fmt.Sprintf("The last embed run (%s) said: %s", when, what), "session-index embed"})
		}
	}
	if c.Failed > 0 {
		ix.Attention = append(ix.Attention, statusAttention{"low", fmt.Sprintf("%d summaries failed.", c.Failed), "session-index summarize --retry-failed"})
	}
	if sumPending > 0 && summariesOn {
		ix.Attention = append(ix.Attention, statusAttention{"low", fmt.Sprintf("%d summaries are waiting for the local model.", sumPending), "session-index summarize"})
	}
	if free := ix.Counts["free_bytes"]; free > 64<<20 && free*50 > ix.SizeBytes {
		ix.Attention = append(ix.Attention, statusAttention{"low", fmt.Sprintf("%s of free pages in the %s archive.", humanBytes(free), humanBytes(ix.SizeBytes)), "session-index vacuum"})
	}
	if ix.LastRun != nil {
		if t, err := time.Parse(time.RFC3339, ix.LastRun.Finished); err == nil && nowFn().Sub(t) > 72*time.Hour {
			ix.Attention = append(ix.Attention, statusAttention{"medium", "Nothing has been archived for over three days: are the hooks firing?", "session-index doctor"})
		}
	}
	switch {
	case ix.Counts["records"] == 0:
		ix.State = "empty"
	case hasSeverity(ix.Attention, "high") || hasStatus(ix.Checks, "fail"):
		ix.State = "fail"
	case hasSeverity(ix.Attention, "medium") || hasStatus(ix.Checks, "warn"):
		ix.State = "warn"
	default:
		ix.State = "ok"
	}
	statusModels(ctx, st, &ix)
	ix.ToolUse = ingest.ReadToolUse(ctx, db)
	if detail {
		ix.Detail = archiveDetail(ctx, db)
	}
	return ix, nil
}

// summariesCheck says whether summarizing is on, and what turned it off or narrowed it.
func summariesCheck(cfg config.Config) statusCheck {
	if !*cfg.Summarize.Enabled {
		if cfg.Active.EnabledFromPreset {
			return statusCheck{"summaries", "info", "off (preset " + cfg.Active.Name + ")"}
		}
		return statusCheck{"summaries", "info", "off (config)"}
	}
	if len(cfg.Summarize.Kinds) > 0 {
		return statusCheck{"summaries", "info", "on, kinds " + strings.Join(cfg.Summarize.Kinds, ", ")}
	}
	return statusCheck{"summaries", "info", "on"}
}

func hasSeverity(a []statusAttention, s string) bool {
	for _, x := range a {
		if x.Severity == s {
			return true
		}
	}
	return false
}

func hasStatus(c []statusCheck, s string) bool {
	for _, x := range c {
		if x.Status == s {
			return true
		}
	}
	return false
}

// archiveDetail is the data behind the dashboard's charts. Every query is
// optional: a failure leaves its key out.
func archiveDetail(ctx context.Context, db *sql.DB) map[string]any {
	d := map[string]any{}
	rows := func(key, q string, cols int) {
		r, err := db.QueryContext(ctx, q)
		if err != nil {
			return
		}
		defer r.Close()
		var out [][]any
		for r.Next() {
			v := make([]any, cols)
			p := make([]any, cols)
			for i := range v {
				p[i] = &v[i]
			}
			if r.Scan(p...) != nil {
				return
			}
			for i, x := range v {
				if b, ok := x.([]byte); ok {
					v[i] = string(b)
				}
			}
			out = append(out, v)
		}
		if r.Err() == nil {
			d[key] = out
		}
	}
	rows("records_by_day", `SELECT substr(ts,1,10), count(*) FROM records WHERE ts IS NOT NULL AND ts<>'' GROUP BY 1 ORDER BY 1`, 2)
	rows("embedded_by_day", `SELECT substr(embedded_at,1,10), count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at<>'failed' GROUP BY 1 ORDER BY 1`, 2)
	rows("summaries_by_day", `SELECT substr(created_at,1,10), count(*) FROM summaries WHERE created_at IS NOT NULL AND `+summarize.StateOf(db).Done+` GROUP BY 1 ORDER BY 1`, 2)
	rows("records_by_hour", `SELECT CAST(strftime('%w',ts) AS INTEGER), CAST(strftime('%H',ts) AS INTEGER), count(*) FROM records WHERE ts IS NOT NULL AND ts<>'' GROUP BY 1,2`, 3)
	rows("sessions_by_kind", `SELECT COALESCE(kind,''), count(*) FROM sessions GROUP BY 1 ORDER BY 2 DESC`, 2)
	rows("sessions_by_profile", `SELECT COALESCE(profile,''), count(*) FROM sessions GROUP BY 1 ORDER BY 2 DESC`, 2)
	rows("chunks_by_kind", `SELECT COALESCE(kind,''), count(*), sum(embedded_at IS NOT NULL AND embedded_at<>'failed') FROM chunks GROUP BY 1 ORDER BY 2 DESC`, 3)
	rows("projects", `SELECT COALESCE(project,''), count(*), COALESCE(sum(message_count),0), COALESCE(min(started),''), COALESCE(max(ended),'') FROM sessions GROUP BY 1 ORDER BY 3 DESC LIMIT 40`, 5)
	rows("project_days", `SELECT COALESCE(s.project,''), substr(r.ts,1,10), count(*) FROM records r JOIN sessions s ON s.session_id=r.session_id WHERE r.ts IS NOT NULL AND r.ts<>'' GROUP BY 1,2`, 3)
	return d
}
