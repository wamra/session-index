package store

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
)

// Upgrade says what a writing open would change in an archive that a
// read-only open cannot.
type Upgrade struct {
	// Empty: the file holds no table at all (an archive being created by its
	// first writer, or an empty file): there is no archive to read yet.
	Empty bool
	// Missing lists schema objects (tables, columns) that the current version
	// needs and the archive lacks. Queries over them fail or return nothing,
	// so a reader refuses the archive.
	Missing []string
	// Notes lists upgrades a reader can work without (a vec0 chunk_vec is read
	// through its shadow tables; full-text indexes not yet rebuilt), each a
	// warning for the user.
	Notes []string
}

var createTableRe = regexp.MustCompile(`(?im)^\s*CREATE\s+(?:VIRTUAL\s+)?TABLE\s+IF\s+NOT\s+EXISTS\s+(\w+)`)

// migratedColumns are the columns MigrateWith adds to tables that exist.
var migratedColumns = [][2]string{
	{"files", "mode"}, {"files", "profile"}, {"sessions", "profile"},
	{"assets", "failed_at"}, {"assets", "fail_reason"}, {"assets", "next_retry_at"},
	{"summaries", "change_id"},
}

// PendingUpgrade reads db (without writing) and reports what MigrateWith,
// ensureVec and ensureFTSRebuilt would still do. It is the check a read-only
// command makes instead of migrating.
func PendingUpgrade(ctx context.Context, db *sql.DB) (Upgrade, error) {
	var u Upgrade
	have := map[string]bool{}
	err := eachRow(ctx, db, `SELECT name FROM sqlite_master WHERE type='table'`, nil, func(r *sql.Rows) error {
		var n string
		if err := r.Scan(&n); err != nil {
			return err
		}
		have[n] = true
		return nil
	})
	if err != nil {
		return u, err
	}
	if len(have) == 0 {
		u.Empty = true
		return u, nil
	}
	for _, m := range createTableRe.FindAllStringSubmatch(schemaSQL, -1) {
		if m[1] == "fts_pending" {
			continue // only writers use it; the rebuild note below covers its absence
		}
		if m[1] == "migrations" {
			continue // readers work without what the migrations add; noted below
		}
		if !have[m[1]] {
			u.Missing = append(u.Missing, "table "+m[1])
		}
	}
	for _, tc := range migratedColumns {
		if !have[tc[0]] {
			continue // already reported as a missing table
		}
		ok, err := HasColumn(db, tc[0], tc[1])
		if err != nil {
			return u, err
		}
		if !ok {
			u.Missing = append(u.Missing, fmt.Sprintf("column %s.%s", tc[0], tc[1]))
		}
	}
	if n := pendingMigrations(ctx, db, have["migrations"]); n > 0 && len(u.Missing) == 0 {
		u.Notes = append(u.Notes, fmt.Sprintf("%d archive upgrade(s) of this version are not applied yet (a writing command applies them); results lack what they add until then", n))
	}
	if l, err := ChunkVecLayout(ctx, db); err == nil && l == VecLegacy {
		u.Notes = append(u.Notes, "chunk_vec is still the earlier vec0 table (read through its shadow tables; a writing command converts it)")
	}
	if have["meta"] && len(u.Missing) == 0 {
		if need, err := ftsRebuildNeeded(ctx, db); (err == nil && need) || !have["fts_pending"] {
			u.Notes = append(u.Notes, "the full-text indexes have not been rebuilt since the upgrade (a writing command does it); a search over text with NUL bytes can fail until then")
		}
	}
	return u, nil
}

// pendingMigrations counts the migrations of this binary the archive has not had.
func pendingMigrations(ctx context.Context, db *sql.DB, hasTable bool) int {
	if !hasTable {
		return len(migrations) - 1 // the baseline is not a change
	}
	var have int
	if db.QueryRowContext(ctx, `SELECT count(*) FROM migrations WHERE id <= ?`, migrations[len(migrations)-1].id).Scan(&have) != nil {
		return 0
	}
	return len(migrations) - have
}
