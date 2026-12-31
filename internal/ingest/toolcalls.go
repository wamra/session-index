package ingest

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"strconv"

	"github.com/wamra/session-index/internal/jsonl"
	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/usage"
	"github.com/wamra/session-index/internal/zst"
)

// toolCallsKey is the meta key of the tool_calls watermark: every record with
// an id up to its value has had its tool calls read.
const toolCallsKey = "tool_calls_through_v1"

// Meta keys of the cached tool_use block of status: the block as JSON, and the
// id of the newest record it was computed from.
const (
	toolUseKey        = "tool_use_v1"
	toolUseThroughKey = "tool_use_through_v3"
	// The markers of the block before it held history (v1) and hunts (v2). A
	// block with only one of these is computed again once, without new records.
	toolUseThroughV1 = "tool_use_through_v1"
	toolUseThroughV2 = "tool_use_through_v2"
)

// afterWindow is how many calls after a call the look for reads goes.
const afterWindow = 10

// EnrichToolCalls fills tool_calls (one row per distinct tool_use_id, the
// first live record that holds it winning) from the tool_use blocks of the
// archived assistant lines, and gives each call the size of its result. Like
// Enrich it keeps a watermark and handles one window of records per
// transaction, so the first call on an old archive walks it once and resumes
// where it was interrupted, and later calls cost one read when nothing is new.
//
// A result is archived after its call, and possibly by a later run: every
// pass that moved the watermark also fills the results of calls still without
// one. Rows are never deleted: a call that happened stays counted when its
// transcript file is rewritten and archived again.
//
// When the archive changed it recomputes the cached tool_use block (see
// RefreshToolUse). It returns the number of calls added.
func EnrichToolCalls(ctx context.Context, st *store.Store) (int, error) {
	db := st.DB()
	total, moved := 0, false
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, more, err := toolCallsOnce(ctx, db)
		total += n
		moved = moved || n > 0 || more
		if err != nil {
			return total, err
		}
		if !more {
			break
		}
	}
	// Whether a window was handled or not, a result may have arrived since.
	if _, err := db.ExecContext(ctx, `UPDATE tool_calls SET result_bytes=(SELECT max(o.inline_bytes) FROM tool_outputs o WHERE o.tool_use_id=tool_calls.tool_use_id)
		WHERE result_bytes IS NULL AND EXISTS (SELECT 1 FROM tool_outputs o WHERE o.tool_use_id=tool_calls.tool_use_id AND o.inline_bytes IS NOT NULL)`); err != nil {
		return total, err
	}
	return total, RefreshToolUse(ctx, db)
}

// toolCallsOnce handles one batch of one window in one transaction and moves
// the watermark. more is false once the watermark has reached the newest record.
func toolCallsOnce(ctx context.Context, db *sql.DB) (n int, more bool, err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, false, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return 0, false, err
	}
	committed := false
	defer func() {
		if !committed {
			conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()
	// Read under the write lock: another process may have moved the mark.
	mark := enrichMarkOf(ctx, conn, toolCallsKey)
	var top int64
	if err := conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM records`).Scan(&top); err != nil {
		return 0, false, err
	}
	if top <= mark {
		return 0, false, nil
	}
	end := min(mark+enrichWindow, top)
	type row struct {
		id      int64
		sid, ts string
		raw     []byte
	}
	rows, err := conn.QueryContext(ctx, `SELECT r.id, COALESCE(r.session_id,''), COALESCE(r.ts,''), r.raw
		FROM records r JOIN messages m ON m.record_id = r.id
		WHERE r.id > ? AND r.id <= ? AND r.superseded = 0 AND r.type = 'assistant' AND m.tool_names <> ''
		ORDER BY r.id LIMIT ?`, mark, end, enrichBatch)
	if err != nil {
		return 0, false, err
	}
	var batch []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.sid, &r.ts, &r.raw); err != nil {
			rows.Close()
			return 0, false, err
		}
		batch = append(batch, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	ins, err := conn.PrepareContext(ctx, `INSERT OR IGNORE INTO tool_calls(record_id,idx,tool_use_id,session_id,ts,name,class,input_bytes,result_bytes)
		VALUES(?,?,?,?,?,?,?,?,(SELECT max(inline_bytes) FROM tool_outputs WHERE tool_use_id=?))`)
	if err != nil {
		return 0, false, err
	}
	defer ins.Close()
	for _, r := range batch {
		line, derr := zst.Decompress(r.raw)
		if derr != nil || len(line) == 0 {
			continue
		}
		rec, _ := jsonl.Parse(line)
		if rec.Msg == nil {
			continue
		}
		for i, tu := range rec.Msg.ToolUses {
			if tu.ID == "" {
				continue
			}
			res, err := ins.ExecContext(ctx, r.id, i, tu.ID, r.sid, r.ts, tu.Name, ToolClass(tu.Name, tu.InputJSON), len(tu.InputJSON), tu.ID)
			if err != nil {
				return 0, false, err
			}
			if a, _ := res.RowsAffected(); a > 0 {
				n++
			}
		}
	}
	// A full batch stops at its last record; a short one covered the whole
	// window, so the mark moves to the window's end.
	next := end
	if len(batch) == enrichBatch {
		next = batch[len(batch)-1].id
	}
	more = next < top
	if _, err := conn.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key,value) VALUES(?,?)`, toolCallsKey, strconv.FormatInt(next, 10)); err != nil {
		return 0, false, err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return 0, false, err
	}
	committed = true
	return n, more, nil
}

func enrichMarkOf(ctx context.Context, q querier, key string) int64 {
	var v string
	if q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, key).Scan(&v) != nil {
		return 0
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n
}

// ---- the tool_use block of status ------------------------------------------

// ToolUseBlock is the tool_use block of status --json: what the archive says
// about the tools an agent called, and what followed calls of the indexes.
type ToolUseBlock struct {
	Since       string          `json:"since"`
	Last        string          `json:"last"`
	Rows        []ToolUseRow    `json:"rows"`
	Calibration ToolUseCalib    `json:"calibration"`
	IndexCalls  ToolUseIndexing `json:"index_calls"`
	// History is the lookups of the indexes in the archive, with the savings
	// baseline applied; left out when there are none.
	History *ToolUseHistory `json:"history,omitempty"`
	// Hunt is what looking something up without an index took; left out when
	// the archive has no hunt.
	Hunt *ToolUseHunt `json:"hunt,omitempty"`
}

// ToolUseHunt is the mean size of a hunt: a run of consecutive grep, read and
// find calls in one transcript file (so a subagent's calls are not mixed into
// its session's) that holds at least one grep or find. Any other call ends the
// run. Calls without a result and calls of test builds of the indexes are
// passed over, as if they were not there.
type ToolUseHunt struct {
	N         int64   `json:"n"`
	MeanBytes float64 `json:"mean_bytes"` // result bytes of one hunt
	MeanCalls float64 `json:"mean_calls"`
}

// ToolUseRow is one day and class of tool calls.
type ToolUseRow struct {
	Day        string `json:"day"` // UTC
	Class      string `json:"class"`
	Calls      int64  `json:"calls"`
	WithResult int64  `json:"with_result"`
	ResultB    int64  `json:"result_b"`
}

// ToolUseCalib is what the baseline of the savings rule is calibrated on:
// means over the calls that have a result.
type ToolUseCalib struct {
	GrepBMean          float64 `json:"grep_b_mean"`
	ReadBMean          float64 `json:"read_b_mean"`
	ReadsAfterGrepMean float64 `json:"reads_after_grep_mean"`
	GrepCalls          int64   `json:"grep_calls"`
	ReadCalls          int64   `json:"read_calls"`
}

// ToolUseIndexing is what the calls of the indexes cost and what followed
// them. Prices are USD per million tokens, a mean over the calls whose model
// the built-in price table knows; both are left out when none is.
type ToolUseIndexing struct {
	Calls          int64    `json:"calls"`
	ResultBMean    float64  `json:"result_b_mean"`
	ReadsAfterMean float64  `json:"reads_after_mean"`
	ReadBAfterMean float64  `json:"read_b_after_mean"`
	TurnsAfterMean float64  `json:"turns_after_mean"`
	PriceIn        *float64 `json:"price_in_usd_per_mtok,omitempty"`
	PriceCacheRead *float64 `json:"price_cache_read_usd_per_mtok,omitempty"`
}

// ReadToolUse returns the cached tool_use block, or nil when the archive has
// no tool calls (or predates the table). It reads one meta row, so status can
// call it as often as a dashboard polls.
func ReadToolUse(ctx context.Context, db *sql.DB) *ToolUseBlock {
	var v string
	if db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, toolUseKey).Scan(&v) != nil {
		return nil
	}
	var b ToolUseBlock
	if json.Unmarshal([]byte(v), &b) != nil {
		return nil
	}
	return &b
}

// RefreshToolUse recomputes the cached tool_use block when the archive has
// records newer than the ones it was computed from, and drops it when
// tool_calls is empty. It lives in the enrichment pass, so a status that
// polls never scans the calls.
//
// turns_after (how many API responses came after an index call in its
// session) is computed here, not stored per call: later ingests add turns to
// old calls, and only calls of the indexes need it. "After" orders responses
// by (ts, record id) of the usage table's owner line, so the response that
// made the call, whose line is not later than the call's, is never counted.
func RefreshToolUse(ctx context.Context, db *sql.DB) error {
	var top int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM records`).Scan(&top); err != nil {
		return err
	}
	if enrichMarkOf(ctx, db, toolUseThroughKey) == top && ReadToolUse(ctx, db) != nil {
		return nil
	}
	block, err := computeToolUse(ctx, db)
	if err != nil {
		return err
	}
	if block == nil {
		_, err := db.ExecContext(ctx, `DELETE FROM meta WHERE key IN (?,?,?,?)`, toolUseKey, toolUseThroughKey, toolUseThroughV1, toolUseThroughV2)
		return err
	}
	b, err := json.Marshal(block)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key,value) VALUES(?,?)`, toolUseKey, string(b)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key,value) VALUES(?,?)`, toolUseThroughKey, strconv.FormatInt(top, 10)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key IN (?,?)`, toolUseThroughV1, toolUseThroughV2); err != nil {
		return err
	}
	return tx.Commit()
}

// callID is one tool call: the record that made it and its place in it.
type callID struct {
	recordID int64
	idx      int
}

// huntSums adds up hunts.
type huntSums struct {
	n, calls, bytes int64
}

// add counts the hunts of one session's calls, given in order. skip holds the
// calls to pass over.
func (h *huntSums) add(calls []seqCall, skip map[callID]bool) {
	type run struct {
		calls, bytes int64
		searched     bool
	}
	open := map[int64]run{} // by transcript file
	end := func(file int64) {
		if r := open[file]; r.searched {
			h.n++
			h.calls += r.calls
			h.bytes += r.bytes
		}
		delete(open, file)
	}
	for _, c := range calls {
		if skip[c.id] {
			continue
		}
		switch c.class {
		case ClassGrep, ClassRead, ClassFind:
			if !c.hasResult {
				continue
			}
			r := open[c.fileID]
			r.calls++
			r.bytes += c.resultBytes
			r.searched = r.searched || c.class != ClassRead
			open[c.fileID] = r
		default:
			end(c.fileID)
		}
	}
	for file := range open {
		end(file)
	}
}

// seqCall is one call in the order of its session.
type seqCall struct {
	id          callID
	fileID      int64
	recordID    int64
	ts          string
	class       string
	resultBytes int64
	hasResult   bool
}

// readsAfter counts the read-class calls among the afterWindow calls that
// follow calls[i] and adds up their results, stopping at the first grep-,
// index- or find-class call (that call is not counted).
func readsAfter(calls []seqCall, i int) (reads int, bytes int64) {
	for j := i + 1; j < len(calls) && j <= i+afterWindow; j++ {
		switch calls[j].class {
		case ClassGrep, ClassIndex, ClassFind:
			return reads, bytes
		case ClassRead:
			reads++
			bytes += calls[j].resultBytes
		}
	}
	return reads, bytes
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }

func mean(sum float64, n int64) float64 {
	if n == 0 {
		return 0
	}
	return round2(sum / float64(n))
}

func computeToolUse(ctx context.Context, db *sql.DB) (*ToolUseBlock, error) {
	b := &ToolUseBlock{Rows: []ToolUseRow{}}
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MIN(NULLIF(ts,'')),''), COALESCE(MAX(ts),'') FROM tool_calls`).Scan(&b.Since, &b.Last); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT substr(ts,1,10), class, count(*), count(result_bytes), COALESCE(sum(result_bytes),0)
		FROM tool_calls WHERE ts IS NOT NULL AND ts <> '' GROUP BY 1, 2 ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r ToolUseRow
		if err := rows.Scan(&r.Day, &r.Class, &r.Calls, &r.WithResult, &r.ResultB); err != nil {
			rows.Close()
			return nil, err
		}
		b.Rows = append(b.Rows, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// The history comes first: it says which calls are of test builds.
	history, testBuilds, err := computeHistory(ctx, db)
	if err != nil {
		return nil, err
	}

	// Every call in the order of its session; a session's calls are held in
	// memory one session at a time. The record gives the transcript file.
	seq, err := db.QueryContext(ctx, `SELECT c.session_id, c.record_id, c.idx, COALESCE(r.file_id,0), c.ts, c.class, c.result_bytes
		FROM tool_calls c LEFT JOIN records r ON r.id = c.record_id ORDER BY c.session_id, c.ts, c.record_id, c.idx`)
	if err != nil {
		return nil, err
	}
	defer seq.Close()
	type indexCall struct {
		session string
		call    seqCall
		reads   int
		readB   int64
	}
	var (
		cal                     ToolUseCalib
		grepB, readB, grepReads float64
		ix                      []indexCall
		cur                     string
		calls                   []seqCall
		total                   int64
		hunts                   huntSums
	)
	flush := func() {
		hunts.add(calls, testBuilds)
		for i, c := range calls {
			switch c.class {
			case ClassGrep:
				if c.hasResult {
					cal.GrepCalls++
					grepB += float64(c.resultBytes)
					r, _ := readsAfter(calls, i)
					grepReads += float64(r)
				}
			case ClassRead:
				if c.hasResult {
					cal.ReadCalls++
					readB += float64(c.resultBytes)
				}
			case ClassIndex:
				r, by := readsAfter(calls, i)
				ix = append(ix, indexCall{session: cur, call: c, reads: r, readB: by})
			}
		}
		calls = calls[:0]
	}
	for seq.Next() {
		var s string
		var c seqCall
		var res sql.NullInt64
		var ts sql.NullString
		if err := seq.Scan(&s, &c.recordID, &c.id.idx, &c.fileID, &ts, &c.class, &res); err != nil {
			return nil, err
		}
		c.id.recordID = c.recordID
		c.ts, c.resultBytes, c.hasResult = ts.String, res.Int64, res.Valid
		if total > 0 && s != cur {
			flush()
		}
		cur = s
		calls = append(calls, c)
		total++
	}
	if err := seq.Err(); err != nil {
		return nil, err
	}
	if total == 0 {
		return nil, nil
	}
	flush()
	cal.GrepBMean, cal.ReadBMean = mean(grepB, cal.GrepCalls), mean(readB, cal.ReadCalls)
	cal.ReadsAfterGrepMean = mean(grepReads, cal.GrepCalls)
	b.Calibration = cal

	var (
		out                            ToolUseIndexing
		resB, reads, readAfterB, turns float64
		withRes, priced                int64
		priceIn, priceRead             float64
	)
	for _, c := range ix {
		out.Calls++
		if c.call.hasResult {
			withRes++
			resB += float64(c.call.resultBytes)
		}
		reads += float64(c.reads)
		readAfterB += float64(c.readB)
		var t int64
		if err := db.QueryRowContext(ctx, `SELECT count(DISTINCT message_id) FROM usage WHERE session_id=? AND ts IS NOT NULL AND (ts > ? OR (ts = ? AND record_id > ?))`,
			c.session, c.call.ts, c.call.ts, c.call.recordID).Scan(&t); err != nil {
			return nil, err
		}
		turns += float64(t)
		var model sql.NullString
		db.QueryRowContext(ctx, `SELECT model FROM messages WHERE record_id=?`, c.call.recordID).Scan(&model)
		if in, read, ok := usage.BuiltinRates(model.String); ok {
			priced++
			priceIn += in
			priceRead += read
		}
	}
	out.ResultBMean, out.ReadsAfterMean = mean(resB, withRes), mean(reads, out.Calls)
	out.ReadBAfterMean, out.TurnsAfterMean = mean(readAfterB, out.Calls), mean(turns, out.Calls)
	if priced > 0 {
		in, read := mean(priceIn, priced), mean(priceRead, priced)
		out.PriceIn, out.PriceCacheRead = &in, &read
	}
	b.IndexCalls = out
	b.History = history
	if hunts.n > 0 {
		b.Hunt = &ToolUseHunt{N: hunts.n, MeanBytes: mean(float64(hunts.bytes), hunts.n), MeanCalls: mean(float64(hunts.calls), hunts.n)}
	}
	return b, nil
}
