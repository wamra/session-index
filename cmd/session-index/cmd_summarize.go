package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/wamra/session-index/internal/config"
	"github.com/wamra/session-index/internal/embed"
	"github.com/wamra/session-index/internal/ingest"
	"github.com/wamra/session-index/internal/metrics"
	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/summarize"
)

func cmdSummarize(args []string, out, errw io.Writer) int {
	sig, stop := signalContext()
	defer stop()
	return interrupted(sig, summarizeRun(sig, args, out, errw))
}

func summarizeRun(sig context.Context, args []string, out, errw io.Writer) int {
	fs := newFlags("summarize", errw)
	maxN := fs.Int("max", 0, "stop after about N summaries (0 = all pending)")
	budget := fs.Duration("budget", manualSummarizeBudget(), "stop after this long (0 = no limit)")
	ignoreBacklog := fs.Bool("ignore-backlog", false, "summarize even while chunks are waiting to be embedded")
	model := fs.String("model", "", "summarizer model (default: summarize.model from the config)")
	parallel := fs.Int("parallel", defaultSummarizeParallel, "concurrent requests")
	kinds := fs.String("kind", "", "restrict to tool, change or asset (comma separated; default all)")
	retry := fs.Bool("retry-failed", false, "first delete parked failures (all, or only the reason given as an argument, e.g. timeout) so they are retried")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 1 || (len(pos) == 1 && !*retry) {
		fmt.Fprintln(errw, "summarize: usage: summarize [flags] [--retry-failed [REASON]]")
		return 2
	}
	var ks []string
	for _, k := range strings.Split(*kinds, ",") {
		if k = strings.TrimSpace(k); k != "" {
			if k != summarize.KindTool && k != summarize.KindChange && k != summarize.KindAsset {
				fmt.Fprintf(errw, "summarize: unknown --kind %q (tool, change, asset)\n", k)
				return 2
			}
			ks = append(ks, k)
		}
	}
	st, err := openStoreStrict()
	if err != nil {
		fmt.Fprintf(errw, "open archive: %v\n", err)
		return 1
	}
	defer closeWriter(st, errw)
	if *retry {
		reason := ""
		if len(pos) == 1 {
			reason = pos[0]
		}
		n, err := summarize.RetryFailed(sig, st.DB(), reason)
		if err != nil {
			fmt.Fprintf(errw, "summarize: retry-failed: %v\n", err)
			return 1
		}
		fmt.Fprintf(out, "retry-failed: removed %d parked failures\n", n)
	}
	if _, err := ingest.BackfillExtras(sig, st); err != nil {
		fmt.Fprintf(errw, "summarize: backfill: %v\n", err)
		return 1
	}
	o := summarize.Opts{Max: *maxN, Parallel: *parallel, Kinds: ks}
	if !*ignoreBacklog {
		o.Backlog = embedBacklog(st)
	}
	return runSummarize(sig, st, o, *model, *budget, true, out, errw)
}

// manualSummarizeBudget bounds a `summarize` run that names no --budget, so a
// forgotten run cannot hold the model server for hours. SESSION_INDEX_SUMMARIZE_BUDGET
// wins over the preset's value (10 minutes unless the preset says otherwise).
func manualSummarizeBudget() time.Duration {
	if v := os.Getenv("SESSION_INDEX_SUMMARIZE_BUDGET"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	if cfg, err := loadConfig(); err == nil {
		return cfg.Active.ManualSummarizeBudget()
	}
	return config.PresetInfo{}.ManualSummarizeBudget()
}

// embedBacklog is summarize.Opts.Backlog: embedding comes before summarizing,
// so a run stops while transcript chunks are waiting for their vectors.
func embedBacklog(st *store.Store) func(context.Context) (int, error) {
	return func(ctx context.Context) (int, error) { return embed.SourcePending(ctx, st) }
}

// defaultSummarizeParallel is the measured best concurrency.
const defaultSummarizeParallel = 1

// runSummarize takes summarize.lock, runs the queue and reports. With strict
// false (hook and sweep contexts) an unreachable provider is not an error.
// A non-empty model overrides the configured summarize.model.
func runSummarize(sig context.Context, st *store.Store, o summarize.Opts, model string, budget time.Duration, strict bool, out, errw io.Writer) int {
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(errw, "summarize: %v\n", err)
		return 1
	}
	if !*cfg.Summarize.Enabled {
		if cfg.Active.EnabledFromPreset {
			fmt.Fprintf(errw, "summarize: disabled by the %s preset (%s); set summarize.enabled to true in %s, or preset to custom; no model was called\n", cfg.Active.Name, cfg.Active.Describe(), configPath())
			return 0
		}
		fmt.Fprintln(errw, "summarize: disabled (summarize.enabled is false in the config)")
		return 0
	}
	sum, err := newSummarizer(cfg, model)
	if err != nil {
		fmt.Fprintf(errw, "summarize: %v\n", err)
		return 1
	}
	if m := cfg.Summarize.MaxItemsPerRun; m > 0 && (o.Max == 0 || o.Max > m) {
		o.Max = m
	}
	o.MaxTokens = cfg.Summarize.MaxTokens
	o.MaxInputChars = cfg.Summarize.MaxInputChars
	o.MaxPerDay, _ = cfg.Summarize.DailyCap()
	if len(o.Kinds) == 0 {
		ks, err := summarize.KindsFromConfig(cfg.Summarize.Kinds)
		if err != nil {
			fmt.Fprintf(errw, "summarize: %v\n", err)
			return 1
		}
		o.Kinds = ks
	}
	lk, err := summarize.TryLock(st)
	if err != nil {
		if errors.Is(err, summarize.ErrLocked) {
			fmt.Fprintln(errw, "summarize: another summarize is running")
			return 0
		}
		fmt.Fprintf(errw, "summarize: %v\n", err)
		return 1
	}
	defer lk.Release()
	// The model is checked, and loaded when it is cold, before the budget starts:
	// the load is not charged to it. A run with nothing to do loads nothing.
	if todo, err := summarize.AnyPending(sig, st, o); err == nil && todo {
		wu := cfg.Warmup
		gerr := provider.Gate(sig, sum, wu.Mode, time.Duration(wu.TimeoutS)*time.Second, sumModelName(cfg, model), sumEndpoint(cfg.Summarize))
		if gerr != nil {
			return summarizeStopped(gerr, cfg, strict, errw)
		}
	}
	ctx := sig
	if budget > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, budget)
		defer cancel()
	}
	start := time.Now()
	stats, err := summarize.Run(metrics.With(ctx, metricsFor(st, errw)), st, sum, o)
	el := time.Since(start)
	rate := 0.0
	if el > 0 {
		rate = float64(stats.Done+stats.Failed) / el.Seconds()
	}
	fmt.Fprintf(out, "summarized %d items (%d failed) in %s: %.2f items/s (parallel %d, model %s)\n",
		stats.Done, stats.Failed, el.Round(10*time.Millisecond), rate, max(o.Parallel, 1), sum.Fingerprint())
	var capErr *summarize.ErrDailyCap
	var backlog *summarize.ErrBacklog
	switch {
	// A budget that runs out while the database is being read surfaces as the
	// driver's "interrupted", not as the deadline: the context says which it was.
	case errors.Is(err, context.DeadlineExceeded), err != nil && budget > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded):
		fmt.Fprintf(out, "summarize: stopped at the budget of %s; remaining items stay pending (run again, or --budget 0 for no limit)\n", budget)
		return 0
	case err == nil, errors.Is(err, context.Canceled):
		return 0
	case errors.As(err, &backlog):
		fmt.Fprintf(out, "summarize: stopped, %v; embedding comes first (run `session-index embed`, or pass --ignore-backlog)\n", backlog)
		return 0
	case errors.As(err, &capErr):
		fmt.Fprintf(out, "summarize: %v (summarize.max_items_per_day)\n", capErr)
		return 0
	default:
		return summarizeStopped(err, cfg, strict, errw)
	}
}

// sumModelName is the model a run uses: the --model override, else summarize.model.
func sumModelName(cfg config.Config, override string) string {
	if override != "" {
		return override
	}
	return cfg.Summarize.Model
}

// summarizeStopped reports why a run ended on a provider failure and returns the
// exit code. A server that is unreachable, a model it does not have and a load
// that did not finish leave every item pending and are an error only when strict.
func summarizeStopped(err error, cfg config.Config, strict bool, errw io.Writer) int {
	var missing *provider.MissingError
	var warmErr *provider.WarmError
	switch {
	case errors.Is(err, provider.ErrAuth):
		fmt.Fprintf(errw, "summarize: %s; remaining items stay pending\n", authLine(err, cfg.Summarize.Provider, cfg.Summarize.BaseURL, cfg.Summarize.APIKeyEnv))
		return 1
	case errors.As(err, &missing):
		fmt.Fprintf(errw, "summarize: model %s is not installed at %s; remaining items stay pending\n", missing.Model, missing.Where)
	case errors.As(err, &warmErr):
		fmt.Fprintf(errw, "warning: summarize: %v (server reachable, warmup.timeout_s is %d); remaining items stay pending\n", warmErr, cfg.Warmup.TimeoutS)
	case summarize.Down(err):
		fmt.Fprintf(errw, "summarize: %s unreachable at %s (%v); remaining items stay pending\n", cfg.Summarize.Provider, sumEndpoint(cfg.Summarize), err)
	default:
		fmt.Fprintf(errw, "summarize: %v\n", err)
		return 1
	}
	if strict {
		return 1
	}
	return 0
}
