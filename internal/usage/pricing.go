package usage

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// PricingAsOf is the date the built-in list prices were copied from PricingSource.
const (
	PricingAsOf   = "2026-11-26"
	PricingSource = "https://platform.claude.com/docs/en/about-claude/pricing"
)

// rate is USD per million tokens.
type rate struct{ in, write5m, write1h, read, out float64 }

// price is everything that decides what one model's request costs.
type price struct {
	rate
	// long applies instead of rate when the prompt (input, cache reads and
	// cache writes together) is over longThreshold tokens; 0 means no tier.
	longThreshold int64
	long          rate
	// fast multiplies the request's cost when its speed is "fast"; 0 or 1 means none.
	fast   float64
	source string // "built-in" or "config"
}

// builtin is the first-party API list price of each model, keyed by the
// normalized model id (see Normalize). Every figure is copied from the pricing
// page; none is derived from a multiplier, because cache-read multipliers
// differ by model.
var builtin = map[string]rate{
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

// haiku55Long applies to a Claude Haiku 5.5 request whose prompt is over
// haiku55Threshold tokens.
var haiku55Long = rate{0.50, 0.625, 1, 0.05, 2.50}

const haiku55Threshold = 100_000

// builtinFast are billed at twice the standard rates when speed is "fast".
var builtinFast = map[string]bool{
	"claude-fable-5-2": true, "claude-mythos-5-2": true, "claude-opus-5-5": true,
	"claude-opus-5": true, "claude-opus-4-8": true,
}

const (
	builtinFastMultiplier  = 2.0
	builtinUSGeoMultiplier = 1.1
	builtinWebSearchUSD    = 0.01 // $10 per 1,000 searches
)

// The effective price table: the built-in one until SetPricing merges a
// config over it.
var (
	prices          = builtinPrices()
	usGeoMultiplier = builtinUSGeoMultiplier
	webSearchUSD    = builtinWebSearchUSD
)

func builtinPrices() map[string]price {
	out := make(map[string]price, len(builtin))
	for m, r := range builtin {
		p := price{rate: r, source: "built-in"}
		if builtinFast[m] {
			p.fast = builtinFastMultiplier
		}
		if m == "claude-haiku-5-5" {
			p.longThreshold, p.long = haiku55Threshold, haiku55Long
		}
		out[m] = p
	}
	return out
}

// RateConfig is one set of prices in the config, each in US dollars per
// million tokens. A field left out of a model the built-in table knows keeps
// the built-in figure; a model the table does not know must give all five.
type RateConfig struct {
	Input        *float64 `json:"input,omitempty"`          // uncached input tokens
	Output       *float64 `json:"output,omitempty"`         // output tokens, thinking included
	CacheRead    *float64 `json:"cache_read,omitempty"`     // input tokens read from the prompt cache
	CacheWrite5m *float64 `json:"cache_write_5m,omitempty"` // input tokens written to the cache with the 5-minute lifetime
	CacheWrite1h *float64 `json:"cache_write_1h,omitempty"` // input tokens written to the cache with the 1-hour lifetime
}

// LongContextConfig is the tier a request pays instead of the standard rates
// when its prompt (input, cache reads and cache writes together) is over
// ThresholdTokens.
type LongContextConfig struct {
	ThresholdTokens int64 `json:"threshold_tokens"`
	RateConfig
}

// ModelPriceConfig is the price of one model in the config.
type ModelPriceConfig struct {
	RateConfig
	LongContext *LongContextConfig `json:"long_context,omitempty"`
	// FastMultiplier multiplies a request's cost when it ran in fast mode (1 = no surcharge).
	FastMultiplier *float64 `json:"fast_multiplier,omitempty"`
}

// PricingConfig is the "pricing" section of the config: prices that replace or
// extend the built-in list prices. Model keys are normalized (see Normalize),
// so a cloud-platform prefix, a snapshot date and a context-window tag do not
// matter. A model that is not Claude costs nothing unless it is listed here.
type PricingConfig struct {
	Models map[string]ModelPriceConfig `json:"models,omitempty"`
	// USGeoMultiplier multiplies requests served with US-only inference.
	USGeoMultiplier *float64 `json:"us_geo_multiplier,omitempty"`
	// WebSearchUSD is the price of one web search request.
	WebSearchUSD *float64 `json:"web_search_usd,omitempty"`
}

func (r RateConfig) fields() []struct {
	name string
	v    *float64
} {
	return []struct {
		name string
		v    *float64
	}{{"input", r.Input}, {"output", r.Output}, {"cache_read", r.CacheRead}, {"cache_write_5m", r.CacheWrite5m}, {"cache_write_1h", r.CacheWrite1h}}
}

// over returns base with every field r sets replaced.
func (r RateConfig) over(base rate) rate {
	set := func(dst *float64, v *float64) {
		if v != nil {
			*dst = *v
		}
	}
	set(&base.in, r.Input)
	set(&base.out, r.Output)
	set(&base.read, r.CacheRead)
	set(&base.write5m, r.CacheWrite5m)
	set(&base.write1h, r.CacheWrite1h)
	return base
}

// check reports a negative price, and with all set a missing one.
func (r RateConfig) check(where string, all bool) error {
	var missing []string
	for _, f := range r.fields() {
		switch {
		case f.v == nil:
			missing = append(missing, f.name)
		case *f.v < 0:
			return fmt.Errorf("%s.%s must not be negative", where, f.name)
		}
	}
	if all && len(missing) > 0 {
		return fmt.Errorf("%s is not a built-in model, so it needs every price: missing %s", where, strings.Join(missing, ", "))
	}
	return nil
}

// Validate checks the section without applying it.
func (c PricingConfig) Validate() error {
	_, err := c.merged()
	if err != nil {
		return err
	}
	for name, v := range map[string]*float64{"pricing.us_geo_multiplier": c.USGeoMultiplier, "pricing.web_search_usd": c.WebSearchUSD} {
		if v != nil && *v < 0 {
			return fmt.Errorf("%s must not be negative", name)
		}
	}
	return nil
}

// merged returns the built-in table with the config's models laid over it.
func (c PricingConfig) merged() (map[string]price, error) {
	out := builtinPrices()
	seen := map[string]string{}
	for key, mc := range c.Models {
		m := Normalize(key)
		if m == "" {
			return nil, fmt.Errorf("pricing.models has an empty model name")
		}
		if prev, dup := seen[m]; dup {
			return nil, fmt.Errorf("pricing.models.%s and pricing.models.%s are the same model (%s)", prev, key, m)
		}
		seen[m] = key
		where := "pricing.models." + key
		base, known := out[m]
		if err := mc.check(where, !known); err != nil {
			return nil, err
		}
		p := base
		p.rate = mc.over(base.rate)
		p.source = "config"
		if mc.FastMultiplier != nil {
			if *mc.FastMultiplier < 0 {
				return nil, fmt.Errorf("%s.fast_multiplier must not be negative", where)
			}
			p.fast = *mc.FastMultiplier
		}
		if lc := mc.LongContext; lc != nil {
			if lc.ThresholdTokens < 0 {
				return nil, fmt.Errorf("%s.long_context.threshold_tokens must not be negative", where)
			}
			if err := lc.check(where+".long_context", false); err != nil {
				return nil, err
			}
			// A tier starts from the model's own tier when it has one, else
			// from its standard rates.
			from := p.rate
			if base.longThreshold > 0 {
				from = base.long
			}
			p.longThreshold, p.long = lc.ThresholdTokens, lc.over(from)
		}
		out[m] = p
	}
	return out, nil
}

// SetPricing makes c the effective price table for Cost. The zero value
// restores the built-in table.
func SetPricing(c PricingConfig) error {
	if err := c.Validate(); err != nil {
		return err
	}
	prices, _ = c.merged()
	usGeoMultiplier, webSearchUSD = builtinUSGeoMultiplier, builtinWebSearchUSD
	if c.USGeoMultiplier != nil {
		usGeoMultiplier = *c.USGeoMultiplier
	}
	if c.WebSearchUSD != nil {
		webSearchUSD = *c.WebSearchUSD
	}
	return nil
}

// PriceRow is one model's effective prices, for printing.
type PriceRow struct {
	Model          string  `json:"model"`
	Source         string  `json:"source"`
	Input          float64 `json:"input"`
	Output         float64 `json:"output"`
	CacheRead      float64 `json:"cache_read"`
	CacheWrite5m   float64 `json:"cache_write_5m"`
	CacheWrite1h   float64 `json:"cache_write_1h"`
	FastMultiplier float64 `json:"fast_multiplier,omitempty"`
	LongContext    *struct {
		ThresholdTokens int64   `json:"threshold_tokens"`
		Input           float64 `json:"input"`
		Output          float64 `json:"output"`
		CacheRead       float64 `json:"cache_read"`
		CacheWrite5m    float64 `json:"cache_write_5m"`
		CacheWrite1h    float64 `json:"cache_write_1h"`
	} `json:"long_context,omitempty"`
}

// Prices lists the effective price table sorted by model, with the
// multipliers that apply to every model.
func Prices() (rows []PriceRow, usGeo, webSearch float64) {
	for m, p := range prices {
		r := PriceRow{Model: m, Source: p.source, Input: p.in, Output: p.out, CacheRead: p.read, CacheWrite5m: p.write5m, CacheWrite1h: p.write1h}
		if p.fast != 0 && p.fast != 1 {
			r.FastMultiplier = p.fast
		}
		if p.longThreshold > 0 {
			r.LongContext = &struct {
				ThresholdTokens int64   `json:"threshold_tokens"`
				Input           float64 `json:"input"`
				Output          float64 `json:"output"`
				CacheRead       float64 `json:"cache_read"`
				CacheWrite5m    float64 `json:"cache_write_5m"`
				CacheWrite1h    float64 `json:"cache_write_1h"`
			}{p.longThreshold, p.long.in, p.long.out, p.long.read, p.long.write5m, p.long.write1h}
		}
		rows = append(rows, r)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Model < rows[j].Model })
	return rows, usGeoMultiplier, webSearchUSD
}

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

// BuiltinRates are the built-in list prices of model, in USD per million
// tokens, for uncached input and for input read from the cache. ok is false
// for a model the built-in table does not know. The config's prices, a
// long-context tier and the fast multiplier are not applied: it is the plain
// rate card.
func BuiltinRates(model string) (in, cacheRead float64, ok bool) {
	r, ok := builtin[Normalize(model)]
	return r.in, r.read, ok
}

// IsClaude reports whether model is a Claude model. Other models (local
// runtimes) cost nothing unless the config prices them.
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

// Cost is what r costs at the effective prices: the first-party API list
// price unless the config says otherwise. priced is false for a Claude model
// missing from the table (cost 0, tokens unpriced); a model that is not Claude
// and not in the table costs 0 and counts as priced.
func Cost(r Row) (usd float64, priced bool) {
	m := Normalize(r.Model)
	p, ok := prices[m]
	if !ok {
		return 0, !strings.HasPrefix(m, "claude-")
	}
	rt := p.rate
	if p.longThreshold > 0 && r.Input+r.CacheRead+r.CacheWrite5m+r.CacheWrite1h > p.longThreshold {
		rt = p.long
	}
	usd = (float64(r.Input)*rt.in + float64(r.CacheWrite5m)*rt.write5m + float64(r.CacheWrite1h)*rt.write1h +
		float64(r.CacheRead)*rt.read + float64(r.Output)*rt.out) / 1e6
	if r.Speed == "fast" && p.fast > 0 {
		usd *= p.fast
	}
	if r.Geo == "us" {
		usd *= usGeoMultiplier
	}
	return usd + float64(r.WebSearch)*webSearchUSD, true
}
