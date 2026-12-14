package ingest

import (
	"context"
	"database/sql"
	"strconv"

	"github.com/wamra/session-index/internal/jsonl"
	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/zst"
)

// enrichKey is the meta key of the enrichment watermark: every record with an
// id up to its value has its message flags and recap chunks.
const enrichKey = "enriched_through_v1"

// enrichBatch is the number of records one transaction enriches (a var so
// tests can make batches small).
var enrichBatch = 2000

// enrichWindow is the span of record ids one transaction looks at, so a
// stretch of records with nothing to do (everything this binary archived)
// never holds the write lock for long.
var enrichWindow int64 = 50000

// Enrich gives records archived without them their message flags
// (messages.is_compact_summary, is_meta) and recap chunks, reading the
// archived lines. Such records come from before those existed, and afterwards
// from an older binary that a session started before the update keeps running.
//
// It keeps a watermark, not a done flag: each call handles only records above
// the mark, in batches of one short transaction each, so the first call after
// an update walks the archive once (and resumes where it was interrupted) and
// later calls cost one read when nothing is new. Lines this binary archived
// already have both, and are passed over without being read. It returns the
// number of records it changed.
func Enrich(ctx context.Context, st *store.Store) (int, error) {
	db := st.DB()
	var mark, top int64
	mark = enrichMark(ctx, db)
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM records`).Scan(&top); err != nil {
		return 0, err
	}
	if top <= mark {
		return 0, nil
	}
	total := 0
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		n, more, err := enrichOnce(ctx, db)
		total += n
		if err != nil || !more {
			return total, err
		}
	}
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func enrichMark(ctx context.Context, q querier) int64 {
	var v string
	if q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, enrichKey).Scan(&v) != nil {
		return 0
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n
}

// enrichOnce enriches one batch of one window in one transaction and moves the watermark.
// more is false once the watermark has reached the newest record.
func enrichOnce(ctx context.Context, db *sql.DB) (n int, more bool, err error) {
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
	mark := enrichMark(ctx, conn)
	var top int64
	if err := conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(id),0) FROM records`).Scan(&top); err != nil {
		return 0, false, err
	}
	if top <= mark {
		return 0, false, nil
	}
	end := min(mark+enrichWindow, top)
	type row struct {
		id        int64
		hasMsg    bool
		raw       []byte
		sid, kind string
	}
	rows, err := conn.QueryContext(ctx, `SELECT r.id, m.record_id IS NOT NULL, r.raw, COALESCE(r.session_id,''), COALESCE(f.kind,'')
		FROM records r LEFT JOIN files f ON f.id = r.file_id LEFT JOIN messages m ON m.record_id = r.id
		WHERE r.id > ? AND r.id <= ? AND r.superseded = 0 AND (
			(m.record_id IS NOT NULL AND m.is_meta IS NULL)
			OR (r.type = 'system' AND r.subtype = ? AND NOT EXISTS (SELECT 1 FROM chunks c WHERE c.record_id = r.id)))
		ORDER BY r.id LIMIT ?`, mark, end, jsonl.RecapSubtype, enrichBatch)
	if err != nil {
		return 0, false, err
	}
	var batch []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.hasMsg, &r.raw, &r.sid, &r.kind); err != nil {
			rows.Close()
			return 0, false, err
		}
		batch = append(batch, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, false, err
	}
	stm, err := prepare(ctx, conn)
	if err != nil {
		return 0, false, err
	}
	defer stm.close()
	for _, r := range batch {
		var rec jsonl.Record
		if line, derr := zst.Decompress(r.raw); derr == nil && len(line) > 0 {
			rec, _ = jsonl.Parse(line) // a line that does not parse has neither flag
		}
		if r.hasMsg {
			if _, err := conn.ExecContext(ctx, `UPDATE messages SET is_compact_summary=?, is_meta=? WHERE record_id=?`,
				boolInt(rec.IsCompactSummary), boolInt(rec.IsMeta), r.id); err != nil {
				return 0, false, err
			}
			n++
			continue
		}
		if rec.Recap == "" {
			continue
		}
		if _, err := stm.recap(ctx, paths.Info{SessionID: r.sid, Kind: r.kind}, r.id, rec); err != nil {
			return 0, false, err
		}
		n++
	}
	// A full batch stops at its last record; a short one covered the whole
	// window, so the mark moves to the window's end.
	next := end
	if len(batch) == enrichBatch {
		next = batch[len(batch)-1].id
	}
	more = next < top
	if _, err := conn.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key,value) VALUES(?,?)`, enrichKey, strconv.FormatInt(next, 10)); err != nil {
		return 0, false, err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return 0, false, err
	}
	committed = true
	return n, more, nil
}
