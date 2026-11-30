package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/store"
	tokuse "github.com/wamra/session-index/internal/usage"
)

func TestCLIUsageReportBackfillAndDashboard(t *testing.T) {
	root, _ := seedRoot(t)
	line := func(uuid, id, model, agent string, out int) string {
		return fmt.Sprintf(`{"type":"assistant","uuid":%q,"sessionId":%q,"timestamp":"2026-01-02T10:00:00Z","attributionAgent":%q,"message":{"role":"assistant","id":%q,"model":%q,"usage":{"input_tokens":1000000,"output_tokens":%d,"service_tier":"standard"},"content":[{"type":"text","text":"</script><b>x"}]}}`,
			uuid, tsid, agent, id, model, out) + "\n"
	}
	p := filepath.Join(root, "proj", tsid+".jsonl")
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	// msg_1 is written twice (two content blocks): it must count once.
	f.WriteString(line("b1", "msg_1", "claude-opus-5-5", "", 1000000) + line("b2", "msg_1", "claude-opus-5-5", "", 1000000) +
		line("b3", "msg_2", "claude-haiku-4-5-20251001", "Explore", 1000000))
	f.Close()
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	code, out, e := runCLI(t, "usage", "--by", "agent,model", "--json")
	if code != 0 || e != "" {
		t.Fatalf("usage %d %q", code, e)
	}
	var got struct {
		Groups []struct {
			Key      string
			Requests int
			Cost     float64 `json:"cost_usd"`
		}
		Total struct {
			Requests, Sessions int
			Cost               float64 `json:"cost_usd"`
		}
		PricingAsOf string `json:"pricing_as_of"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	// Opus 5.5: 4 + 20 per MTok; Haiku 4.5: 1 + 5.
	if got.Total.Requests != 2 || got.Total.Sessions != 1 || got.Total.Cost != 30 || got.PricingAsOf == "" || len(got.Groups) != 2 ||
		got.Groups[0].Key != "main | claude-opus-5-5" || got.Groups[0].Cost != 24 || got.Groups[1].Key != "Explore | claude-haiku-4-5-20251001" {
		t.Fatalf("%s", out)
	}
	if code, out, _ = runCLI(t, "usage", "--agent", "explore"); code != 0 || !strings.Contains(out, "claude-haiku-4-5-20251001") || strings.Contains(out, "opus") || !strings.Contains(out, "$6.00") {
		t.Fatalf("filtered table: %d %q", code, out)
	}
	if code, _, e = runCLI(t, "usage", "--by", "nope"); code != 2 || !strings.Contains(e, "unknown dimension") {
		t.Fatalf("bad dimension: %d %q", code, e)
	}
	if code, out, e = runCLI(t, "usage", "backfill", "--full"); code != 0 || !strings.Contains(out, "usage table has 2 rows") {
		t.Fatalf("backfill: %d %q %q", code, out, e)
	}
	dash := filepath.Join(t.TempDir(), "d", "usage.html")
	code, out, e = runCLI(t, "usage", "dashboard", "--out", dash)
	if code != 0 || strings.TrimSpace(out) != dash {
		t.Fatalf("dashboard: %d %q %q", code, out, e)
	}
	b, err := os.ReadFile(dash)
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)
	if !strings.Contains(page, `"claude-opus-5-5"`) || strings.Contains(page, "/*USAGE_DATA*/null") || !strings.Contains(page, `"2026-01-02"`) {
		t.Fatal("dashboard has no data")
	}
	if fi, _ := os.Stat(dash); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("dashboard mode %v", fi.Mode().Perm())
	}
}

// An archive from before the usage table says so instead of reporting zeros silently.
func TestCLIUsageWarnsUntilBackfilled(t *testing.T) {
	_, db := seedRoot(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM meta WHERE key=?`, store.UsageBackfillKey); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if code, _, e := runCLI(t, "usage"); code != 0 || !strings.Contains(e, "usage backfill") {
		t.Fatalf("want reminder: %d %q", code, e)
	}
	if code, _, e := runCLI(t, "usage", "backfill"); code != 0 {
		t.Fatalf("backfill %d %s", code, e)
	}
	if code, _, e := runCLI(t, "usage"); code != 0 || e != "" {
		t.Fatalf("reminder after backfill: %d %q", code, e)
	}
}

// usageLine is one assistant line with a million input and output tokens.
func usageLine(sid, uuid, msg, model string) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":%q,"sessionId":%q,"timestamp":"2026-01-02T10:00:00Z","message":{"role":"assistant","id":%q,"model":%q,"usage":{"input_tokens":1000000,"output_tokens":1000000},"content":[{"type":"text","text":"x"}]}}`,
		uuid, sid, msg, model) + "\n"
}

// The report adds every peer archive to the own one, counts a request that is
// in both once, and --own leaves the peers out.
func TestCLIUsageAcrossPeerArchives(t *testing.T) {
	root, ownDB := seedRoot(t)
	appendLine := func(dir, sid, text string) {
		t.Helper()
		p := filepath.Join(dir, "proj", sid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(text)
		f.Close()
	}
	// The other machine's archive: one request of its own and one that this machine also holds.
	const peerSID = "33333333-3333-3333-3333-333333333333"
	peerRoot := t.TempDir()
	peerDB := filepath.Join(t.TempDir(), "peer", "archive.db")
	appendLine(peerRoot, peerSID, usageLine(peerSID, "p1", "msg_peer", "claude-haiku-4-5"))
	appendLine(peerRoot, tsid, usageLine(tsid, "b1", "msg_shared", "claude-opus-5-5"))
	t.Setenv("SESSION_INDEX_DB", peerDB)
	t.Setenv("SESSION_INDEX_ROOT", peerRoot)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("peer sweep %d %s", code, e)
	}
	// This machine's archive.
	appendLine(root, tsid, usageLine(tsid, "b1", "msg_shared", "claude-opus-5-5"))
	t.Setenv("SESSION_INDEX_DB", ownDB)
	t.Setenv("SESSION_INDEX_ROOT", root)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("own sweep %d %s", code, e)
	}
	t.Setenv("SESSION_INDEX_PEERS", peerDB+string(os.PathListSeparator)+filepath.Join(t.TempDir(), "missing.db"))

	type report struct {
		Total struct {
			Requests, Sessions int
			Cost               float64 `json:"cost_usd"`
		}
		Archives []string
	}
	read := func(args ...string) (report, string) {
		t.Helper()
		code, out, e := runCLI(t, append([]string{"usage", "--json"}, args...)...)
		if code != 0 {
			t.Fatalf("usage %v: %d %s", args, code, e)
		}
		var r report
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return r, e
	}
	// Opus 5.5: 4 + 20; Haiku 4.5: 1 + 5. The shared request counts once.
	all, note := read()
	if all.Total.Requests != 2 || all.Total.Sessions != 2 || all.Total.Cost != 30 || len(all.Archives) != 2 {
		t.Fatalf("with peers: %+v", all)
	}
	if !strings.Contains(note, "skipping peer") || !strings.Contains(note, "missing.db") {
		t.Fatalf("an unreadable peer must be named: %q", note)
	}
	own, _ := read("--own")
	if own.Total.Requests != 1 || own.Total.Cost != 24 || len(own.Archives) != 1 {
		t.Fatalf("--own: %+v", own)
	}
	if code, out, _ := runCLI(t, "usage"); code != 0 || !strings.Contains(out, "archives: ") || !strings.Contains(out, "--own") {
		t.Fatalf("the table must name the archives: %q", out)
	}
}

// Prices in the config replace the built-in ones in the report, and
// `usage prices` shows where each figure comes from.
func TestCLIUsagePricesFromConfig(t *testing.T) {
	root, _ := seedRoot(t)
	p := filepath.Join(root, "proj", tsid+".jsonl")
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(usageLine(tsid, "b1", "msg_1", "claude-opus-5-5") + usageLine(tsid, "b2", "msg_2", "local-model"))
	f.Close()
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	t.Cleanup(func() { tokuse.SetPricing(tokuse.PricingConfig{}) })
	cfg := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("SESSION_INDEX_CONFIG", cfg)
	write := func(js string) {
		t.Helper()
		if err := os.WriteFile(cfg, []byte(js), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"pricing": {"models": {
		"claude-opus-5-5": {"input": 1, "output": 2},
		"local-model": {"input": 0.5, "output": 0.5, "cache_read": 0, "cache_write_5m": 0, "cache_write_1h": 0}}}}`)
	code, out, e := runCLI(t, "usage", "--by", "none", "--json")
	if code != 0 {
		t.Fatalf("usage %d %s", code, e)
	}
	var got struct {
		Total struct {
			Cost float64 `json:"cost_usd"`
		}
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.Total.Cost != 4 {
		t.Fatalf("cost with config prices: %v %s", err, out)
	}
	code, out, e = runCLI(t, "usage", "prices")
	if code != 0 || !strings.Contains(out, "local-model") || !strings.Contains(out, "config") || !strings.Contains(out, "built-in") || !strings.Contains(out, "CACHE WRITE 1H") {
		t.Fatalf("prices: %d %q %q", code, out, e)
	}
	if code, out, _ = runCLI(t, "config"); code != 0 || !strings.Contains(out, `"pricing"`) || !strings.Contains(out, `"local-model"`) {
		t.Fatalf("config must show the pricing section: %q", out)
	}
	write(`{"pricing": {"models": {"new-model": {"input": 1}}}}`)
	if code, _, e = runCLI(t, "usage"); code != 1 || !strings.Contains(e, "needs every price") {
		t.Fatalf("a bad pricing section must stop the report: %d %q", code, e)
	}
}
