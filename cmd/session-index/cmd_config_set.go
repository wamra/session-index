package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/wamra/session-index/internal/config"
)

// settable lists the config keys `config set` writes and how a value is read.
// It is the set a settings form can carry: one scalar each, nothing that
// needs a rebuild to stay consistent except where the key's note says so.
var settable = map[string]func(string) (any, error){
	"paths.db":                      setString,
	"paths.profile":                 setString,
	"paths.publish":                 setString,
	"paths.peers":                   setList,
	"publish.enabled":               setBool,
	"publish.idle_minutes":          setInt,
	"publish.max_hours":             setInt,
	"publish.keep_daily":            setInt,
	"publish.keep_weekly":           setInt,
	"embed.model":                   setString,
	"summarize.model":               setString,
	"summarize.enabled":             setBool,
	"summarize.auto_budget_minutes": setInt,
	"warmup.mode":                   setString,
	"warmup.timeout_s":              setInt,
}

func setString(v string) (any, error) { return strings.TrimSpace(v), nil }

func setBool(v string) (any, error) {
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		return nil, fmt.Errorf("want true or false, got %q", v)
	}
	return b, nil
}

func setInt(v string) (any, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return nil, fmt.Errorf("want a whole number of 0 or more, got %q", v)
	}
	return n, nil
}

// setList reads paths separated by ";" or line breaks.
func setList(v string) (any, error) {
	out := []any{}
	for _, e := range strings.FieldsFunc(v, func(r rune) bool { return r == ';' || r == '\n' || r == '\r' }) {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}
	return out, nil
}

func settableKeys() string {
	keys := make([]string, 0, len(settable))
	for k := range settable {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

// configSet applies KEY=VALUE pairs to the config file, keeping everything
// else in it. An empty value removes the key, which restores its default. The
// file is written only when the result is a valid config and differs from
// what is there.
func configSet(path string, pairs []string, out, errw io.Writer) int {
	if len(pairs) == 0 {
		fmt.Fprintf(errw, "config set: usage: config set KEY=VALUE... (keys: %s)\n", settableKeys())
		return 2
	}
	doc := map[string]any{}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	old, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(old, &doc); err != nil {
			fmt.Fprintf(errw, "config set: %s is not valid JSON (%v); fix or remove it first\n", path, err)
			return 1
		}
	case errors.Is(err, fs.ErrNotExist):
	default:
		fmt.Fprintf(errw, "config set: %v\n", err)
		return 1
	}
	var done []string
	for _, p := range pairs {
		key, val, ok := strings.Cut(p, "=")
		parse := settable[key]
		if !ok || parse == nil {
			fmt.Fprintf(errw, "config set: %q is not KEY=VALUE with a settable key (%s)\n", p, settableKeys())
			return 2
		}
		v, err := parse(val)
		if err != nil {
			fmt.Fprintf(errw, "config set: %s: %v\n", key, err)
			return 2
		}
		section, name, _ := strings.Cut(key, ".")
		sec, _ := doc[section].(map[string]any)
		if sec == nil {
			sec = map[string]any{}
		}
		empty := v == "" || strings.TrimSpace(val) == ""
		if l, isList := v.([]any); isList {
			empty = len(l) == 0
		}
		if empty {
			delete(sec, name)
			done = append(done, key+" (default)")
		} else {
			sec[name] = v
			done = append(done, fmt.Sprintf("%s=%v", key, v))
		}
		if len(sec) == 0 {
			delete(doc, section)
		} else {
			doc[section] = sec
		}
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		fmt.Fprintf(errw, "config set: %v\n", err)
		return 1
	}
	b = append(b, '\n')
	// The result must load as a config before it replaces the file.
	tmp := fmt.Sprintf("%s.tmp-%d", path, os.Getpid())
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fmt.Fprintf(errw, "config set: %v\n", err)
		return 1
	}
	if err := os.WriteFile(tmp, b, mode); err != nil {
		fmt.Fprintf(errw, "config set: %v\n", err)
		return 1
	}
	c, _, err := config.Load(tmp, func(string) string { return "" })
	if err == nil {
		err = c.Resolved().Validate()
	}
	if err != nil {
		os.Remove(tmp)
		fmt.Fprintf(errw, "config set: not saved: %s\n", strings.ReplaceAll(err.Error(), tmp, path))
		return 1
	}
	if bytes.Equal(bytes.TrimSpace(old), bytes.TrimSpace(b)) {
		os.Remove(tmp)
		fmt.Fprintln(out, "config: unchanged")
		return 0
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		fmt.Fprintf(errw, "config set: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "config: saved %s to %s\n", strings.Join(done, ", "), path)
	return 0
}
