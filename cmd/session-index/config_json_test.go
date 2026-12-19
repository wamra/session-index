package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type configDoc struct {
	Schema    string         `json:"schema"`
	File      string         `json:"file"`
	Effective map[string]any `json:"effective"`
	Settable  []settableInfo `json:"settable"`
}

func TestCLIConfigJSON(t *testing.T) {
	setHome(t, t.TempDir())
	p := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("SESSION_INDEX_CONFIG", p)
	if code, _, e := runCLI(t, "config", "set", "publish.idle_minutes=45", "summarize.enabled=false", "paths.peers=/a.db;/b.db"); code != 0 {
		t.Fatalf("set: %d %q", code, e)
	}
	code, out, e := runCLI(t, "config", "--json")
	if code != 0 {
		t.Fatalf("config --json: %d %q", code, e)
	}
	var d configDoc
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if d.Schema != "config/1" || d.File != p || d.Effective["embed"] == nil {
		t.Fatalf("header: %+v", d)
	}
	// The settable list is exactly the whitelist of `config set`.
	var got, want []string
	by := map[string]settableInfo{}
	for _, s := range d.Settable {
		got = append(got, s.Key)
		by[s.Key] = s
		if s.Type == "" || s.Help == "" {
			t.Fatalf("incomplete entry %+v", s)
		}
	}
	for k := range settable {
		want = append(want, k)
	}
	sort.Strings(got)
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("settable keys %v, whitelist %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("settable keys %v, whitelist %v", got, want)
		}
	}
	if v := by["publish.idle_minutes"]; v.Value != float64(45) || v.Default != float64(30) || v.Type != "int" {
		t.Fatalf("publish.idle_minutes: %+v", v)
	}
	if v := by["summarize.enabled"]; v.Value != false || v.Default != true || v.Type != "bool" {
		t.Fatalf("summarize.enabled: %+v", v)
	}
	if v, _ := by["paths.peers"].Value.([]any); len(v) != 2 || by["paths.peers"].Type != "list" {
		t.Fatalf("paths.peers: %+v", by["paths.peers"])
	}
	if v := by["embed.model"]; v.Value == "" || v.Default == "" {
		t.Fatalf("embed.model: %+v", v)
	}
	// A value set through config set shows as the current value, and the plain form is unchanged.
	if code, plain, _ := runCLI(t, "config"); code != 0 || len(plain) == 0 || plain[0] != '{' {
		t.Fatalf("plain config: %d %q", code, plain)
	}
}

// Each settable value says where it comes from, and the active preset is
// reported; a preset-supplied value is not a file value.
func TestCLIConfigJSONSources(t *testing.T) {
	setHome(t, t.TempDir())
	p := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("SESSION_INDEX_CONFIG", p)
	t.Setenv("SESSION_INDEX_PRESET", "full")
	t.Setenv("SESSION_INDEX_PROFILE", "")
	if code, _, e := runCLI(t, "config", "set", "publish.idle_minutes=45"); code != 0 {
		t.Fatalf("set: %d %q", code, e)
	}
	t.Setenv("SESSION_INDEX_SUMMARIZE_MODEL", "from-env")
	code, out, e := runCLI(t, "config", "--json")
	if code != 0 {
		t.Fatalf("config --json: %d %q", code, e)
	}
	var d struct {
		Preset    string         `json:"preset"`
		Effective map[string]any `json:"effective"`
		Settable  []settableInfo `json:"settable"`
	}
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Preset, "full") || d.Effective["_preset"] == nil || d.Effective["_preset_values"] == nil {
		t.Fatalf("preset not reported: %q %v", d.Preset, d.Effective["_preset"])
	}
	src := map[string]string{}
	for _, s := range d.Settable {
		src[s.Key] = s.Source
	}
	want := map[string]string{"publish.idle_minutes": "config.json", "summarize.model": "env SESSION_INDEX_SUMMARIZE_MODEL", "summarize.enabled": "preset full", "publish.max_hours": "default"}
	for k, v := range want {
		if src[k] != v {
			t.Errorf("source of %s = %q, want %q", k, src[k], v)
		}
	}
	// config set writes only what it is given: the preset's value never lands in the file.
	b, _ := os.ReadFile(p)
	if strings.Contains(string(b), "enabled") {
		t.Fatalf("a preset-derived value was written: %s", b)
	}
}
