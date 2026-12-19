package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/metrics"
)

func decodeAny(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
	return m
}

func keysOf(m map[string]any) []string {
	var k []string
	for key := range m {
		k = append(k, key)
	}
	sort.Strings(k)
	return k
}

// Without --explain the output is what it always was: the same top-level
// fields, the same hit fields (no key), and the same hits as an explained run.
func TestCLISearchExplainLeavesTheOutputAlone(t *testing.T) {
	seedAssetsFixture(t)
	t.Setenv("SESSION_INDEX_OLLAMA", tokenOllama(t).URL)
	if code, _, e := runCLI(t, "sweep", "--embed"); code != 0 {
		t.Fatalf("sweep: %d %s", code, e)
	}
	for _, mode := range []string{"fts", "hybrid", "vector"} {
		code, plain, e := runCLI(t, "search", "zebrafish migration", "--mode", mode, "--json")
		if code != 0 {
			t.Fatalf("%s: %d %s", mode, code, e)
		}
		doc := decodeAny(t, plain)
		if got := keysOf(doc); !reflect.DeepEqual(got, []string{"hits", "route"}) {
			t.Fatalf("%s: top-level fields %v", mode, got)
		}
		hits := doc["hits"].([]any)
		if len(hits) == 0 {
			t.Fatalf("%s: no hits", mode)
		}
		want := []string{"chunk", "chunk_id", "kind", "profile", "project", "role", "score", "session_id", "title", "ts"}
		for _, h := range hits {
			got := keysOf(h.(map[string]any))
			for _, optional := range []string{"record_uuid", "tag"} {
				got = without(got, optional)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: hit fields %v, want %v", mode, got, want)
			}
		}
		// The explained run returns the same hits in the same order with a key each.
		code, explained, e := runCLI(t, "search", "zebrafish migration", "--mode", mode, "--json", "--explain")
		if code != 0 {
			t.Fatalf("%s explain: %d %s", mode, code, e)
		}
		edoc := decodeAny(t, explained)
		ehits := edoc["hits"].([]any)
		if len(ehits) != len(hits) || edoc["route"] != doc["route"] {
			t.Fatalf("%s: explained %d hits route %v, plain %d hits route %v", mode, len(ehits), edoc["route"], len(hits), doc["route"])
		}
		ex := edoc["explain"].(map[string]any)
		exHits := ex["hits"].([]any)
		for i, h := range ehits {
			hm := h.(map[string]any)
			key, _ := hm["key"].(string)
			delete(hm, "key")
			if !reflect.DeepEqual(hm, hits[i]) {
				t.Fatalf("%s: hit %d differs:\n%v\n%v", mode, i, hm, hits[i])
			}
			if key == "" || exHits[i].(map[string]any)["key"] != key {
				t.Fatalf("%s: hit %d key %q, explain hit %v", mode, i, key, exHits[i])
			}
		}
		if ex["schema"] != "search-explain/1" || ex["mode"] != mode || ex["route"] != edoc["route"] || ex["reason"] == "" {
			t.Fatalf("%s: explain header %v", mode, ex)
		}
		ids := map[string]bool{}
		for _, s := range ex["stages"].([]any) {
			sm := s.(map[string]any)
			ids[sm["id"].(string)] = true
			for _, f := range []string{"id", "label", "ms", "rows_in", "rows_out", "note"} {
				if _, ok := sm[f]; !ok {
					t.Fatalf("%s: stage %v lacks %s", mode, sm, f)
				}
			}
		}
		for _, id := range []string{"route", "hydrate", "filter"} {
			if !ids[id] {
				t.Fatalf("%s: no %s stage in %v", mode, id, ids)
			}
		}
		if (mode != "vector") != ids["leg:fts"] || (mode != "fts") != ids["leg:vector"] || (mode == "hybrid") != ids["fuse"] {
			t.Fatalf("%s: stages %v", mode, ids)
		}
	}
}

func without(s []string, x string) []string {
	var out []string
	for _, e := range s {
		if e != x {
			out = append(out, e)
		}
	}
	return out
}

// An explained search is a test query: it adds nothing to the metrics log.
func TestCLISearchExplainStaysOutOfTheMetricsLog(t *testing.T) {
	seedAssetsFixture(t)
	t.Setenv("SESSION_INDEX_OLLAMA", tokenOllama(t).URL)
	if code, _, e := runCLI(t, "sweep", "--embed"); code != 0 {
		t.Fatalf("sweep: %d %s", code, e)
	}
	logFile := filepath.Join(filepath.Dir(os.Getenv("SESSION_INDEX_DB")), metrics.FileName)
	lines := func() int {
		b, err := os.ReadFile(logFile)
		if err != nil {
			return 0
		}
		return strings.Count(string(b), "\n")
	}
	if code, _, e := runCLI(t, "search", "zebrafish", "--mode", "hybrid", "--json"); code != 0 {
		t.Fatalf("search: %d %s", code, e)
	}
	before := lines()
	if before == 0 {
		t.Fatal("a plain search wrote no metrics line; the test proves nothing")
	}
	if code, _, e := runCLI(t, "search", "zebrafish", "--mode", "hybrid", "--json", "--explain", "--explain-terms"); code != 0 {
		t.Fatalf("explained search: %d %s", code, e)
	}
	if got := lines(); got != before {
		t.Fatalf("metrics log grew from %d to %d lines", before, got)
	}
}

func TestCLISearchExplainFlagRules(t *testing.T) {
	seedAssetsFixture(t)
	for _, args := range [][]string{
		{"search", "zebrafish", "--mode", "fts", "--explain"},
		{"search", "zebrafish", "--mode", "fts", "--json", "--explain-terms"},
	} {
		code, out, _ := runCLI(t, args...)
		if code != 2 || out != "" {
			t.Errorf("%v: code %d out %q, want 2 and no output", args, code, out)
		}
	}
}

// Hits and the query are placed on the map only once `vectors` left a basis
// beside the archive; before that the explanation has no xy.
func TestCLISearchExplainPlacesOnTheMapAfterVectors(t *testing.T) {
	seedAssetsFixture(t)
	t.Setenv("SESSION_INDEX_OLLAMA", tokenOllama(t).URL)
	if code, _, e := runCLI(t, "sweep", "--embed"); code != 0 {
		t.Fatalf("sweep: %d %s", code, e)
	}
	explain := func() map[string]any {
		t.Helper()
		code, out, e := runCLI(t, "search", "zebrafish migration", "--mode", "hybrid", "--json", "--explain")
		if code != 0 {
			t.Fatalf("explain: %d %s", code, e)
		}
		return decodeAny(t, out)["explain"].(map[string]any)
	}
	ex := explain()
	if _, ok := ex["query_xy"]; ok {
		t.Fatal("query_xy without a basis")
	}
	for _, h := range ex["hits"].([]any) {
		if _, ok := h.(map[string]any)["xy"]; ok {
			t.Fatal("xy without a basis")
		}
	}
	code, out, e := runCLI(t, "vectors", "--json")
	if code != 0 {
		t.Fatalf("vectors: %d %s", code, e)
	}
	vd := decodeAny(t, out)
	if vd["total"].(float64) < 2 {
		t.Skipf("fixture has %v vectors", vd["total"])
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(os.Getenv("SESSION_INDEX_DB")), "vectors-basis.json")); err != nil {
		t.Fatalf("no basis cache: %v", err)
	}
	ex = explain()
	qxy, ok := ex["query_xy"].([]any)
	if !ok || len(qxy) != 2 {
		t.Fatalf("query_xy %v", ex["query_xy"])
	}
	placed := 0
	for _, h := range ex["hits"].([]any) {
		if xy, ok := h.(map[string]any)["xy"].([]any); ok && len(xy) == 2 {
			placed++
		}
	}
	if placed == 0 {
		t.Fatal("no hit has xy")
	}
	// A hit's xy is where its point sits in the export (same key, same basis).
	pts := map[string][]any{}
	for _, p := range vd["points"].([]any) {
		pm := p.(map[string]any)
		pts[pm["key"].(string)] = pm["v"].([]any)
	}
	for _, h := range ex["hits"].([]any) {
		hm := h.(map[string]any)
		xy, _ := hm["xy"].([]any)
		if v, ok := pts[hm["key"].(string)]; ok && xy != nil {
			for i := 0; i < 2; i++ {
				if d := xy[i].(float64) - v[i].(float64); d > 1e-4 || d < -1e-4 {
					t.Fatalf("hit %v: explain xy %v, export %v", hm["key"], xy, v)
				}
			}
		}
	}
}
