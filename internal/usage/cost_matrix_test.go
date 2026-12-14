package usage

import (
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
)

// listRate is a list price in US dollars per million tokens, typed here from
// the pricing page the product names (PricingSource), not read from the
// product's table.
type listRate struct{ in, write5m, write1h, read, out float64 }

var (
	listOpus55     = listRate{4, 5, 8, 0.20, 20}
	listHaiku55    = listRate{0.10, 0.125, 0.20, 0.01, 0.50}
	listHaiku55Big = listRate{0.50, 0.625, 1, 0.05, 2.50} // prompt over 100,000 tokens
	listSonnet45   = listRate{3, 3.75, 6, 0.30, 15}
	fullOverride   = listRate{1, 4, 5, 3, 2}
)

const fullOverrideJSON = `{"input": 1, "output": 2, "cache_read": 3, "cache_write_5m": 4, "cache_write_1h": 5}`

// What one request costs depends on the model's place in the price table, on
// the size of its prompt (one model has a long-context tier), on fast mode
// (some models), on US-only inference and on what the config overrides.
// Full factorial over the combinations in which a condition can change the
// price: the multipliers apply on top of each other, so the conditions
// interact. The exclusions remove the combinations in which a condition is
// not a condition of that model's price; TestCostConditionsThatDoNotApply
// checks each of those once.
//
// These tests replace the package's price table (SetPricing), so no test of
// this package may use t.Parallel.
var costMatrix = matrixtest.Matrix{
	Name: "usage cost",
	Dims: []matrixtest.Dim{
		{Name: "model", Levels: []string{"opus-5-5", "haiku-5-5", "sonnet-4-5", "unknown-claude", "local"}},
		{Name: "prompt", Levels: []string{"small", "over-100k"}},
		{Name: "speed", Levels: []string{"standard", "fast"}},
		{Name: "geo", Levels: []string{"global", "us"}},
		{Name: "override", Levels: []string{"none", "partial", "full"}},
	},
	Strategy: matrixtest.Full,
	Exclude: []matrixtest.Exclusion{
		{Reason: "only Haiku 5.5 has a long-context tier; the prompt size is not a condition of any other model's price",
			Match: func(c matrixtest.Combo) bool { return c.Is("prompt", "over-100k") && !c.Is("model", "haiku-5-5") }},
		{Reason: "fast mode is tried on one model with a fast price (Opus 5.5) and one without (Sonnet 4.5); the other models repeat the second case",
			Match: func(c matrixtest.Combo) bool {
				return c.Is("speed", "fast") && !c.Is("model", "opus-5-5") && !c.Is("model", "sonnet-4-5")
			}},
		{Reason: "a model without a price costs nothing wherever it ran: US-only inference has nothing to multiply",
			Match: func(c matrixtest.Combo) bool {
				return c.Is("geo", "us") && (c.Is("model", "unknown-claude") || c.Is("model", "local")) && !c.Is("override", "full")
			}},
	},
}

var costModels = map[string]string{
	"opus-5-5":       "claude-opus-5-5",
	"haiku-5-5":      "us.anthropic.claude-haiku-5-5-20260101-v1:0",
	"sonnet-4-5":     "claude-sonnet-4-5[1m]",
	"unknown-claude": "claude-nova-9",
	"local":          "qwen3:30b",
}

// costRow is the request of a combination.
func costRow(c matrixtest.Combo) Row {
	r := Row{Model: costModels[c.Get("model")], Input: 1000, CacheRead: 2000, CacheWrite5m: 3000, CacheWrite1h: 4000, Output: 5000, WebSearch: 2}
	if c.Is("prompt", "over-100k") {
		r.Input, r.CacheRead = 60_000, 50_000
	}
	r.Speed, r.Geo = c.Get("speed"), c.Get("geo")
	return r
}

// costOracle is the expected result of a combination: whether the pricing
// section is accepted, the cost and whether the request counts as priced.
func costOracle(c matrixtest.Combo) (configErr string, usd float64, priced bool) {
	model, override := c.Get("model"), c.Get("override")
	inTable := model == "opus-5-5" || model == "haiku-5-5" || model == "sonnet-4-5"
	// A model the built-in table does not know needs every price.
	if !inTable && override == "partial" {
		configErr = "needs every price"
		override = "none" // a refused section changes nothing
	}
	var rt listRate
	switch {
	case override == "full":
		rt = fullOverride
	case model == "opus-5-5":
		rt = listOpus55
	case model == "haiku-5-5":
		rt = listHaiku55
	case model == "sonnet-4-5":
		rt = listSonnet45
	case model == "unknown-claude":
		return configErr, 0, false // tokens of an unknown Claude model are unpriced
	default:
		return configErr, 0, true // a model that is not Claude costs nothing
	}
	if override == "partial" {
		rt.out = 100
	}
	// PINS CURRENT BEHAVIOUR, not a documented rule: above 100,000 prompt
	// tokens Haiku 5.5 pays its built-in long-context tier even when the
	// config overrides all five standard prices, because the override gave
	// no long_context section of its own. No document says whether a full
	// override should also replace the tier; the owner has to decide.
	if model == "haiku-5-5" && c.Is("prompt", "over-100k") {
		rt = listHaiku55Big
	}
	r := costRow(c)
	usd = (float64(r.Input)*rt.in + float64(r.CacheWrite5m)*rt.write5m + float64(r.CacheWrite1h)*rt.write1h +
		float64(r.CacheRead)*rt.read + float64(r.Output)*rt.out) / 1e6
	if model == "opus-5-5" && c.Is("speed", "fast") {
		usd *= 2 // fast mode is billed at twice the standard rates
	}
	if c.Is("geo", "us") {
		usd *= 1.1
	}
	return configErr, usd + 2*0.01, true // two web searches at $10 per 1,000
}

func TestCostMatrix(t *testing.T) {
	matrixtest.Run(t, costMatrix, func(t *testing.T, c matrixtest.Combo) {
		var err error
		switch c.Get("override") {
		case "none":
			err = givenPricing(t, `{}`)
		case "partial":
			err = givenPricing(t, `{"models": {"`+costModels[c.Get("model")]+`": {"output": 100}}}`)
		case "full":
			err = givenPricing(t, `{"models": {"`+costModels[c.Get("model")]+`": `+fullOverrideJSON+`}}`)
		}
		wantErr, wantUSD, wantPriced := costOracle(c)
		if wantErr == "" && err != nil {
			t.Fatalf("pricing refused: %v", err)
		}
		if wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)) {
			t.Fatalf("pricing error %v, want one containing %q", err, wantErr)
		}
		usd, priced := Cost(costRow(c))
		if priced != wantPriced {
			t.Errorf("priced = %v, want %v", priced, wantPriced)
		}
		thenUSD(t, "cost", usd, wantUSD)
	})
}

// The tier starts strictly above the threshold, and a config can give a
// model a tier and a fast multiplier of its own.
func TestCostLongContextBoundaryAndConfiguredTier(t *testing.T) {
	const m = 1_000_000
	usd, _ := Cost(Row{Model: "claude-haiku-5-5", Input: 100_000})
	thenUSD(t, "at the threshold", usd, 100_000*0.10/m)
	usd, _ = Cost(Row{Model: "claude-haiku-5-5", Input: 100_001})
	thenUSD(t, "one over the threshold", usd, 100_001*0.50/m)

	if err := givenPricing(t, `{"us_geo_multiplier": 2, "web_search_usd": 0.5, "models": {
		"claude-sonnet-4-5": {"fast_multiplier": 3, "long_context": {"threshold_tokens": 10, "input": 7}},
		"claude-haiku-5-5": {"long_context": {"threshold_tokens": 50, "output": 9}}}}`); err != nil {
		t.Fatal(err)
	}
	// Sonnet 4.5 has no built-in tier: the configured one starts from its
	// standard rates (output stays 15) with the input price replaced.
	usd, _ = Cost(Row{Model: "claude-sonnet-4-5", Input: 11, Output: m})
	thenUSD(t, "configured tier", usd, 11*7.0/m+15)
	usd, _ = Cost(Row{Model: "claude-sonnet-4-5", Input: 10, Output: m, Speed: "fast", Geo: "us", WebSearch: 1})
	thenUSD(t, "configured multipliers", usd, (10*3.0/m+15)*3*2+0.5)
	// Haiku 5.5 has a built-in tier: the configured one starts from it
	// (input stays 0.50) and moves the threshold.
	usd, _ = Cost(Row{Model: "claude-haiku-5-5", Input: 51, Output: m})
	thenUSD(t, "tier over the built-in tier", usd, 51*0.50/m+9)

	rows, usGeo, web := Prices()
	if usGeo != 2 || web != 0.5 {
		t.Errorf("multipliers %v %v", usGeo, web)
	}
	byModel := map[string]PriceRow{}
	for i, r := range rows {
		if i > 0 && rows[i-1].Model >= r.Model {
			t.Errorf("rows are not sorted by model: %s before %s", rows[i-1].Model, r.Model)
		}
		byModel[r.Model] = r
	}
	s := byModel["claude-sonnet-4-5"]
	if s.Source != "config" || s.FastMultiplier != 3 || s.LongContext == nil || s.LongContext.ThresholdTokens != 10 || s.LongContext.Input != 7 || s.LongContext.Output != 15 {
		t.Errorf("sonnet row %+v %+v", s, s.LongContext)
	}
	o := byModel["claude-opus-5-5"]
	if o.Source != "built-in" || o.FastMultiplier != 2 || o.LongContext != nil || o.Input != 4 || o.Output != 20 || o.CacheRead != 0.20 || o.CacheWrite5m != 5 || o.CacheWrite1h != 8 {
		t.Errorf("opus row %+v", o)
	}
	if h := byModel["claude-haiku-4-5"]; h.FastMultiplier != 0 || h.LongContext != nil {
		t.Errorf("haiku 4.5 row %+v", h)
	}
}

func TestPricingValidateMore(t *testing.T) {
	for js, want := range map[string]string{
		`{"models": {" ": {"input": 1}}}`: "empty model name",
		`{"us_geo_multiplier": -1}`:       "us_geo_multiplier",
		`{"models": {"claude-opus-5-5": {"long_context": {"threshold_tokens": 5, "output": -1}}}}`: "long_context.output must not be negative",
	} {
		err := givenPricing(t, js)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want an error containing %q", js, err, want)
		}
	}
	// A refused section leaves the built-in prices in force.
	usd, priced := Cost(Row{Model: "claude-opus-5-5", Input: 1_000_000})
	if !priced {
		t.Error("opus must stay priced")
	}
	thenUSD(t, "after a refused section", usd, 4)
}

func TestIsClaude(t *testing.T) {
	for model, want := range map[string]bool{
		"claude-opus-5-5":                   true,
		"eu.anthropic.claude-sonnet-5-v1:0": true,
		" Claude-Haiku-4-5-20251001 ":       true,
		"qwen3:30b":                         false,
		"gpt-claude-like":                   false,
		"":                                  false,
	} {
		if got := IsClaude(model); got != want {
			t.Errorf("IsClaude(%q) = %v, want %v", model, got, want)
		}
	}
}

// The conditions the cost matrix leaves out because they do not apply to a
// model, each checked once: they must not change the price.
func TestCostConditionsThatDoNotApply(t *testing.T) {
	const m = 1_000_000
	// Sonnet 4.5 has no long-context tier: 150,000 prompt tokens cost the standard $3.
	usd, _ := Cost(Row{Model: "claude-sonnet-4-5", Input: 150_000})
	thenUSD(t, "a large prompt without a tier", usd, 150_000*3.0/m)
	// Haiku 5.5 has no fast price.
	usd, _ = Cost(Row{Model: "claude-haiku-5-5", Output: m, Speed: "fast"})
	thenUSD(t, "fast mode without a fast price", usd, 0.50)
	// Models without a price: nothing is charged, also not the web searches.
	for _, model := range []string{"claude-nova-9", "qwen3:30b"} {
		usd, priced := Cost(Row{Model: model, Input: m, Output: m, Speed: "fast", Geo: "us", WebSearch: 3})
		if usd != 0 || priced != (model == "qwen3:30b") {
			t.Errorf("%s: $%v priced=%v", model, usd, priced)
		}
	}
}

// shippedPrices is the price of every built-in model in US dollars per
// million tokens: input, 5-minute cache write, 1-hour cache write, cache
// read, output. The table PINS THE SHIPPED VALUES: it was typed from the
// figures the product ships, which its source says were copied from
// PricingSource on PricingAsOf; that page could not be read while writing
// this test, so the table guards against an accidental edit of a price, not
// against a price that was wrong from the start.
var shippedPrices = map[string][5]float64{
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

// shippedFast are the models billed at twice the standard rates in fast mode.
var shippedFast = map[string]bool{
	"claude-fable-5-2": true, "claude-mythos-5-2": true, "claude-opus-5-5": true, "claude-opus-5": true, "claude-opus-4-8": true,
}

func TestBuiltInPriceOfEveryModel(t *testing.T) {
	if err := SetPricing(PricingConfig{}); err != nil {
		t.Fatal(err)
	}
	rows, usGeo, web := Prices()
	if usGeo != 1.1 || web != 0.01 {
		t.Errorf("US-only multiplier %v and web search price %v, want 1.1 and 0.01", usGeo, web)
	}
	if len(rows) != len(shippedPrices) {
		t.Errorf("%d models in the table, want %d", len(rows), len(shippedPrices))
	}
	const m = 1_000_000
	for _, r := range rows {
		want, ok := shippedPrices[r.Model]
		if !ok {
			t.Errorf("%s is not in the expected table", r.Model)
			continue
		}
		if got := [5]float64{r.Input, r.CacheWrite5m, r.CacheWrite1h, r.CacheRead, r.Output}; got != want || r.Source != "built-in" {
			t.Errorf("%s: %v from %s, want %v built-in", r.Model, got, r.Source, want)
		}
		wantFast := 0.0
		if shippedFast[r.Model] {
			wantFast = 2
		}
		if r.FastMultiplier != wantFast {
			t.Errorf("%s: fast multiplier %v, want %v", r.Model, r.FastMultiplier, wantFast)
		}
		if hasTier := r.LongContext != nil; hasTier != (r.Model == "claude-haiku-5-5") {
			t.Errorf("%s: long-context tier present = %v", r.Model, hasTier)
		}
		// The same figures through Cost, one token kind at a time, at both speeds.
		kinds := []Row{{Input: m}, {CacheWrite5m: m}, {CacheWrite1h: m}, {CacheRead: m}, {Output: m}}
		for i, row := range kinds {
			if r.Model == "claude-haiku-5-5" && i != 4 {
				row = Row{Input: row.Input / 20, CacheWrite5m: row.CacheWrite5m / 20, CacheWrite1h: row.CacheWrite1h / 20, CacheRead: row.CacheRead / 20}
				want[i] /= 20 // 50,000 tokens: below its long-context threshold
			}
			row.Model = r.Model
			usd, priced := Cost(row)
			if !priced {
				t.Errorf("%s is not priced", r.Model)
			}
			thenUSD(t, r.Model+" standard", usd, want[i])
			row.Speed = "fast"
			usd, _ = Cost(row)
			wantUSD := want[i]
			if shippedFast[r.Model] {
				wantUSD *= 2
			}
			thenUSD(t, r.Model+" fast", usd, wantUSD)
		}
	}
	h := rows[0]
	for _, r := range rows {
		if r.Model == "claude-haiku-5-5" {
			h = r
		}
	}
	if lc := h.LongContext; lc == nil || lc.ThresholdTokens != 100_000 || lc.Input != 0.50 || lc.CacheWrite5m != 0.625 || lc.CacheWrite1h != 1 || lc.CacheRead != 0.05 || lc.Output != 2.50 {
		t.Errorf("haiku 5.5 tier %+v", lc)
	}
}

// Every part of the prompt counts towards the long-context threshold:
// uncached input, cache reads and both kinds of cache write.
func TestLongContextThresholdCountsCacheWritesAndReads(t *testing.T) {
	const m = 1_000_000
	// 50,000 + 30,000 + 30,000 = 110,000 prompt tokens: the long rates.
	usd, _ := Cost(Row{Model: "claude-haiku-5-5", Input: 50_000, CacheWrite5m: 30_000, CacheWrite1h: 30_000})
	thenUSD(t, "input and cache writes over the threshold", usd, (50_000*0.50+30_000*0.625+30_000*1.0)/m)
	usd, _ = Cost(Row{Model: "claude-haiku-5-5", Input: 50_000, CacheRead: 50_001})
	thenUSD(t, "input and cache reads over the threshold", usd, (50_000*0.50+50_001*0.05)/m)
	// Output tokens are not part of the prompt.
	usd, _ = Cost(Row{Model: "claude-haiku-5-5", Input: 100_000, Output: m})
	thenUSD(t, "output does not count", usd, 100_000*0.10/m+0.50)
	// Each part alone, one token over.
	for name, r := range map[string]Row{
		"5-minute writes": {CacheWrite5m: 100_001}, "1-hour writes": {CacheWrite1h: 100_001}, "reads": {CacheRead: 100_001},
	} {
		r.Model = "claude-haiku-5-5"
		usd, _ := Cost(r)
		thenUSD(t, name, usd, (float64(r.CacheWrite5m)*0.625+float64(r.CacheWrite1h)*1.0+float64(r.CacheRead)*0.05)/m)
	}
}

// A configured fast multiplier applies whatever its size: a discount below
// 1 as much as a surcharge, and 0 means the model has no fast price.
func TestConfiguredFastMultiplier(t *testing.T) {
	const m = 1_000_000
	for mult, want := range map[string]float64{"0.5": 7.5, "1": 15, "3": 45, "0": 15} {
		if err := givenPricing(t, `{"models": {"claude-sonnet-4-5": {"fast_multiplier": `+mult+`}}}`); err != nil {
			t.Fatal(err)
		}
		usd, _ := Cost(Row{Model: "claude-sonnet-4-5", Output: m, Speed: "fast"})
		thenUSD(t, "fast_multiplier "+mult, usd, want)
		usd, _ = Cost(Row{Model: "claude-sonnet-4-5", Output: m, Speed: "standard"})
		thenUSD(t, "standard speed with fast_multiplier "+mult, usd, 15)
	}
}
