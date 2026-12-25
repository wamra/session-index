package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// AppVersion is the version of the running binary, recorded with each
// migration it applies. The command sets it at start.
var AppVersion string

// ErrNewerArchive is returned when a newer session-index applied a change to
// the archive that this binary cannot write around.
var ErrNewerArchive = errors.New("the archive was upgraded by a newer session-index; update this one")

// A migration is one change to an existing archive that must happen once. The
// archive records the ids it has had in its migrations table, so a release
// that adds no migration runs nothing, an archive that is several releases
// behind gets every missing one in order, and a new archive (already created
// at the current schema) records them all on its first open.
//
// Rules for adding one: append it with the next id and never change or reuse
// an id that was released; run must be safe on an archive that already has the
// change (a new archive has); keep it fast, since it runs while the archive is
// opened and holds the write lock. Work that reads the archived lines belongs
// in an enrichment pass that keeps its own watermark (see internal/ingest),
// not here. Set breaking when a binary without this migration must not write
// to the archive afterwards.
type migration struct {
	id       int
	name     string
	breaking bool
	run      func(ctx context.Context, c *sql.Conn) error
}

var migrations = []migration{
	// Everything MigrateWith did before the migrations table existed.
	{id: 1, name: "baseline"},
	{id: 2, name: "message flags", run: func(ctx context.Context, c *sql.Conn) error {
		for _, col := range []string{"is_compact_summary", "is_meta"} {
			if err := addColumnConn(ctx, c, "messages", col, "INTEGER"); err != nil {
				return err
			}
		}
		return nil
	}},
	// One row per tool call, derived from the archived lines by the
	// enrichment pass (internal/ingest/toolcalls.go), which fills it and keeps
	// its own watermark. Nothing is filled here.
	{id: 3, name: "tool calls", run: func(ctx context.Context, c *sql.Conn) error {
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS tool_calls (
				record_id INTEGER NOT NULL REFERENCES records(id),
				idx INTEGER NOT NULL,
				tool_use_id TEXT NOT NULL,
				session_id TEXT NOT NULL,
				ts TEXT,
				name TEXT NOT NULL,
				class TEXT NOT NULL,
				input_bytes INTEGER NOT NULL,
				result_bytes INTEGER,
				PRIMARY KEY (record_id, idx),
				UNIQUE (tool_use_id)
			) WITHOUT ROWID`,
			// The calls of a session in order, for the calls that follow one.
			`CREATE INDEX IF NOT EXISTS tool_calls_session ON tool_calls(session_id, ts, record_id, idx)`,
			// The calls still waiting for their result.
			`CREATE INDEX IF NOT EXISTS tool_calls_unanswered ON tool_calls(record_id, idx) WHERE result_bytes IS NULL`,
			// A result is found by the call it answers.
			`CREATE INDEX IF NOT EXISTS tool_outputs_tool_use ON tool_outputs(tool_use_id) WHERE tool_use_id IS NOT NULL`,
		} {
			if _, err := c.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	}},
	// The outcome of a summary gets its own columns. Before this a skipped or
	// failed item was a row whose model was "failed:<reason>". Breaking: a
	// binary without this migration would write that marker into model, where
	// it now reads as a finished summary.
	{id: 4, name: "summary state", breaking: true, run: func(ctx context.Context, c *sql.Conn) error {
		if err := addColumnConn(ctx, c, "summaries", "status", "TEXT NOT NULL DEFAULT 'ok'"); err != nil {
			return err
		}
		if err := addColumnConn(ctx, c, "summaries", "fail_reason", "TEXT"); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx, `UPDATE summaries SET
			status = CASE WHEN model = 'failed:binary' THEN 'skipped' ELSE 'failed' END,
			fail_reason = substr(model, 8), model = NULL
			WHERE model LIKE 'failed:%'`)
		return err
	}},
}

// SummaryStateCols are the columns of the "summary state" migration. A reader
// of an archive nobody has opened for writing since must not assume them.
var SummaryStateCols = []string{"status", "fail_reason"}

// HasSummaryState reports whether the archive has the summary state columns.
func HasSummaryState(db *sql.DB) bool {
	for _, col := range SummaryStateCols {
		if ok, err := HasColumn(db, "summaries", col); err != nil || !ok {
			return false
		}
	}
	return true
}

// MessageFlagCols are the columns of the "message flags" migration. A reader
// of an archive nobody has opened for writing since (a published copy, or the
// user's own archive before the first write) must not assume them.
var MessageFlagCols = []string{"is_compact_summary", "is_meta"}

// HasMessageFlags reports whether the archive has the message flag columns.
func HasMessageFlags(db *sql.DB) bool {
	for _, col := range MessageFlagCols {
		if ok, err := HasColumn(db, "messages", col); err != nil || !ok {
			return false
		}
	}
	return true
}

// applyMigrations runs the migrations the archive has not had. The usual open
// costs one read.
func applyMigrations(db *sql.DB, list []migration) error {
	ctx := context.Background()
	latest := list[len(list)-1].id
	var have, newer int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM migrations WHERE id <= ?),
		(SELECT count(*) FROM migrations WHERE id > ? AND breaking <> 0)`, latest, latest).Scan(&have, &newer); err != nil {
		return err
	}
	if newer > 0 {
		return ErrNewerArchive
	}
	if have == len(list) {
		return nil
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// The write lock makes parallel opens take turns; the second one finds
	// the rows of the first and runs nothing.
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			conn.ExecContext(context.Background(), `ROLLBACK`)
		}
	}()
	done := map[int]bool{}
	rows, err := conn.QueryContext(ctx, `SELECT id FROM migrations`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		done[id] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, m := range list {
		if done[m.id] {
			continue
		}
		if m.run != nil {
			if err := m.run(ctx, conn); err != nil {
				return fmt.Errorf("migration %d (%s): %w", m.id, m.name, err)
			}
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO migrations(id, name, breaking, applied_at, app) VALUES(?,?,?,?,?)`,
			m.id, m.name, boolInt(m.breaking), time.Now().UTC().Format(time.RFC3339), AppVersion); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// addColumnConn adds col to table on c unless it is there.
func addColumnConn(ctx context.Context, c *sql.Conn, table, col, decl string) error {
	var n int
	if err := c.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, col).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err := c.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+col+` `+decl)
	return err
}
