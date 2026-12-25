package main

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/wamra/session-index/internal/config"
)

const configSchema = "config/1"

// settableInfo describes one key of `config set` for a settings form. The
// keys are exactly the keys of settable (a test keeps the two in step).
type settableInfo struct {
	Key     string   `json:"key"`
	Type    string   `json:"type"` // string, bool, int, enum or list
	Enum    []string `json:"enum,omitempty"`
	Value   any      `json:"value"`
	Default any      `json:"default"`
	// Source says where Value comes from: "env NAME", "config.json" (the key
	// is written in the file), "preset NAME" (supplied by the capacity preset)
	// or "default". Only a key the file holds is ever written by config set.
	Source string `json:"source"`
	Help   string `json:"help"`
}

// settableMeta is the type and one-line help of each settable key.
var settableMeta = []struct{ key, typ, help string }{
	{"paths.db", "string", "archive database file; empty = the default location"},
	{"paths.profile", "string", "this machine's name in the archive; empty = the name of the folder ~/.claude resolves to"},
	{"paths.publish", "string", "folder for this machine's published replica, normally a synced one"},
	{"paths.peers", "list", "peer archives to search, separated by ; ; empty = discover next to the profile folder"},
	{"publish.enabled", "bool", "publish a read-only replica of the archive"},
	{"publish.idle_minutes", "int", "publish after this many minutes without activity (default 30)"},
	{"publish.max_hours", "int", "publish at least this often while active, in hours (default 24)"},
	{"publish.keep_daily", "int", "earlier replica copies kept, one per day (0 = none)"},
	{"publish.keep_weekly", "int", "earlier replica copies kept, one per week (0 = none)"},
	{"embed.model", "string", "embedding model; changing it needs rebuild-derived and embed"},
	{"summarize.model", "string", "summarizer model"},
	{"summarize.enabled", "bool", "summarize tool output, file changes and assets"},
	{"summarize.auto_budget_minutes", "int", "time limit of the summarize phase of an automatic run (minutes)"},
	{"warmup.mode", "string", "load a local model before an automatic run uses it: auto (only when installed but not loaded), on, off"},
	{"warmup.timeout_s", "int", "how long loading the model may take, in seconds (10 to 900, default 120)"},
}

// settableEnv names the environment variable that overrides a settable key.
var settableEnv = map[string]string{
	"paths.db": "SESSION_INDEX_DB", "paths.profile": "SESSION_INDEX_PROFILE", "paths.peers": "SESSION_INDEX_PEERS",
	"embed.model": "SESSION_INDEX_EMBED_MODEL", "summarize.model": "SESSION_INDEX_SUMMARIZE_MODEL",
}

// sourceOf says where the value of a settable key comes from.
func sourceOf(key string, file map[string]any, eff map[string]any, getenv func(string) string) string {
	if env := settableEnv[key]; env != "" && config.WithLegacy(getenv)(env) != "" {
		return "env " + env
	}
	section, name, _ := strings.Cut(key, ".")
	if sec, ok := file[section].(map[string]any); ok {
		if _, ok := sec[name]; ok {
			return "config.json"
		}
	}
	if pv, ok := eff["_preset_values"].(map[string]any); ok {
		if v, ok := pv[key].(string); ok {
			if i := strings.LastIndex(v, "(preset "); i >= 0 {
				return "preset " + strings.TrimSuffix(v[i+len("(preset "):], ")")
			}
		}
	}
	return "default"
}

// configJSON is the config/1 document: the effective configuration and the
// keys `config set` accepts with their current and default values.
func configJSON(c config.Config, path, src string, getenv func(string) string) ([]byte, error) {
	var eff map[string]any
	if err := json.Unmarshal(config.Effective(c, src, getenv), &eff); err != nil {
		return nil, err
	}
	var def map[string]any
	if err := json.Unmarshal(config.Effective(config.Config{}, "", func(string) string { return "" }), &def); err != nil {
		return nil, err
	}
	file := map[string]any{}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &file)
	}
	set := make([]settableInfo, 0, len(settableMeta))
	for _, m := range settableMeta {
		set = append(set, settableInfo{Key: m.key, Type: m.typ, Value: dotted(eff, m.key, m.typ), Default: dotted(def, m.key, m.typ), Source: sourceOf(m.key, file, eff, getenv), Help: m.help})
	}
	return json.MarshalIndent(map[string]any{"schema": configSchema, "file": path, "preset": c.Active.Describe(), "effective": eff, "settable": set}, "", "  ")
}

// dotted reads "section.name" from the effective document; a key the document
// leaves out (an empty value) reads as the zero value of its type.
func dotted(doc map[string]any, key, typ string) any {
	section, name, _ := strings.Cut(key, ".")
	if sec, ok := doc[section].(map[string]any); ok {
		if v, ok := sec[name]; ok && v != nil {
			return v
		}
	}
	switch typ {
	case "bool":
		return false
	case "int":
		return 0
	case "list":
		return []any{}
	}
	return ""
}
