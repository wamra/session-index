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
