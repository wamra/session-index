package ingest

import (
	"context"
	"database/sql"
	"encoding/json"
	"path"
	"sort"
	"strings"

	"github.com/wamra/session-index/internal/jsonl"
	"github.com/wamra/session-index/internal/metrics"
	"github.com/wamra/session-index/internal/zst"
)

// lookupOps are the operations of the indexes that answer a question an agent
// would otherwise grep for. Every other operation (status, index, version,
// doctor, ...) is housekeeping.
var lookupOps = map[string]bool{
	"search": true, "chunks": true, "show": true, "callers": true, "callees": true,
	"graph": true, "impact": true, "path": true, "trace": true, "coverage": true,
	"commands": true, "files": true, "open_items": true,
}

// IndexCall is one lookup of an index plugin, read from a tool call.
type IndexCall struct {
	Plugin    string // session-index, code-index or specs-index
	Op        string // the MCP tool name, or the subcommand of the command
	TestBuild bool   // a Bash call of a binary that is a test build, not the installed plugin
}

// ParseIndexCall says whether a tool call is a lookup of one of the three
// indexes, and which. MCP calls are read from the tool name, both forms
// ToolClass accepts. A Bash command is cut like bashClass cuts it, plus at
// newlines; the first segment whose binary is an index and whose subcommand
// (the first word not starting with "-") is a lookup op is the call. A binary
// word containing "/tmp" or "$", starting with "./" or "../", or containing
// "/dist/" is a test build (a "$B" binary has an unknown name, so it is not
// an index call at all). Housekeeping and other calls give false.
func ParseIndexCall(name string, input []byte) (IndexCall, bool) {
	if name != "Bash" {
		loc := indexServer.FindStringSubmatchIndex(name)
		if loc == nil {
			return IndexCall{}, false
		}
		op := name[loc[1]:]
		if !lookupOps[op] {
			return IndexCall{}, false
		}
		return IndexCall{Plugin: name[loc[4]:loc[5]], Op: op}, true
	}
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(input, &in) != nil {
		return IndexCall{}, false
	}
	for _, seg := range segmentSplit.Split(strings.ReplaceAll(in.Command, "\n", ";"), -1) {
		words := strings.Fields(seg)
		for len(words) > 0 && envAssign.MatchString(words[0]) {
			words = words[1:]
		}
		if len(words) == 0 || words[0] == "cd" {
			continue
		}
		bin := strings.Trim(words[0], `"'`)
		plugin := path.Base(bin)
		if shellWordClass[plugin] != ClassIndex {
			continue
		}
		op := ""
		for _, w := range words[1:] {
			if !strings.HasPrefix(w, "-") {
				op = w
				break
			}
		}
		if !lookupOps[op] {
			continue
		}
		test := strings.Contains(bin, "/tmp") || strings.Contains(bin, "$") ||
			strings.HasPrefix(bin, "./") || strings.HasPrefix(bin, "../") || strings.Contains(bin, "/dist/")
		return IndexCall{Plugin: plugin, Op: op, TestBuild: test}, true
	}
	return IndexCall{}, false
}

// ToolUseHistory is what the lookups of the indexes in the archive add up to,
// with the baseline of the savings rule applied to each call. It stands in for
// a plugin's own ledger for the time before the ledger began.
type ToolUseHistory struct {
	Rule              int                  `json:"rule"`
	Params            ToolUseHistoryParams `json:"params"`
	SkippedTestBuilds int64                `json:"skipped_test_builds"`
	Rows              []ToolUseHistoryRow  `json:"rows"`
}

// ToolUseHistoryParams are the constants of the rule the baseline used.
type ToolUseHistoryParams struct {
	GrepBytes int64 `json:"grep_bytes"`
	ReadCap   int64 `json:"read_cap"`
	ReadFiles int   `json:"read_files"`
}

// ToolUseHistoryRow is one hour (UTC), plugin and op.
type ToolUseHistoryRow struct {
	Hour   string `json:"hour"`
	Plugin string `json:"plugin"`
	Op     string `json:"op"`
	Calls  int64  `json:"calls"`
	Zero   int64  `json:"zero"` // always 0: the hit count of a past call is not known
	OutB   int64  `json:"out_b"`
	BaseB  int64  `json:"base_b"`
	BaseC  int64  `json:"base_c"`
}

// historyBaseline is the baseline of one call of op: what grepping would have
// cost, since the size of the files at that time is not known. show and chunks
// replace nothing.
func historyBaseline(op string) (bytes, calls int64) {
	if op == "show" || op == "chunks" {
		return 0, 0
	}
	return metrics.GrepBytes + metrics.ReadCap*metrics.ReadFiles, 1 + metrics.ReadFiles
}

// computeHistory reads the calls of class index that have a result and opens
// only their records. The history is nil when no call is left to report; the
// map holds the calls of test builds it left out.
func computeHistory(ctx context.Context, db *sql.DB) (*ToolUseHistory, map[callID]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT c.name, c.ts, c.result_bytes, c.idx, c.record_id, r.raw
		FROM tool_calls c JOIN records r ON r.id = c.record_id
		WHERE c.class = ? AND c.result_bytes IS NOT NULL AND c.ts IS NOT NULL AND length(c.ts) >= 13
		ORDER BY c.record_id, c.idx`, ClassIndex)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	testBuilds := map[callID]bool{}
	type key struct{ hour, plugin, op string }
	agg := map[key]*ToolUseHistoryRow{}
	var skipped int64
	for rows.Next() {
		var name, ts string
		var res int64
		var idx int
		var record int64
		var raw []byte
		if err := rows.Scan(&name, &ts, &res, &idx, &record, &raw); err != nil {
			return nil, nil, err
		}
		var input []byte
		if name == "Bash" {
			line, err := zst.Decompress(raw)
			if err != nil || len(line) == 0 {
				continue
			}
			rec, _ := jsonl.Parse(line)
			if rec.Msg == nil || idx >= len(rec.Msg.ToolUses) {
				continue
			}
			input = rec.Msg.ToolUses[idx].InputJSON
		}
		call, ok := ParseIndexCall(name, input)
		if !ok {
			continue
		}
		if call.TestBuild {
			skipped++
			testBuilds[callID{record, idx}] = true
			continue
		}
		k := key{ts[:13], call.Plugin, call.Op}
		r := agg[k]
		if r == nil {
			r = &ToolUseHistoryRow{Hour: k.hour, Plugin: k.plugin, Op: k.op}
			agg[k] = r
		}
		bb, bc := historyBaseline(call.Op)
		r.Calls++
		r.OutB += res
		r.BaseB += bb
		r.BaseC += bc
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(agg) == 0 {
		return nil, testBuilds, nil
	}
	h := &ToolUseHistory{
		Rule:              metrics.RuleVersion,
		Params:            ToolUseHistoryParams{GrepBytes: metrics.GrepBytes, ReadCap: metrics.ReadCap, ReadFiles: metrics.ReadFiles},
		SkippedTestBuilds: skipped,
		Rows:              make([]ToolUseHistoryRow, 0, len(agg)),
	}
	for _, r := range agg {
		h.Rows = append(h.Rows, *r)
	}
	sort.Slice(h.Rows, func(i, j int) bool {
		a, b := h.Rows[i], h.Rows[j]
		if a.Hour != b.Hour {
			return a.Hour < b.Hour
		}
		if a.Plugin != b.Plugin {
			return a.Plugin < b.Plugin
		}
		return a.Op < b.Op
	})
	return h, testBuilds, nil
}
