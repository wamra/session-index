package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wamra/session-index/internal/catchup"
	"github.com/wamra/session-index/internal/embed"
	"github.com/wamra/session-index/internal/summarize"
)

// catchupSignals reads the machine state for the idle gate (tests replace it).
var catchupSignals = catchup.SystemSignals

// catchupPoll is how often a running catch-up re-checks battery and user
// activity (tests shorten it).
var catchupPoll = 15 * time.Second

const (
	// defaultCatchupBudget is the whole run: sweep, embed, summarize. It
	// matches the default 30 minute schedule, so one run ends about when the
	// next one is due.
	defaultCatchupBudget = 30 * time.Minute
	catchupMaxLoad       = 0.7
	catchupMinIdle       = 2 * time.Minute
	// Summaries are produced in slices so the gate can be checked between them.
	catchupSliceItems  = 10
	catchupSliceBudget = 5 * time.Minute
)

var summarizedLine = regexp.MustCompile(`summarized (\d+) items \((\d+) failed\)`)

// summariesOff says why a catch-up leaves the summarize step out ("" when summaries are on).
func summariesOff() (string, error) {
	cfg, err := loadConfig()
	if err != nil {
		return "", err
	}
	if *cfg.Summarize.Enabled {
		return "", nil
	}
	if cfg.Active.EnabledFromPreset {
		return fmt.Sprintf("summaries are off (%s preset)", cfg.Active.Name), nil
	}
	return "summaries are off (summarize.enabled is false)", nil
}

func cmdCatchUp(args []string, out, errw io.Writer) int {
	sigCtx, stop := signalContext()
	defer stop()
	return interrupted(sigCtx, catchUpCmd(sigCtx, args, out, errw))
}

func catchUpCmd(sigCtx context.Context, args []string, out, errw io.Writer) int {
	fs := newFlags("catch-up", errw)
	budget := fs.Duration("budget", defaultCatchupBudget, "stop after this long in total (0 = no limit)")
	maxLoad := fs.Float64("max-load", catchupMaxLoad, "do not start while the 1-minute load average per CPU is above this")
	force := fs.Bool("force", false, "skip the idle gate (battery, load, user activity), also during the run")
	dry := fs.Bool("dry-run", false, "say what would run; change nothing")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 0 || *maxLoad <= 0 || *budget < 0 {
		fmt.Fprintln(errw, "catch-up: usage: catch-up [--budget 30m] [--max-load 0.7] [--force] [--dry-run]")
		return 2
	}
	dir := filepath.Dir(dbPath())
	sig := catchupSignals()
	lim := catchup.Limits{MaxLoad: *maxLoad, MinIdle: catchupMinIdle}
	gate := catchup.Decision{Run: true}
	if !*force {
		gate = sig.Check(lim)
	}
	if *dry {
		return catchUpDryRun(*budget, *force, gate, out, errw)
	}
	if !gate.Run {
		o := catchup.Outcome{Time: time.Now(), Result: "skipped", Detail: gate.Reason}
		fmt.Fprintf(out, "catch-up: skipped: %s\n", gate.Reason)
		recordCatchUp(dir, o, "")
		return 0
	}
	return catchUpRun(sigCtx, dir, *budget, *force, sig, lim, out, errw)
}

func catchUpDryRun(budget time.Duration, force bool, gate catchup.Decision, out, errw io.Writer) int {
	fmt.Fprintln(out, "catch-up (dry run: nothing is changed or recorded)")
	switch {
	case force:
		fmt.Fprintln(out, "gate: bypassed by --force")
	case gate.Run:
		fmt.Fprintln(out, "gate: open (not on battery, load low, user idle; unreadable signals count as passed)")
	default:
		fmt.Fprintf(out, "gate: would skip, %s\n", gate.Reason)
	}
	fmt.Fprintf(out, "budget: %s in total\n", budget)
	fmt.Fprintf(out, "sweep: would look for new transcripts in %s\n", defaultRoot())
	st, err := openReadOnly("catch-up", io.Discard)
	if err != nil {
		fmt.Fprintf(out, "embed: %v\n", err)
	} else {
		defer st.Close()
		if n, err := embed.ChunksPending(context.Background(), st); err == nil {
			fmt.Fprintf(out, "embed: %d chunks waiting to be embedded\n", n)
		}
	}
	off, err := summariesOff()
	switch {
	case err != nil:
		fmt.Fprintf(errw, "catch-up: %v\n", err)
		return 1
	case off != "":
		fmt.Fprintf(out, "summarize: skipped, %s\n", off)
	default:
		fmt.Fprintln(out, "summarize: would run for the time left, once nothing waits to be embedded")
	}
	return 0
}

// recordCatchUp writes catchup.last and appends to catchup.log (extra is the
// captured output of the run, indented under the record).
func recordCatchUp(dir string, o catchup.Outcome, extra string) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	_ = catchup.WriteLast(dir, o)
	text := o.Line()
	for _, l := range strings.Split(strings.TrimRight(extra, "\n"), "\n") {
		if l != "" {
			text += "  " + l + "\n"
		}
	}
	_ = catchup.AppendLog(dir, text)
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return l
}

func catchUpRun(sigCtx context.Context, dir string, budget time.Duration, force bool, sig catchup.Signals, lim catchup.Limits, out, errw io.Writer) int {
	start := time.Now()
	_ = os.MkdirAll(dir, 0o755)
	_ = catchup.CapFile(filepath.Join(dir, catchup.StdoutName))
	var logBuf, errBuf bytes.Buffer
	w := io.MultiWriter(out, &logBuf)
	ew := io.MultiWriter(errw, &errBuf)
	var errs, notes []string
	embedded, summarized := 0, 0

	bctx := sigCtx
	cancel := func() {}
	if budget > 0 {
		bctx, cancel = context.WithTimeout(bctx, budget)
	}
	defer cancel()
	ctx, stopWatch := bctx, func() string { return "" }
	if !force {
		ctx, stopWatch = catchup.Watch(bctx, sig, lim, catchupPoll)
	}

	finish := func() int {
		reason := stopWatch()
		o := catchup.Outcome{Time: start, Result: "ran", Duration: time.Since(start), Embedded: embedded, Summarized: summarized, Errors: strings.Join(errs, "; ")}
		switch {
		case len(errs) > 0:
			o.Result = "error"
		}
		var parts []string
		if embedded > 0 {
			parts = append(parts, fmt.Sprintf("embedded %d chunks", embedded))
		}
		if summarized > 0 {
			parts = append(parts, fmt.Sprintf("summarized %d items", summarized))
		}
		if reason != "" {
			parts = append(parts, "stopped early: "+reason)
		} else if bctx.Err() != nil {
			parts = append(parts, fmt.Sprintf("stopped at the budget of %s", budget))
		}
		parts = append(parts, notes...)
		if len(parts) == 0 {
			parts = []string{"nothing to do"}
		} else if embedded == 0 && summarized == 0 && reason == "" && bctx.Err() == nil && len(notes) > 0 {
			parts = append([]string{"nothing to do"}, parts...)
		}
		o.Detail = strings.Join(parts, "; ")
		fmt.Fprintf(w, "catch-up: %s: %s\n", o.Result, o.Detail)
		if o.Errors != "" {
			fmt.Fprintf(errw, "catch-up: %s\n", o.Errors)
		}
		recordCatchUp(dir, o, logBuf.String()+errBuf.String())
		if o.Result == "error" {
			return 1
		}
		return 0
	}

	// 1. new transcripts, when there is a transcripts folder
	if root := defaultRoot(); dirExists(root) {
		var sb bytes.Buffer
		if code := cmdSweep(nil, &sb, ew); code != 0 {
			errs = append(errs, fmt.Sprintf("sweep failed (exit %d): %s", code, firstLine(errBuf.String())))
		}
		w.Write(sb.Bytes())
	} else {
		fmt.Fprintf(w, "sweep: no transcripts folder at %s, skipped\n", root)
	}
	if ctx.Err() != nil {
		return finish()
	}

	st, err := openStoreStrict()
	if err != nil {
		errs = append(errs, fmt.Sprintf("open archive: %v", err))
		return finish()
	}
	defer closeWriter(st, errw)

	// 2. embed everything pending (oldest first, as every embed run does)
	enrich(ctx, st, w, ew)
	before, _ := embed.ChunksPending(context.Background(), st)
	mark := errBuf.Len()
	code, locked := drainLocked(ctx, st, 128, false, w, ew)
	after, _ := embed.ChunksPending(context.Background(), st)
	embedded = max(before-after, 0)
	switch {
	case locked:
		notes = append(notes, "another embed is running, left it alone")
	case code != 0:
		errs = append(errs, "embed: "+firstLine(errBuf.String()[mark:]))
	case errBuf.Len() > mark:
		notes = append(notes, "warning: "+firstLine(errBuf.String()[mark:]))
	}

	// 3. summarize with the time left, in slices so the gate is checked between them
	off, err := summariesOff()
	switch {
	case err != nil:
		errs = append(errs, err.Error())
		return finish()
	case off != "":
		fmt.Fprintf(w, "summarize: skipped, %s\n", off)
		notes = append(notes, off)
	case code == 0 && !locked:
		for ctx.Err() == nil {
			slice := catchupSliceBudget
			if budget > 0 {
				left := budget - time.Since(start)
				if left <= 0 {
					break
				}
				slice = min(slice, left)
			}
			var sb, se bytes.Buffer
			c := runSummarize(bctx, st, summarize.Opts{Max: catchupSliceItems, Parallel: defaultSummarizeParallel, Backlog: embedBacklog(st)}, "", slice, false, &sb, &se)
			w.Write(sb.Bytes())
			ew.Write(se.Bytes())
			if c != 0 {
				errs = append(errs, "summarize: "+firstLine(se.String()))
				break
			}
			n := 0
			if m := summarizedLine.FindStringSubmatch(sb.String()); m != nil {
				n, _ = strconv.Atoi(m[1])
			}
			summarized += n
			if n == 0 {
				break
			}
		}
		if summarized > 0 && ctx.Err() == nil {
			// the new summaries are searchable once they are embedded
			drainLocked(ctx, st, 128, false, w, ew)
		}
	}
	return finish()
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
