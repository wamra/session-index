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
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/store"
	tokuse "github.com/wamra/session-index/internal/usage"
)

const usageNote = "est. $ = Claude API list price as of " + tokuse.PricingAsOf + " (or the prices in the config: usage prices); a subscription is not billed per token"

// cmdUsage reports token usage and list-price cost from the usage table:
// usage [flags], usage backfill [--full], usage dashboard [--out FILE].
func cmdUsage(args []string, out, errw io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "backfill":
			return usageBackfill(args[1:], out, errw)
		case "dashboard":
			return usageDashboard(args[1:], out, errw)
		case "prices":
			return usagePrices(args[1:], out, errw)
		}
	}
	if _, err := loadConfig(); err != nil {
		fmt.Fprintf(errw, "usage: %v\n", err)
		return 1
	}
	fs := newFlags("usage", errw)
	by := fs.String("by", "model", "group by: "+strings.Join(tokuse.Dims, ", ")+" (comma-separated to combine; \"none\" for totals only)")
	limit := fs.Int("limit", 30, "max groups (0 = all); time groups keep the latest")
	asJSON := fs.Bool("json", false, "print JSON")
	own := fs.Bool("own", false, "only this machine's archive (default: also every peer archive, as search does)")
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
	st, err := openReadOnly("usage", errw)
	if err != nil {
		fmt.Fprintf(errw, "open archive: %v\n", err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()
	usageWarn(ctx, st.DB(), errw)
	recs, archives, err := loadUsage(ctx, st, f, *own, errw)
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
			"by": dims, "groups": groups, "groups_total": all, "total": total, "archives": archives,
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
	if len(archives) > 1 {
		fmt.Fprintf(out, "archives: %s (--own for this machine only)\n", strings.Join(archives, ", "))
	}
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
	if _, err := loadConfig(); err != nil {
		fmt.Fprintf(errw, "usage dashboard: %v\n", err)
		return 1
	}
	fs := newFlags("usage dashboard", errw)
	outPath := fs.String("out", "", "HTML file to write (default: usage-dashboard.html next to the archive)")
	own := fs.Bool("own", false, "only this machine's archive (default: also every peer archive)")
	filter := usageFilterFlags(fs)
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return 2
	}
	f, err := filter()
	if err != nil {
		fmt.Fprintf(errw, "usage dashboard: %v\n", err)
		return 2
	}
	st, err := openReadOnly("usage dashboard", errw)
	if err != nil {
		fmt.Fprintf(errw, "open archive: %v\n", err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()
	usageWarn(ctx, st.DB(), errw)
	recs, _, err := loadUsage(ctx, st, f, *own, errw)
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

// usagePeers lists the peer archives the usage reports add to the own one:
// paths.peers from the config, else every archive next to the profile folder.
func usagePeers() []paths.Peer {
	var peers []paths.Peer
	if list := resolvedPaths().Peers; len(list) > 0 {
		for _, p := range list {
			peers = append(peers, paths.Peer{Name: peerName(p), Path: p})
		}
	} else if own, pdir := ownProfile(); pdir != "" {
		peers = paths.DiscoverPeers(pdir, own)
	}
	return peers
}

func sameFile(a, b string) bool {
	if ra, err := filepath.EvalSymlinks(a); err == nil {
		a = ra
	}
	if rb, err := filepath.EvalSymlinks(b); err == nil {
		b = rb
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// loadUsage reads the usage rows matching f from the own archive and, unless
// ownOnly, from every peer archive (another machine's or profile's). A row
// present in two archives counts once; a peer that cannot be read is skipped
// with a note. archives names what was read, the own archive first.
func loadUsage(ctx context.Context, st *store.Store, f tokuse.Filter, ownOnly bool, errw io.Writer) (recs []tokuse.Rec, archives []string, err error) {
	if recs, err = tokuse.Load(ctx, st.DB(), f); err != nil {
		return nil, nil, err
	}
	ownName, _ := ownProfile()
	if ownName == "" {
		ownName = "own"
	}
	archives = []string{ownName}
	if ownOnly {
		return recs, archives, nil
	}
	type key struct {
		msg, part, session string
	}
	seen := make(map[key]struct{}, len(recs))
	for _, r := range recs {
		seen[key{r.MessageID, r.Part, r.SessionID}] = struct{}{}
	}
	added := false
	for _, p := range usablePeers(usagePeers(), "usage", errw) {
		if sameFile(p.Path, st.Path()) {
			continue
		}
		ps, err := store.OpenReadOnly(p.Path)
		if err != nil {
			fmt.Fprintf(errw, "usage: skipping peer %s (%s): %v\n", p.Name, p.Path, err)
			continue
		}
		// A peer's rows may carry no profile: they take the peer's name, so the
		// profile filter is applied here, after that, not in the query.
		pf := f
		pf.Profile = ""
		more, err := tokuse.Load(ctx, ps.DB(), pf)
		ps.Close()
		if err != nil {
			fmt.Fprintf(errw, "usage: skipping peer %s (%s): %v (it may predate usage tracking: run \"session-index usage backfill\" on that machine)\n", p.Name, p.Path, err)
			continue
		}
		archives = append(archives, p.Name)
		for _, r := range more {
			k := key{r.MessageID, r.Part, r.SessionID}
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			if r.Profile == "" {
				r.Profile = p.Name
			}
			if f.Profile != "" && !strings.Contains(strings.ToLower(r.Profile), strings.ToLower(f.Profile)) {
				continue
			}
			recs = append(recs, r)
			added = true
		}
	}
	if added {
		sort.SliceStable(recs, func(i, j int) bool { return recs[i].TS < recs[j].TS })
	}
	return recs, archives, nil
}

// usagePrices prints the effective price table: the built-in list prices with
// the config's "pricing" section laid over them.
func usagePrices(args []string, out, errw io.Writer) int {
	fs := newFlags("usage prices", errw)
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return 2
	}
	if _, err := loadConfig(); err != nil {
		fmt.Fprintf(errw, "usage prices: %v\n", err)
		return 1
	}
	rows, usGeo, webSearch := tokuse.Prices()
	if *asJSON {
		b, err := json.MarshalIndent(map[string]any{
			"unit": "USD per million tokens", "models": rows, "us_geo_multiplier": usGeo, "web_search_usd": webSearch,
			"built_in_as_of": tokuse.PricingAsOf, "built_in_source": tokuse.PricingSource, "config": configPath(),
		}, "", "  ")
		if err != nil {
			fmt.Fprintf(errw, "usage prices: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, string(b))
		return 0
	}
	num := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintf(tw, "MODEL\tINPUT\tCACHE READ\tCACHE WRITE 5M\tCACHE WRITE 1H\tOUTPUT\tFAST\tSOURCE\t\n")
	for _, r := range rows {
		fast := "-"
		if r.FastMultiplier != 0 {
			fast = "x" + num(r.FastMultiplier)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t\n", r.Model, num(r.Input), num(r.CacheRead), num(r.CacheWrite5m), num(r.CacheWrite1h), num(r.Output), fast, r.Source)
		if lc := r.LongContext; lc != nil {
			fmt.Fprintf(tw, "  over %d prompt tokens\t%s\t%s\t%s\t%s\t%s\t\t\t\n", lc.ThresholdTokens, num(lc.Input), num(lc.CacheRead), num(lc.CacheWrite5m), num(lc.CacheWrite1h), num(lc.Output))
		}
	}
	tw.Flush()
	fmt.Fprintf(out, "US dollars per million tokens. US-only inference: x%s. Web search: $%s per request.\n", num(usGeo), num(webSearch))
	fmt.Fprintf(out, "Built-in prices are the Claude API list prices as of %s (%s).\n", tokuse.PricingAsOf, tokuse.PricingSource)
	fmt.Fprintf(out, "Change or add a model under \"pricing\" in %s, for example:\n", configPath())
	fmt.Fprintln(out, `  "pricing": {"models": {"claude-opus-5-5": {"input": 4, "output": 20, "cache_read": 0.2, "cache_write_5m": 5, "cache_write_1h": 8}}}`)
	return 0
}
