package usage

import (
	"regexp"
	"strings"
)

// PricingAsOf is the date the list prices below were copied from PricingSource.
const (
	PricingAsOf   = "2026-11-26"
	PricingSource = "https://platform.claude.com/docs/en/about-claude/pricing"
)

// rate is USD per million tokens.
type rate struct{ in, write5m, write1h, read, out float64 }

// rates is the first-party API list price of each model, keyed by the
// normalized model id (see Normalize). Every figure is copied from the pricing
// page; none is derived from a multiplier, because cache-read multipliers
// differ by model.
var rates = map[string]rate{
	"claude-fable-5-2":  {8, 10, 16, 0.20, 40},
	"claude-mythos-5-2": {8, 10, 16, 0.20, 40},
	"claude-fable-5-1":  {10, 12.50, 20, 0.25, 50},
	"claude-mythos-5-1": {10, 12.50, 20, 0.25, 50},
	"claude-fable-5":    {10, 12.50, 20, 1, 50},
	"claude-mythos-5":   {10, 12.50, 20, 1, 50},
	"claude-opus-5-5":   {4, 5, 8, 0.20, 20},
	"claude-opus-5":     {5, 6.25, 10, 0.50, 25},
	"claude-opus-4-8":   {5, 6.25, 10, 0.50, 25},
	"claude-opus-4-7":   {5, 6.25, 10, 0.50, 25},
	"claude-opus-4-6":   {5, 6.25, 10, 0.50, 25},
	"claude-opus-4-5":   {5, 6.25, 10, 0.50, 25},
	"claude-opus-4-1":   {15, 18.75, 30, 1.50, 75},
	"claude-opus-4":     {15, 18.75, 30, 1.50, 75},
	"claude-sonnet-5-5": {2, 2.50, 4, 0.10, 10},
	"claude-sonnet-5":   {2, 2.50, 4, 0.20, 10},
	"claude-sonnet-4-6": {3, 3.75, 6, 0.30, 15},
	"claude-sonnet-4-5": {3, 3.75, 6, 0.30, 15},
	"claude-sonnet-4":   {3, 3.75, 6, 0.30, 15},
	"claude-haiku-5-5":  {0.10, 0.125, 0.20, 0.01, 0.50},
	"claude-haiku-4-5":  {1, 1.25, 2, 0.10, 5},
}

// haiku55Long applies to a Claude Haiku 5.5 request whose prompt (input, cache
// reads and cache writes together) is over haiku55Threshold tokens.
var haiku55Long = rate{0.50, 0.625, 1, 0.05, 2.50}

const haiku55Threshold = 100_000

// fastModels are billed at twice the standard rates when speed is "fast".
var fastModels = map[string]bool{
	"claude-fable-5-2": true, "claude-mythos-5-2": true, "claude-opus-5-5": true,
	"claude-opus-5": true, "claude-opus-4-8": true,
}

const (
	fastMultiplier  = 2.0
	usGeoMultiplier = 1.1
	webSearchUSD    = 0.01 // $10 per 1,000 searches
)

var (
	platformPrefix = regexp.MustCompile(`^(?:[a-z]{2,6}\.)?anthropic\.`)
	versionSuffix  = regexp.MustCompile(`(?:-\d{8})?(?:-v\d+(?::\d+)?)?(?:\[[^\]]*\])?$`)
)

// Normalize maps a served model id to its key in the price table: it drops a
// cloud-platform prefix, a snapshot date and a context-window tag.
func Normalize(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	m = platformPrefix.ReplaceAllString(m, "")
	return versionSuffix.ReplaceAllString(m, "")
}

// IsClaude reports whether model is a Claude model. Other models (local
// runtimes) are not priced and cost nothing.
func IsClaude(model string) bool { return strings.HasPrefix(Normalize(model), "claude-") }

// Family groups models for charts: Fable, Opus, Sonnet, Haiku, Local or Other.
func Family(model string) string {
	m := Normalize(model)
	switch {
	case !strings.HasPrefix(m, "claude-"):
		return "Local"
	case strings.Contains(m, "fable"), strings.Contains(m, "mythos"):
		return "Fable"
	case strings.Contains(m, "opus"):
		return "Opus"
	case strings.Contains(m, "sonnet"):
		return "Sonnet"
	case strings.Contains(m, "haiku"):
		return "Haiku"
	}
	return "Other"
}

// Cost is what r would cost on the first-party API at list price. priced is
// false for a Claude model missing from the table (cost 0, tokens unpriced);
// models that are not Claude cost 0 and count as priced.
func Cost(r Row) (usd float64, priced bool) {
	m := Normalize(r.Model)
	if !strings.HasPrefix(m, "claude-") {
		return 0, true
	}
	p, ok := rates[m]
	if !ok {
		return 0, false
	}
	if m == "claude-haiku-5-5" && r.Input+r.CacheRead+r.CacheWrite5m+r.CacheWrite1h > haiku55Threshold {
		p = haiku55Long
	}
	usd = (float64(r.Input)*p.in + float64(r.CacheWrite5m)*p.write5m + float64(r.CacheWrite1h)*p.write1h +
		float64(r.CacheRead)*p.read + float64(r.Output)*p.out) / 1e6
	if r.Speed == "fast" && fastModels[m] {
		usd *= fastMultiplier
	}
	if r.Geo == "us" {
		usd *= usGeoMultiplier
	}
	return usd + float64(r.WebSearch)*webSearchUSD, true
}
