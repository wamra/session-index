package usage

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func pricingFrom(t *testing.T, js string) PricingConfig {
	t.Helper()
	var c PricingConfig
	if err := json.Unmarshal([]byte(js), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSetPricingOverridesAndExtends(t *testing.T) {
	t.Cleanup(func() { SetPricing(PricingConfig{}) })
	c := pricingFrom(t, `{
		"models": {
			"claude-opus-5-5": {"input": 3, "cache_write_1h": 0},
			"us.anthropic.claude-sonnet-5-5-20260101-v1:0": {"output": 12, "fast_multiplier": 3,
				"long_context": {"threshold_tokens": 200000, "input": 4, "output": 15}},
			"qwen3-coder:30b": {"input": 0.5, "output": 1.5, "cache_read": 0.05, "cache_write_5m": 0.6, "cache_write_1h": 0.7}
		},
		"us_geo_multiplier": 1.25,
		"web_search_usd": 0.02
	}`)
	if err := SetPricing(c); err != nil {
		t.Fatal(err)
	}
	near := func(name string, r Row, want float64) {
		t.Helper()
		got, priced := Cost(r)
		if math.Abs(got-want) > 1e-9 || !priced {
			t.Errorf("%s: got %v priced=%v, want %v", name, got, priced, want)
		}
	}
	m := int64(1_000_000)
	// A field the config leaves out keeps the built-in figure; an explicit 0 is a price.
	near("opus override", Row{Model: "claude-opus-5-5", Input: m, CacheWrite5m: m, CacheWrite1h: m, CacheRead: m, Output: m}, 3+5+0+0.20+20)
	near("opus keeps fast", Row{Model: "claude-opus-5-5", Speed: "fast", Input: m}, 6)
	// The key is normalized like a served model id.
	near("sonnet output", Row{Model: "claude-sonnet-5-5", Input: 100_000, Output: m}, 0.2+12)
	near("sonnet fast", Row{Model: "claude-sonnet-5-5", Speed: "fast", Output: m}, 36)
	// Over the threshold the tier's prices apply; a tier field left out keeps the standard figure.
	near("sonnet long", Row{Model: "claude-sonnet-5-5", Input: m, CacheRead: m, Output: m}, 4+0.10+15)
	near("local model priced", Row{Model: "qwen3-coder:30b", Input: m, Output: m, CacheRead: m, CacheWrite5m: m, CacheWrite1h: m}, 0.5+1.5+0.05+0.6+0.7)
	near("us geo", Row{Model: "claude-haiku-4-5", Geo: "us", Output: m}, 6.25)
	near("web search", Row{Model: "claude-haiku-4-5", WebSearch: 2}, 0.04)
	near("untouched model", Row{Model: "claude-haiku-4-5", Input: m}, 1)

	rows, usGeo, web := Prices()
	src := map[string]string{}
	for _, r := range rows {
		src[r.Model] = r.Source
	}
	if src["claude-opus-5-5"] != "config" || src["qwen3-coder:30b"] != "config" || src["claude-haiku-4-5"] != "built-in" || usGeo != 1.25 || web != 0.02 {
		t.Errorf("prices: %v %v %v", src, usGeo, web)
	}

	// The zero value restores the built-in table.
	if err := SetPricing(PricingConfig{}); err != nil {
		t.Fatal(err)
	}
	near("restored", Row{Model: "claude-opus-5-5", Input: m}, 4)
	if _, priced := Cost(Row{Model: "claude-nova-9", Input: m}); priced {
		t.Error("an unknown Claude model must stay unpriced")
	}
}

func TestPricingValidate(t *testing.T) {
	for js, want := range map[string]string{
		`{"models": {"claude-opus-5-5": {"input": -1}}}`:                                           "must not be negative",
		`{"models": {"my-model": {"input": 1, "output": 2}}}`:                                      "missing cache_read, cache_write_5m, cache_write_1h",
		`{"models": {"claude-opus-5-5": {"fast_multiplier": -2}}}`:                                 "fast_multiplier",
		`{"models": {"claude-opus-5-5": {"long_context": {"threshold_tokens": -5}}}}`:              "threshold_tokens",
		`{"models": {"claude-opus-5-5": {"input": 1}, "anthropic.claude-opus-5-5": {"input": 2}}}`: "same model",
		`{"web_search_usd": -0.1}`:                                                                 "web_search_usd",
	} {
		err := pricingFrom(t, js).Validate()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want an error containing %q", js, err, want)
		}
	}
	if err := pricingFrom(t, `{}`).Validate(); err != nil {
		t.Errorf("empty section: %v", err)
	}
}
