package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCLIConfigSetKeepsTheRestAndValidates(t *testing.T) {
	setHome(t, t.TempDir())
	p := filepath.Join(t.TempDir(), "sub", "config.json")
	t.Setenv("SESSION_INDEX_CONFIG", p)

	// A missing file is created.
	if code, out, e := runCLI(t, "config", "set", "paths.profile=workstation", "publish.enabled=true", "publish.idle_minutes=45", "paths.peers=/a/archive.db; /b/archive.db"); code != 0 || !strings.Contains(out, "saved") {
		t.Fatalf("set: %d %q %q", code, out, e)
	}
	// Hand-written sections survive a later set.
	var doc map[string]any
	b, _ := os.ReadFile(p)
	json.Unmarshal(b, &doc)
	doc["search"] = map[string]any{"default_k": 7}
	doc["pricing"] = map[string]any{"models": map[string]any{"my-model": map[string]any{"input": 1.5, "output": 2, "cache_read": 0.1, "cache_write_5m": 1.8, "cache_write_1h": 3}}}
	b, _ = json.Marshal(doc)
	os.WriteFile(p, b, 0o644)
	if code, _, e := runCLI(t, "config", "set", "summarize.enabled=false", "summarize.model=some-model", "summarize.auto_budget_minutes=3"); code != 0 {
		t.Fatalf("second set: %d %q", code, e)
	}
	doc = nil
	b, _ = os.ReadFile(p)
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	paths, _ := doc["paths"].(map[string]any)
	pub, _ := doc["publish"].(map[string]any)
	sum, _ := doc["summarize"].(map[string]any)
	search, _ := doc["search"].(map[string]any)
	peers, _ := paths["peers"].([]any)
	if paths["profile"] != "workstation" || pub["enabled"] != true || pub["idle_minutes"] != float64(45) || len(peers) != 2 || peers[1] != "/b/archive.db" ||
		sum["enabled"] != false || sum["model"] != "some-model" || sum["auto_budget_minutes"] != float64(3) || search["default_k"] != float64(7) || doc["pricing"] == nil {
		t.Fatalf("config after two sets: %s", b)
	}
	// The effective config shows them.
	if code, out, e := runCLI(t, "config"); code != 0 || !strings.Contains(out, `"profile": "workstation"`) {
		t.Fatalf("config: %d %q %q", code, out, e)
	}

	// The file keeps its mode.
	if runtime.GOOS != "windows" {
		os.Chmod(p, 0o600)
		if code, _, e := runCLI(t, "config", "set", "publish.max_hours=12"); code != 0 {
			t.Fatalf("set: %d %q", code, e)
		}
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", fi.Mode().Perm())
		}
	}

	// An empty value removes the key; the same values again change nothing.
	if code, _, e := runCLI(t, "config", "set", "paths.profile=", "paths.peers="); code != 0 {
		t.Fatalf("unset: %d %q", code, e)
	}
	b, _ = os.ReadFile(p)
	if strings.Contains(string(b), "profile") || strings.Contains(string(b), "peers") {
		t.Fatalf("keys not removed: %s", b)
	}
	if code, out, _ := runCLI(t, "config", "set", "publish.enabled=true"); code != 0 || !strings.Contains(out, "unchanged") {
		t.Fatalf("same value: %d %q", code, out)
	}

	// Bad input changes nothing.
	before, _ := os.ReadFile(p)
	for _, bad := range [][]string{
		{"config", "set"},
		{"config", "set", "search.rrf_k=5"},
		{"config", "set", "publish.enabled=maybe"},
		{"config", "set", "publish.max_hours=-1"},
		{"config", "set", "paths.profile"},
	} {
		if code, _, _ := runCLI(t, bad...); code == 0 {
			t.Fatalf("%v must fail", bad)
		}
	}
	after, _ := os.ReadFile(p)
	if string(before) != string(after) {
		t.Fatalf("a refused set changed the file")
	}
	if left, _ := filepath.Glob(p + ".tmp-*"); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}

	// A file that is not JSON is left alone.
	os.WriteFile(p, []byte("{not json"), 0o644)
	if code, _, e := runCLI(t, "config", "set", "paths.profile=x"); code == 0 || !strings.Contains(e, "not valid JSON") {
		t.Fatalf("invalid file: %d %q", code, e)
	}
}

func TestCLIStatsSaysWhetherTheArchiveIsEncrypted(t *testing.T) {
	seedRoot(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	if code, out, e := runCLI(t, "stats"); code != 0 || !strings.Contains(out, "encryption: off (plaintext archive)") {
		t.Fatalf("stats: %d %q %q", code, out, e)
	}
}
