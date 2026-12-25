package main

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"

	"github.com/wamra/session-index/internal/metrics"
	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/summarize"
)

// The models block of index-status/1: one entry per model and stage, saying
// what the model made (from the archive) and how fast it ran (from the metrics
// log, absent until a run was measured), and one search entry saying which
// route answered searches and whether results were opened. The shape is the
// same in session-index, code-index and specs-index.

type statusModelItems struct {
	Total   int64 `json:"total"`
	Done    int64 `json:"done"`
	Pending int64 `json:"pending"`
	Failed  int64 `json:"failed"`
}

type statusModel struct {
	Stage   string `json:"stage"` // embed | summarize
	Label   string `json:"label"`
	Model   string `json:"model"`   // the fingerprint the index records
	Current bool   `json:"current"` // the configured model; false: an earlier one whose work is still in the index
	Unit    string `json:"unit"`
	// Items is what this model made, counted in the index. Pending counts only
	// for the current model.
	Items          statusModelItems    `json:"items"`
	FailureReasons [][]any             `json:"failure_reasons,omitempty"` // [reason, count], most frequent first
	ByDay          [][]any             `json:"by_day,omitempty"`          // [day, items made]
	Speed          *metrics.ModelStats `json:"speed"`                     // null: nothing measured yet
}

// statusModels fills ix.Models and ix.Search. Every part is optional: a query
// or a log that cannot be read leaves its part out.
func statusModels(ctx context.Context, st *store.Store, ix *statusIndex) {
	db := st.DB()
	sum, _ := metrics.Read(filepath.Dir(st.Path()))
	ix.Search = sum.Search
	if sv, err := metrics.ReadSavings(filepath.Dir(st.Path())); err == nil {
		ix.Savings = sv
	}
	speed := func(stage, model string) *metrics.ModelStats {
		for i := range sum.Models {
			if m := &sum.Models[i]; m.Stage == stage && m.Model == model {
				return m
			}
		}
		return nil
	}
	stage := func(id string) statusStage {
		for _, s := range ix.Stages {
			if s.ID == id {
				return s
			}
		}
		return statusStage{}
	}
	cfg, cfgErr := loadConfig()

	// Embedding: one model per archive, named by the stored fingerprint.
	fp, _ := scalar(ctx, db, `SELECT value FROM meta WHERE key='embedder_fingerprint'`)
	fp = provider.NormalizeFingerprint(fp)
	if e := stage("embedded"); fp != "" || e.Total > 0 {
		m := statusModel{Stage: metrics.StageEmbed, Label: "Embedding", Model: fp, Current: true, Unit: "chunks",
			Items: statusModelItems{e.Total, e.Done, e.Pending, e.Failed}, Speed: speed(metrics.StageEmbed, fp)}
		if cfgErr == nil {
			if emb, err := newEmbedder(cfg, st); err == nil && emb.Fingerprint() != fp {
				m.Current = false // the check "embedder fingerprint" says what to do
			}
		}
		m.ByDay = dayRows(ctx, db, `SELECT substr(embedded_at,1,10), count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at<>'failed' GROUP BY 1 ORDER BY 1`)
		ix.Models = append(ix.Models, m)
	}

	// Summaries: every model that wrote one, the configured one first.
	current := ""
	if cfgErr == nil {
		if s, err := newSummarizer(cfg, ""); err == nil {
			current = s.Fingerprint()
		}
	}
	s := stage("summarized")
	done := map[string]int64{}
	var order []string
	state := summarize.StateOf(db)
	if rows, err := db.QueryContext(ctx, `SELECT COALESCE(model,''), count(*) FROM summaries WHERE `+state.Done+` GROUP BY 1 ORDER BY 2 DESC`); err == nil {
		for rows.Next() {
			var model string
			var n int64
			if rows.Scan(&model, &n) == nil {
				done[model] = n
				order = append(order, model)
			}
		}
		rows.Close()
	}
	if _, ok := done[current]; !ok && current != "" && (s.Pending > 0 || len(order) == 0 && s.Total > 0) {
		order = append([]string{current}, order...)
	}
	var reasons [][]any
	if rows, err := db.QueryContext(ctx, `SELECT `+state.Reason+`, count(*) FROM summaries WHERE `+state.Failed+` GROUP BY 1 ORDER BY 2 DESC LIMIT 8`); err == nil {
		for rows.Next() {
			var reason string
			var n int64
			if rows.Scan(&reason, &n) == nil {
				reasons = append(reasons, []any{reason, n})
			}
		}
		rows.Close()
	}
	for _, model := range order {
		m := statusModel{Stage: metrics.StageSummarize, Label: "Summaries", Model: model, Current: model == current, Unit: "items",
			Items: statusModelItems{Total: done[model], Done: done[model]}, Speed: speed(metrics.StageSummarize, model)}
		if m.Current {
			// What is waiting or failed is the configured model's to do.
			m.Items.Pending, m.Items.Failed = s.Pending, s.Failed
			m.Items.Total += s.Pending + s.Failed
			m.FailureReasons = reasons
		}
		m.ByDay = dayRows(ctx, db, `SELECT substr(created_at,1,10), count(*) FROM summaries WHERE created_at IS NOT NULL AND model = ? AND `+state.Done+` GROUP BY 1 ORDER BY 1`, model)
		ix.Models = append(ix.Models, m)
	}
	// Failures with no current model row to carry them (the configured model wrote nothing yet and nothing waits).
	if len(reasons) > 0 && !hasCurrent(ix.Models, metrics.StageSummarize) && len(order) > 0 {
		for i := range ix.Models {
			if ix.Models[i].Stage == metrics.StageSummarize {
				ix.Models[i].Items.Failed, ix.Models[i].FailureReasons = s.Failed, reasons
				ix.Models[i].Items.Total += s.Failed
				break
			}
		}
	}
}

func hasCurrent(ms []statusModel, stage string) bool {
	for _, m := range ms {
		if m.Stage == stage && m.Current {
			return true
		}
	}
	return false
}

// dayRows runs a [day, count] query; nil when it fails. Rows without a day
// (a timestamp that is not a date) are left out.
func dayRows(ctx context.Context, db *sql.DB, q string, args ...any) [][]any {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out [][]any
	for rows.Next() {
		var day sql.NullString
		var n int64
		if rows.Scan(&day, &n) != nil {
			return nil
		}
		if len(day.String) == 10 && strings.Count(day.String, "-") == 2 {
			out = append(out, []any{day.String, n})
		}
	}
	return out
}
