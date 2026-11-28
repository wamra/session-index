package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	tokuse "github.com/wamra/session-index/internal/usage"
)

const usageNote = "est. $ = Claude API list price as of " + tokuse.PricingAsOf + "; a subscription is not billed per token"

// cmdUsage reports token usage and list-price cost from the usage table:
// usage [flags], usage backfill [--full], usage dashboard [--out FILE].
func cmdUsage(args []string, out, errw io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "backfill":
			return usageBackfill(args[1:], out, errw)
		case "dashboard":
			return usageDashboard(args[1:], out, errw)
		}
	}
	fs := newFlags("usage", errw)
	by := fs.String("by", "model", "group by: "+strings.Join(tokuse.Dims, ", ")+" (comma-separated to combine; \"none\" for totals only)")
	limit := fs.Int("limit", 30, "max groups (0 = all); time groups keep the latest")
	asJSON := fs.Bool("json", false, "print JSON")
	filter := usageFilterFlags(fs)
	if pos, err := parseInterspersed(fs, args); err != nil || len(pos) > 0 {
		if err == nil {
			fmt.Fprintf(errw, "usage: unexpected argument %q\n", pos[0])
		}
		return 2
	}
	f, err := filter()
	if err != nil {
		fmt.Fprintf(errw, "usage: %v\n", err)
		return 2
	}
	var dims []string
	if *by != "" && *by != "none" {
		for _, d := range strings.Split(*by, ",") {
			dims = append(dims, strings.TrimSpace(d))
		}
	}
	st, err := openStore()
	if err != nil {
		fmt.Fprintf(errw, "open archive: %v\n", err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()
	usageWarn(ctx, st.DB(), errw)
	recs, err := tokuse.Load(ctx, st.DB(), f)
	if err != nil {
		fmt.Fprintf(errw, "usage: %v\n", err)
		return 1
	}
	groups, total, err := tokuse.Aggregate(recs, dims)
	if err != nil {
		fmt.Fprintf(errw, "usage: %v\n", err)
		return 2
	}
	all := len(groups)
	if *limit > 0 && len(groups) > *limit {
		if len(dims) > 0 && (dims[0] == "day" || dims[0] == "week" || dims[0] == "month") {
			groups = groups[len(groups)-*limit:]
		} else {
			groups = groups[:*limit]
		}
	}
	if *asJSON {
		if groups == nil {
			groups = []tokuse.Group{}
		}
		b, err := json.MarshalIndent(map[string]any{
			"by": dims, "groups": groups, "groups_total": all, "total": total,
			"pricing_as_of": tokuse.PricingAsOf, "pricing_source": tokuse.PricingSource, "note": usageNote,
		}, "", "  ")
		if err != nil {
			fmt.Fprintf(errw, "usage: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, string(b))
		return 0
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', tabwriter.AlignRight)
	head := strings.ToUpper(strings.Join(dims, " | "))
	if head == "" {
		head = "TOTAL"
	}
	fmt.Fprintf(tw, "%s\tREQUESTS\tINPUT\tCACHE READ\tCACHE WRITE\tOUTPUT\tHIT\tEST. $\t\n", head)
	row := func(key string, t tokuse.Totals) {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%s\t%.0f%%\t%s\t\n", key, t.Requests, humanTokens(t.Input), humanTokens(t.CacheRead),
			humanTokens(t.CacheWrite5m+t.CacheWrite1h), humanTokens(t.Output), 100*t.CacheHitRate, humanUSD(t.Cost))
	}
	for _, g := range groups {
		key := g.Key
		if len(dims) == 1 && dims[0] == "session" {
			key = shortID(g.Key) + " " + snippet(g.Label, 48)
		} else if len(dims) == 1 && dims[0] == "project" {
			key = shortProject(g.Key)
		}
		row(key, g.Totals)
	}
	if len(dims) > 0 {
		row("total", total)
	} else {
		row("all", total)
	}
	tw.Flush()
	if all > len(groups) {
		fmt.Fprintf(out, "(%d of %d groups shown; --limit 0 for all)\n", len(groups), all)
	}
	if total.UnpricedTokens > 0 {
		fmt.Fprintf(out, "%s tokens are from models without a known list price and are not in est. $\n", humanTokens(total.UnpricedTokens))
	}
	fmt.Fprintf(out, "%d sessions; %s\n", total.Sessions, usageNote)
	return 0
}

// usageFilterFlags registers the filter flags shared by the report and the
// dashboard and returns a function that builds the filter after parsing.
func usageFilterFlags(fs *flag.FlagSet) func() (tokuse.Filter, error) {
	since := fs.String("since", "", "only usage since 7d, 24h or YYYY-MM-DD")
	until := fs.String("until", "", "only usage before YYYY-MM-DD (or 7d, 24h ago)")
	project := fs.String("project", "", "only sessions whose project contains this")
	model := fs.String("model", "", "only models containing this")
	kind := fs.String("kind", "", "only transcripts of this kind: main, subagent or workflow")
	session := fs.String("session", "", "only this session (id or unique prefix)")
	profile := fs.String("profile", "", "only this profile")
	agent := fs.String("agent", "", "only this agent type (\"main\" for the main thread)")
	return func() (tokuse.Filter, error) {
		f := tokuse.Filter{Project: *project, Model: *model, Kind: *kind, Session: *session, Profile: *profile, Agent: *agent}
		var err error
		now := time.Now()
		if f.Since, err = parseSince(*since, now); err != nil {
			return f, err
		}
		if f.Until, err = parseSince(*until, now); err != nil {
			return f, fmt.Errorf("invalid --until %q (want 7d, 24h or YYYY-MM-DD)", *until)
		}
		return f, nil
	}
}

// usageWarn notes on errw when the archive predates the usage table.
func usageWarn(ctx context.Context, db *sql.DB, errw io.Writer) {
	if need, err := tokuse.NeedsBackfill(ctx, db); err == nil && need {
		fmt.Fprintln(errw, "usage: this archive has history from before usage tracking; run \"session-index usage backfill\" once to include it")
	}
}

func usageBackfill(args []string, out, errw io.Writer) int {
	fs := newFlags("usage backfill", errw)
	full := fs.Bool("full", false, "re-read every archived line instead of only the lines not read yet")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return 2
	}
	st, err := openStore()
	if err != nil {
		fmt.Fprintf(errw, "open archive: %v\n", err)
		return 1
	}
	defer closeWriter(st, errw)
	start := time.Now()
	res, err := tokuse.Backfill(context.Background(), st.DB(), *full, func(n int64) {
		if n%20000 == 0 {
			fmt.Fprintf(errw, "usage backfill: %d lines\n", n)
		}
	})
	if err != nil {
		fmt.Fprintf(errw, "usage backfill: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "usage backfill: read %d assistant lines in %s; usage table has %d rows\n", res.Lines, time.Since(start).Round(time.Millisecond), res.Rows)
	return 0
}

func usageDashboard(args []string, out, errw io.Writer) int {
	fs := newFlags("usage dashboard", errw)
	outPath := fs.String("out", "", "HTML file to write (default: usage-dashboard.html next to the archive)")
	filter := usageFilterFlags(fs)
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return 2
	}
	f, err := filter()
	if err != nil {
		fmt.Fprintf(errw, "usage dashboard: %v\n", err)
		return 2
	}
	st, err := openStore()
	if err != nil {
		fmt.Fprintf(errw, "open archive: %v\n", err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()
	usageWarn(ctx, st.DB(), errw)
	recs, err := tokuse.Load(ctx, st.DB(), f)
	if err != nil {
		fmt.Fprintf(errw, "usage dashboard: %v\n", err)
		return 1
	}
	page, err := tokuse.Dashboard(recs, time.Now())
	if err != nil {
		fmt.Fprintf(errw, "usage dashboard: %v\n", err)
		return 1
	}
	p := *outPath
	if p == "" {
		p = filepath.Join(filepath.Dir(st.Path()), "usage-dashboard.html")
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		fmt.Fprintf(errw, "usage dashboard: %v\n", err)
		return 1
	}
	// The page names sessions and projects: keep it private to the owner.
	if err := os.WriteFile(p, page, 0o600); err != nil {
		fmt.Fprintf(errw, "usage dashboard: %v\n", err)
		return 1
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	fmt.Fprintf(out, "%s\n", p)
	return 0
}

var projectHome = regexp.MustCompile(`^-Users-[^-]+-?|^-home-[^-]+-?`)

// shortProject trims the home-directory prefix of an encoded project name and
// keeps the tail of a long one.
func shortProject(p string) string {
	s := projectHome.ReplaceAllString(p, "")
	if s == "" {
		s = "~"
	}
	if r := []rune(s); len(r) > 44 {
		s = "…" + string(r[len(r)-43:])
	}
	return s
}

func humanTokens(n int64) string {
	switch a := float64(n); {
	case n >= 1e9:
		return fmt.Sprintf("%.2fB", a/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.1fM", a/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.1fK", a/1e3)
	}
	return fmt.Sprint(n)
}

func humanUSD(v float64) string {
	if v >= 100 {
		return fmt.Sprintf("$%.0f", v)
	}
	return fmt.Sprintf("$%.2f", v)
}
