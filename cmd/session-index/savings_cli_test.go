package main

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/metrics"
	"github.com/wamra/session-index/internal/store"
)

// ledgerEvent is the part of a metrics log line these tests read.
type ledgerEvent struct {
	E     string `json:"e"`
	OutB  int64  `json:"out_b"`
	BaseB int64  `json:"base_b"`
	BaseC int    `json:"base_c"`
	By    string `json:"by"`
	Rv    int    `json:"rv"`
}

func ledger(t *testing.T, db string) []ledgerEvent {
	t.Helper()
	f, err := os.Open(filepath.Join(filepath.Dir(db), metrics.FileName))
	if err != nil {
		t.Fatalf("no metrics log: %v", err)
	}
	defer f.Close()
	var evs []ledgerEvent
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e ledgerEvent
		if json.Unmarshal(sc.Bytes(), &e) == nil && e.Rv > 0 {
			evs = append(evs, e)
		}
	}
	return evs
}

// savingsFixture archives the one-session fixture and pins the caller tag
// (the environment of a test run may carry CLAUDECODE=1).
func savingsFixture(t *testing.T, caller string) (db string) {
	t.Helper()
	_, db = seedRoot(t)
	t.Setenv("CLAUDECODE", "")
	t.Setenv("SESSION_INDEX_CALLER", caller)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	return db
}

func TestSearchLedgerOutBytesAndBaselineLines(t *testing.T) {
	db := savingsFixture(t, "agent")
	for _, args := range [][]string{
		{"search", "zebrafish", "--mode", "fts"},
		{"search", "zebrafish", "--mode", "fts", "--json"},
	} {
		code, out, e := runCLI(t, args...)
		if code != 0 {
			t.Fatalf("%v: %d %s", args, code, e)
		}
		evs := ledger(t, db)
		last := evs[len(evs)-1]
		if last.E != "search" || last.OutB != int64(len(out)) || last.By != "agent" || last.Rv != metrics.RuleVersion {
			t.Fatalf("%v: ledger %+v, stdout is %d bytes", args, last, len(out))
		}
	}
	// The baseline is the archived length of the hit's record.
	code, out, _ := runCLI(t, "search", "zebrafish", "--mode", "fts", "--json")
	var js struct {
		Hits []struct {
			UUID string `json:"record_uuid"`
		} `json:"hits"`
	}
	if code != 0 || json.Unmarshal([]byte(out), &js) != nil || len(js.Hits) != 1 {
		t.Fatalf("search: %d %s", code, out)
	}
	var want int64
	st := openTestDB(t, db)
	if err := st.QueryRow(`SELECT byte_len FROM records WHERE uuid=?`, js.Hits[0].UUID).Scan(&want); err != nil {
		t.Fatal(err)
	}
	evs := ledger(t, db)
	last := evs[len(evs)-1]
	if wb, wc := metrics.BaselineLines([]int64{want}); last.BaseB != wb || last.BaseC != wc || want == 0 {
		t.Fatalf("baseline %d/%d, want %d/%d", last.BaseB, last.BaseC, wb, wc)
	}
}

func TestSearchLedgerZeroHits(t *testing.T) {
	db := savingsFixture(t, "other")
	if code, _, e := runCLI(t, "search", "nosuchtokenanywhere", "--mode", "fts"); code != 0 {
		t.Fatalf("search %d %s", code, e)
	}
	evs := ledger(t, db)
	if len(evs) != 1 || evs[0].BaseB != 0 || evs[0].BaseC != 1 || evs[0].By != "other" || evs[0].OutB == 0 {
		t.Fatalf("ledger %+v", evs)
	}
}

func TestShowLedgerOutBytes(t *testing.T) {
	db := savingsFixture(t, "human")
	code, out, e := runCLI(t, "show", tsid)
	if code != 0 {
		t.Fatalf("show %d %s", code, e)
	}
	evs := ledger(t, db)
	if len(evs) != 1 || evs[0].E != "open" || evs[0].OutB != int64(len(out)) || evs[0].By != "human" || evs[0].BaseB != 0 {
		t.Fatalf("ledger %+v, stdout is %d bytes", evs, len(out))
	}
}

func TestStatusSavingsBlock(t *testing.T) {
	savingsFixture(t, "agent")
	for _, args := range [][]string{{"search", "zebrafish", "--mode", "fts"}, {"search", "nosuchtokenanywhere", "--mode", "fts"}, {"show", tsid}} {
		if code, _, e := runCLI(t, args...); code != 0 {
			t.Fatalf("%v: %d %s", args, code, e)
		}
	}
	block := func() []byte {
		code, out, e := runCLI(t, "status", "--json")
		if code != 0 {
			t.Fatalf("status %d %s", code, e)
		}
		var doc struct {
			Indexes []struct {
				Savings json.RawMessage `json:"savings"`
			} `json:"indexes"`
		}
		if err := json.Unmarshal([]byte(out), &doc); err != nil || len(doc.Indexes[0].Savings) == 0 {
			t.Fatalf("no savings block: %v\n%s", err, out)
		}
		return doc.Indexes[0].Savings
	}
	a, b := block(), block()
	if !bytes.Equal(a, b) {
		t.Fatalf("two reads differ:\n%s\n%s", a, b)
	}
	var s metrics.SavingsStats
	if err := json.Unmarshal(a, &s); err != nil || s.Rule != metrics.RuleVersion || len(s.Rows) != 2 {
		t.Fatalf("block %s (%v)", a, err)
	}
	kinds := map[string]metrics.SavingsRow{}
	for _, r := range s.Rows {
		kinds[r.Kind] = r
	}
	if kinds["search"].Calls != 2 || kinds["search"].Zero != 1 || kinds["open"].Calls != 1 || kinds["search"].By != "agent" {
		t.Fatalf("rows %+v", s.Rows)
	}
}

func TestStatusWithoutSavingsOmitsBlock(t *testing.T) {
	savingsFixture(t, "agent")
	code, out, _ := runCLI(t, "status", "--json")
	if code != 0 || strings.Contains(out, `"savings"`) {
		t.Fatalf("status: %d %s", code, out)
	}
}

func openTestDB(t *testing.T, db string) *sql.DB {
	t.Helper()
	st, err := store.OpenReadOnly(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st.DB()
}

func toolUseBlock(t *testing.T) json.RawMessage {
	t.Helper()
	code, out, e := runCLI(t, "status", "--json")
	if code != 0 {
		t.Fatalf("status %d %s", code, e)
	}
	var doc struct {
		Indexes []struct {
			ToolUse json.RawMessage `json:"tool_use"`
		} `json:"indexes"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return doc.Indexes[0].ToolUse
}

func TestStatusToolUseBlock(t *testing.T) {
	seedAssetsFixture(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	a, b := toolUseBlock(t), toolUseBlock(t)
	if len(a) == 0 || !bytes.Equal(a, b) {
		t.Fatalf("block missing or two reads differ:\n%s\n%s", a, b)
	}
	var blk struct {
		Rows []struct {
			Class string `json:"class"`
			Calls int    `json:"calls"`
		} `json:"rows"`
		IndexCalls struct {
			Calls int `json:"calls"`
		} `json:"index_calls"`
	}
	if err := json.Unmarshal(a, &blk); err != nil {
		t.Fatal(err)
	}
	calls := map[string]int{}
	for _, r := range blk.Rows {
		calls[r.Class] += r.Calls
	}
	// The fixture calls Edit and `go build`.
	if calls["other"] != 2 || blk.IndexCalls.Calls != 0 {
		t.Fatalf("rows %+v", blk.Rows)
	}
}

func TestStatusWithoutToolCallsOmitsToolUse(t *testing.T) {
	savingsFixture(t, "agent")
	if tu := toolUseBlock(t); len(tu) != 0 {
		t.Fatalf("block on an archive without tool calls: %s", tu)
	}
}
