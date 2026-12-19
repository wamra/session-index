package main

import (
	"encoding/json"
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
	Help    string   `json:"help"`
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
}

// configJSON is the config/1 document: the effective configuration and the
// keys `config set` accepts with their current and default values.
func configJSON(c config.Config, file, src string, getenv func(string) string) ([]byte, error) {
	var eff map[string]any
	if err := json.Unmarshal(config.Effective(c, src, getenv), &eff); err != nil {
		return nil, err
	}
	var def map[string]any
	if err := json.Unmarshal(config.Effective(config.Config{}, "", func(string) string { return "" }), &def); err != nil {
		return nil, err
	}
	set := make([]settableInfo, 0, len(settableMeta))
	for _, m := range settableMeta {
		set = append(set, settableInfo{Key: m.key, Type: m.typ, Value: dotted(eff, m.key, m.typ), Default: dotted(def, m.key, m.typ), Help: m.help})
	}
	return json.MarshalIndent(map[string]any{"schema": configSchema, "file": file, "effective": eff, "settable": set}, "", "  ")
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
