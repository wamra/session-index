package metrics

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Baseline rule version 1. A call's saving is measured against what an agent
// would have put into its context without the index: one grep-class result
// per search step plus the first files read after it.
//
// Calibration (2026-12-21, from the tool results of 19,854 grep-class and
// 24,924 read-class calls in one session archive): the mean grep-class result
// was 2,298 bytes, the mean read-class result 3,513 bytes, and 0.92 read-class
// calls followed each grep-class call (41 % of greps were followed by a read).
// Means, not medians, because the totals are sums. ToolOutputCap is an
// assumption, not a calibrated value: the most a tool result is taken to hold
// before the host truncates it.
const (
	RuleVersion   = 1
	GrepBytes     = 2298  // bytes one grep-class result puts into context
	ReadCap       = 3513  // most bytes counted for one file read
	ReadFiles     = 1     // files read per grep step
	ToolOutputCap = 30000 // most bytes counted for one grep over transcript lines
)

// Params is the parameter set of the baseline rule, as status reports it.
type Params struct {
	GrepBytes     int64 `json:"grep_bytes"`
	ReadCap       int64 `json:"read_cap"`
	ReadFiles     int   `json:"read_files"`
	ToolOutputCap int64 `json:"tool_output_cap"`
}

// CurrentParams returns the constants of RuleVersion.
func CurrentParams() Params {
	return Params{GrepBytes: GrepBytes, ReadCap: ReadCap, ReadFiles: ReadFiles, ToolOutputCap: ToolOutputCap}
}

// Baseline is what grepping would have cost for a search that took greps steps
// and found files of these on-disk sizes (distinct files behind the results,
// best first; unreadable ones left out). No files means the search found
// nothing: the greps would have run and returned nothing.
func Baseline(greps int, fileSizes []int64) (bytes int64, calls int) {
	if greps < 1 {
		greps = 1
	}
	if len(fileSizes) == 0 {
		return 0, greps
	}
	bytes = int64(greps) * GrepBytes
	calls = greps
	for i, s := range fileSizes {
		if i >= ReadFiles*greps {
			break
		}
		if s > ReadCap {
			s = ReadCap
		}
		if s > 0 {
			bytes += s
		}
		calls++
	}
	return bytes, calls
}

// BaselineLines is the baseline of a search whose grep target is archived
// transcript lines: one grep returning the hits' records, capped.
func BaselineLines(lineBytes []int64) (bytes int64, calls int) {
	if len(lineBytes) == 0 {
		return 0, 1
	}
	for _, b := range lineBytes {
		bytes += b
	}
	if bytes > ToolOutputCap {
		bytes = ToolOutputCap
	}
	return bytes, 1
}

// Caller says who ran a command: the value of the environment variable
// envName if it is agent, human, lab or other; else agent when CLAUDECODE=1;
// else human when stdout is a terminal; else other.
func Caller(envName string, stdoutIsTTY bool) string {
	if envName != "" {
		switch v := strings.ToLower(strings.TrimSpace(os.Getenv(envName))); v {
		case "agent", "human", "lab", "other":
			return v
		}
	}
	if os.Getenv("CLAUDECODE") == "1" {
		return "agent"
	}
	if stdoutIsTTY {
		return "human"
	}
	return "other"
}

// CountingWriter passes writes on and counts the bytes written.
type CountingWriter struct {
	w io.Writer
	n int64
}

// NewCountingWriter wraps w.
func NewCountingWriter(w io.Writer) *CountingWriter { return &CountingWriter{w: w} }

// Write implements io.Writer.
func (c *CountingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// N is the number of bytes written so far.
func (c *CountingWriter) N() int64 { return c.n }

// Savings is the data a savings-bearing event carries besides its own fields.
type Savings struct {
	OutB  int64  // bytes the command wrote to stdout
	BaseB int64  // baseline bytes
	BaseC int    // baseline tool calls
	By    string // caller: agent, human, lab, other
}

// Cmd is one command that is not a search: a graph, trace or coverage call.
type Cmd struct {
	Op     string // callers, callees, graph, impact, path, trace, coverage
	N      int    // results returned
	Dur    time.Duration
	Saving Savings
}

// Command logs one call event.
func (r *Recorder) Command(c Cmd) {
	if r == nil {
		return
	}
	n := c.N
	e := event{T: r.now().UTC().Format(time.RFC3339), E: "call", Op: c.Op, N: &n, Ms: c.Dur.Milliseconds()}
	e.setSavings(c.Saving)
	r.write(e)
}

// OpenedSaving logs an open like Opened and adds the savings data.
func (r *Recorder) OpenedSaving(s Savings, ids ...string) {
	if r == nil {
		return
	}
	e := event{T: r.now().UTC().Format(time.RFC3339), E: "open"}
	for _, id := range ids {
		e.IDs = append(e.IDs, Hash(id))
	}
	e.setSavings(s)
	r.write(e)
}

func (e *event) setSavings(s Savings) {
	e.OutB, e.BaseB, e.BaseC, e.By, e.Rv = s.OutB, s.BaseB, s.BaseC, s.By, RuleVersion
}

// ---- rollup -----------------------------------------------------------------

// rollupPath is the file beside the log that holds what trimming dropped.
func rollupPath(logPath string) string {
	return strings.TrimSuffix(logPath, ".jsonl") + "-savings.json"
}

type rollupFile struct {
	Through string       `json:"through"` // t of the last folded event
	Since   string       `json:"since"`
	Last    string       `json:"last"`
	Rows    []SavingsRow `json:"rows"`
}

type rowKey struct {
	day, by, kind, op string
	rule              int
}

func (e event) savingsKind() string {
	switch e.E {
	case "search", "open", "call":
		return e.E
	}
	return ""
}

func (e event) savingsOp() string {
	switch e.E {
	case "call":
		return e.Op
	case "search":
		return "search"
	}
	return "open"
}

// add folds one savings-bearing event into rows.
func addEvent(rows map[rowKey]*SavingsRow, e event) {
	by := e.By
	if by == "" {
		by = "other"
	}
	k := rowKey{e.T[:10], by, e.savingsKind(), e.savingsOp(), e.Rv}
	r := rows[k]
	if r == nil {
		r = &SavingsRow{Day: k.day, Rule: k.rule, By: k.by, Kind: k.kind, Op: k.op}
		rows[k] = r
	}
	r.Calls++
	if e.N != nil && *e.N == 0 && e.E != "open" {
		r.Zero++
	}
	r.OutB += e.OutB
	r.BaseB += e.BaseB
	r.BaseC += int64(e.BaseC)
}

func isSavings(e event) bool { return e.Rv > 0 && len(e.T) >= 10 && e.savingsKind() != "" }

func loadRollup(logPath string) rollupFile {
	var ru rollupFile
	if b, err := os.ReadFile(rollupPath(logPath)); err == nil {
		if json.Unmarshal(b, &ru) != nil {
			ru = rollupFile{}
		}
	}
	return ru
}

// foldRollup adds the savings-bearing events in dropped (log lines about to be
// removed) to the rollup file, skipping those the rollup already holds.
func foldRollup(logPath string, dropped []byte) error {
	ru := loadRollup(logPath)
	rows := map[rowKey]*SavingsRow{}
	for _, r := range ru.Rows {
		r := r
		rows[rowKey{r.Day, r.By, r.Kind, r.Op, r.Rule}] = &r
	}
	through := ru.Through
	changed := false
	for _, line := range strings.Split(string(dropped), "\n") {
		var e event
		if line == "" || json.Unmarshal([]byte(line), &e) != nil || !isSavings(e) || e.T <= ru.Through {
			continue
		}
		addEvent(rows, e)
		changed = true
		if e.T > through {
			through = e.T
		}
		if ru.Since == "" || e.T < ru.Since {
			ru.Since = e.T
		}
		if e.T > ru.Last {
			ru.Last = e.T
		}
	}
	if !changed {
		return nil
	}
	ru.Through = through
	ru.Rows = sortRows(rows)
	b, err := json.Marshal(ru)
	if err != nil {
		return err
	}
	tmp := rollupPath(logPath) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, rollupPath(logPath))
}

const lockStale = 60 * time.Second

// lockTrim takes the trim lock; false means another process holds it.
func lockTrim(path string) (release func(), ok bool) {
	lock := path + ".lock"
	for try := 0; try < 2; try++ {
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			f.Close()
			return func() { os.Remove(lock) }, true
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, false
		}
		st, serr := os.Stat(lock)
		if serr != nil || time.Since(st.ModTime()) < lockStale {
			return nil, false
		}
		os.Remove(lock) // stale: take over
	}
	return nil, false
}

// cutPoint returns where the kept part of b starts: the line after the one
// holding the middle. When the dropped part holds savings-bearing events the
// cut is moved to a change of t, so that a reader can tell folded events from
// kept ones by t alone. -1: nothing to drop.
func cutPoint(b []byte) int {
	half := len(b) / 2
	i := strings.IndexByte(string(b[half:]), '\n')
	if i < 0 {
		return -1
	}
	cut := half + i + 1
	if !hasSavings(b[:cut]) {
		return cut
	}
	lines := strings.SplitAfter(string(b), "\n")
	starts := make([]int, 0, len(lines))
	off := 0
	for _, l := range lines {
		starts = append(starts, off)
		off += len(l)
	}
	tOf := func(l string) string {
		var e struct {
			T string `json:"t"`
		}
		json.Unmarshal([]byte(l), &e)
		return e.T
	}
	n := len(lines)
	if n > 0 && lines[n-1] == "" {
		n--
	}
	idx := sort.SearchInts(starts, cut) // line that starts at cut
	for k := idx; k < n; k++ {
		if k > 0 && tOf(lines[k-1]) != tOf(lines[k]) {
			return starts[k]
		}
	}
	for k := idx - 1; k >= 1; k-- {
		if k < n && tOf(lines[k-1]) != tOf(lines[k]) {
			return starts[k]
		}
	}
	return -1
}

func hasSavings(b []byte) bool {
	for _, line := range strings.Split(string(b), "\n") {
		var e event
		if line != "" && json.Unmarshal([]byte(line), &e) == nil && isSavings(e) {
			return true
		}
	}
	return false
}

// ---- reading ----------------------------------------------------------------

// SavingsRow is the savings-bearing calls of one day, caller, kind and op
// under one rule version.
type SavingsRow struct {
	Day   string `json:"day"`
	Rule  int    `json:"rule"`
	By    string `json:"by"`
	Kind  string `json:"kind"` // search | open | call
	Op    string `json:"op"`
	Calls int64  `json:"calls"`
	Zero  int64  `json:"zero"`
	OutB  int64  `json:"out_b"`
	BaseB int64  `json:"base_b"`
	BaseC int64  `json:"base_c"`
}

// SavingsStats is the savings block of status --json.
type SavingsStats struct {
	Rule   int          `json:"rule"`
	Params Params       `json:"params"`
	Since  string       `json:"since"`
	Last   string       `json:"last"`
	Rows   []SavingsRow `json:"rows"`
}

func sortRows(m map[rowKey]*SavingsRow) []SavingsRow {
	rows := make([]SavingsRow, 0, len(m))
	for _, r := range m {
		rows = append(rows, *r)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Day != b.Day {
			return a.Day < b.Day
		}
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		if a.By != b.By {
			return a.By < b.By
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Op < b.Op
	})
	return rows
}

// ReadSavings adds up the savings-bearing events of the rollup file and the
// log of the index folder dir. Nil: there are none.
func ReadSavings(dir string) (*SavingsStats, error) {
	logPath := filepath.Join(dir, FileName)
	ru := loadRollup(logPath)
	rows := map[rowKey]*SavingsRow{}
	for _, r := range ru.Rows {
		r := r
		rows[rowKey{r.Day, r.By, r.Kind, r.Op, r.Rule}] = &r
	}
	since, last := ru.Since, ru.Last
	f, err := os.Open(logPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			var e event
			if json.Unmarshal(sc.Bytes(), &e) != nil || !isSavings(e) || e.T <= ru.Through {
				continue
			}
			addEvent(rows, e)
			if since == "" || e.T < since {
				since = e.T
			}
			if e.T > last {
				last = e.T
			}
		}
		if err := sc.Err(); err != nil {
			return nil, err
		}
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &SavingsStats{Rule: RuleVersion, Params: CurrentParams(), Since: since, Last: last, Rows: sortRows(rows)}, nil
}
