package usage

import (
	"context"
	"database/sql"
	"strconv"

	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/zst"
)

// UpsertSQL stores one Row. Lines of one response arrive more than once (one
// per content block, and again in resumed or forked sessions), so the row is
// keyed by (message_id, part) and merged:
//   - the counts come from the line with the most output tokens, because the
//     first streamed line of a response carries a placeholder count;
//   - the owner (record, file, session) is the earliest line that is not a
//     copy made by a fork, so a response is charged to the session that made it.
//
// Both rules are independent of arrival order.
const UpsertSQL = `INSERT INTO usage(message_id,part,record_id,file_id,session_id,forked,ts,model,agent_type,skill,effort,speed,geo,
	input_tokens,output_tokens,cache_read_tokens,cache_write_5m_tokens,cache_write_1h_tokens,thinking_tokens,web_search,web_fetch)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(message_id,part) DO UPDATE SET
	record_id  = CASE WHEN ` + owns + ` THEN excluded.record_id  ELSE record_id  END,
	file_id    = CASE WHEN ` + owns + ` THEN excluded.file_id    ELSE file_id    END,
	session_id = CASE WHEN ` + owns + ` THEN excluded.session_id ELSE session_id END,
	ts         = CASE WHEN ` + owns + ` THEN excluded.ts         ELSE ts         END,
	agent_type = CASE WHEN ` + owns + ` THEN excluded.agent_type ELSE agent_type END,
	skill      = CASE WHEN ` + owns + ` THEN excluded.skill      ELSE skill      END,
	forked     = CASE WHEN ` + owns + ` THEN excluded.forked     ELSE forked     END,
	model      = CASE WHEN ` + more + ` THEN excluded.model      ELSE model      END,
	effort     = CASE WHEN ` + more + ` THEN excluded.effort     ELSE effort     END,
	speed      = CASE WHEN ` + more + ` THEN excluded.speed      ELSE speed      END,
	geo        = CASE WHEN ` + more + ` THEN excluded.geo        ELSE geo        END,
	input_tokens          = CASE WHEN ` + more + ` THEN excluded.input_tokens          ELSE input_tokens          END,
	cache_read_tokens     = CASE WHEN ` + more + ` THEN excluded.cache_read_tokens     ELSE cache_read_tokens     END,
	cache_write_5m_tokens = CASE WHEN ` + more + ` THEN excluded.cache_write_5m_tokens ELSE cache_write_5m_tokens END,
	cache_write_1h_tokens = CASE WHEN ` + more + ` THEN excluded.cache_write_1h_tokens ELSE cache_write_1h_tokens END,
	thinking_tokens       = CASE WHEN ` + more + ` THEN excluded.thinking_tokens       ELSE thinking_tokens       END,
	web_search            = CASE WHEN ` + more + ` THEN excluded.web_search            ELSE web_search            END,
	web_fetch             = CASE WHEN ` + more + ` THEN excluded.web_fetch             ELSE web_fetch             END,
	output_tokens         = CASE WHEN ` + more + ` THEN excluded.output_tokens         ELSE output_tokens         END`

const (
	owns = `(excluded.forked < usage.forked OR (excluded.forked = usage.forked AND excluded.record_id < usage.record_id))`
	more = `(excluded.output_tokens > usage.output_tokens OR (excluded.output_tokens = usage.output_tokens AND excluded.record_id > usage.record_id))`
)

// Args are the UpsertSQL parameters for r, read from record recordID of file
// fileID in session sessionID.
func Args(r Row, recordID, fileID int64, sessionID string) []any {
	forked := 0
	if r.Forked {
		forked = 1
	}
	return []any{r.MessageID, r.Part, recordID, fileID, sessionID, forked, r.TS, r.Model, r.AgentType, r.Skill, r.Effort, r.Speed, r.Geo,
		r.Input, r.Output, r.CacheRead, r.CacheWrite5m, r.CacheWrite1h, r.Thinking, r.WebSearch, r.WebFetch}
}

// BackfillKey is the meta key holding the highest records.id Backfill has
// read (store.UsageBackfillKey; the store sets it on a new archive).
const BackfillKey = store.UsageBackfillKey

// BackfillResult reports one Backfill run.
type BackfillResult struct {
	Lines, Rows int64 // assistant lines read; usage rows after the run
	From, Upto  int64 // records.id range read: (From, Upto]
}

// Backfill derives usage rows from archived assistant lines whose records.id
// is above the stored watermark (all of them when full). It only reads
// records.raw and writes the usage table and its watermark; it is idempotent.
func Backfill(ctx context.Context, db *sql.DB, full bool, progress func(lines int64)) (BackfillResult, error) {
	var res BackfillResult
	if !full {
		var v string
		err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, BackfillKey).Scan(&v)
		if err != nil && err != sql.ErrNoRows {
			return res, err
		}
		res.From, _ = strconv.ParseInt(v, 10, 64)
	}
	res.Upto = res.From
	type rec struct {
		id, fileID int64
		session    string
		raw        []byte
	}
	const batch = 2000
	for {
		rows, err := db.QueryContext(ctx, `SELECT id, file_id, COALESCE(session_id,''), raw FROM records
			WHERE type='assistant' AND id>? ORDER BY id LIMIT ?`, res.Upto, batch)
		if err != nil {
			return res, err
		}
		var recs []rec
		for rows.Next() {
			var r rec
			if err := rows.Scan(&r.id, &r.fileID, &r.session, &r.raw); err != nil {
				rows.Close()
				return res, err
			}
			recs = append(recs, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return res, err
		}
		if err := rows.Close(); err != nil {
			return res, err
		}
		if len(recs) == 0 {
			break
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return res, err
		}
		st, err := tx.PrepareContext(ctx, UpsertSQL)
		if err != nil {
			tx.Rollback()
			return res, err
		}
		for _, r := range recs {
			line, err := zst.Decompress(r.raw)
			if err != nil {
				continue // an unreadable line has no usage to report
			}
			for _, u := range Extract(line) {
				if _, err := st.ExecContext(ctx, Args(u, r.id, r.fileID, r.session)...); err != nil {
					st.Close()
					tx.Rollback()
					return res, err
				}
			}
		}
		st.Close()
		res.Upto = recs[len(recs)-1].id
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
			BackfillKey, strconv.FormatInt(res.Upto, 10)); err != nil {
			tx.Rollback()
			return res, err
		}
		if err := tx.Commit(); err != nil {
			return res, err
		}
		res.Lines += int64(len(recs))
		if progress != nil {
			progress(res.Lines)
		}
	}
	// Mark the archive read even when it had nothing to read.
	if _, err := db.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES(?,?) ON CONFLICT(key) DO NOTHING`,
		BackfillKey, strconv.FormatInt(res.Upto, 10)); err != nil {
		return res, err
	}
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM usage`).Scan(&res.Rows)
	return res, err
}

// NeedsBackfill reports whether the archive holds history from before the
// usage table that Backfill has not read yet, so reports would miss it.
func NeedsBackfill(ctx context.Context, db *sql.DB) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM meta WHERE key=?`, BackfillKey).Scan(&n)
	return n == 0, err
}
