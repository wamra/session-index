// Package store owns the SQLite archive: connection setup and schema.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
	"github.com/wamra/session-index/internal/provider"
)

// openDB opens a database/sql handle on the "file:" URI of path with the
// query q. FTS5 is not built into the driver's SQLite, so every connection
// registers it, and the vec0 stub of vec_legacy.go.
//
// Transactions of a writable handle begin IMMEDIATE: a transaction that reads
// and then writes (embed, usage, summarize) would otherwise fail with
// SQLITE_BUSY_SNAPSHOT, which busy_timeout does not retry, whenever another
// process commits between its read and its write. Read-only transactions
// (sql.TxOptions{ReadOnly: true}) stay DEFERRED in the driver, and handles
// opened with mode=ro use DEFERRED, so readers never take the write lock.
func openDB(path string, q url.Values) (*sql.DB, error) {
	if q.Get("mode") == "ro" {
		q.Set("_txlock", "deferred")
	} else {
		q.Set("_txlock", "immediate")
	}
	return driver.Open(dsn(path, q), initConn)
}

func initConn(c *sqlite3.Conn) error {
	if err := fts5.Register(c); err != nil {
		return err
	}
	return registerVec0Stub(c)
}

// VecDim is the default embedding dimensionality of chunk_vec, used when an
// archive is created without a configured size (see Opts.Dims).
const VecDim = provider.DefaultDims

//go:embed schema.sql
var schemaSQL string

// Store wraps the archive database handle.
type Store struct {
	db   *sql.DB
	path string
}

// JournalMode is the journal mode every writable connection asks for: WAL on
// every platform.
//
// Windows used a rollback journal while the pinned SQLite driver had three
// WAL defects there, then a fork with Windows patches (WAL-index regions
// mapped at aligned, per-region offsets; no timed file locks, which could be
// granted after timing out and never released). Driver v0.38.2 has upstream
// versions of those (aligned per-region mapping, a timed lock that is
// cancelled and then waited for) and maps the WAL index straight into the
// SQLite memory (#404); its Adiantum VFS locks blocks it rewrites partially
// (#446). So no fork is needed.
var JournalMode = journalMode(runtime.GOOS)

func journalMode(goos string) string {
	return "WAL"
}

// dsn builds the "file:" URI for path. The path is percent-encoded and
// written without a "//" authority, so a Windows path (C:\...) and a path
// containing '%', '#' or '?' reach SQLite unchanged.
func dsn(path string, q url.Values) string {
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode()
}

// Open opens (creating if needed) the archive at path and applies the schema.
// An encrypted archive is recognized and opened with its key (encryption.go).
// Rows that predate the profile columns are left with a NULL profile; use
// OpenProfile to backfill them.
func Open(path string) (*Store, error) { return OpenProfile(path, "") }

// OpenProfile is Open that also backfills files.profile and sessions.profile
// with profile (when non-empty) for rows where it is NULL.
func OpenProfile(path, profile string) (*Store, error) {
	return OpenWith(path, Opts{Profile: profile})
}

// OpenWith is OpenProfile with embedder settings (see Opts).
func OpenWith(path string, o Opts) (*Store, error) {
	if err := checkMarker(path); err != nil {
		return nil, err
	}
	key, err := keyFor(path)
	if err != nil {
		return nil, err
	}
	if err := probeKeyReadOnly(path, key); err != nil {
		return nil, err
	}
	if err := prepareFiles(path); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(30000)")
	q.Add("_pragma", "journal_mode("+JournalMode+")")
	q.Add("_pragma", "synchronous(FULL)")
	if key != "" {
		withKey(q, key)
	}
	db, err := openDB(path, q)
	if err != nil {
		return nil, redact(err, key)
	}
	if key != "" {
		if err := probe(db, path, key); err != nil {
			db.Close()
			return nil, err
		}
	}
	o.path = path
	if err := MigrateWith(db, o); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", redact(err, key))
	}
	tightenFiles(path)
	return &Store{db: db, path: path}, nil
}

// probeKeyReadOnly checks the key of an existing encrypted archive through a
// read-only connection before OpenWith opens it read-write. With the wrong key
// the -wal decrypts to garbage, so a read-write connection takes it for empty
// and deletes it when it closes, losing every batch not yet checkpointed. A
// read-only connection leaves the files alone. Only ErrWrongKey stops the
// open: any other failure here (a hot rollback journal a read-only connection
// cannot replay, say) is left to the read-write open to report or recover.
func probeKeyReadOnly(path, key string) error {
	if key == "" {
		return nil
	}
	if fi, err := os.Stat(path); err != nil || fi.Size() == 0 {
		return nil // new archive: nothing to lose
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(30000)")
	q.Add("_pragma", "query_only(1)")
	withKey(q, key)
	db, err := openDB(path, q)
	if err != nil {
		return nil
	}
	defer db.Close()
	if err := probe(db, path, key); errors.Is(err, ErrWrongKey) {
		return err
	}
	return nil
}

// OpenReadOnly opens an existing archive read-only (no migration, no writes,
// query_only). It is used for peer archives synced from other machines.
func OpenReadOnly(path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	if err := checkMarker(path); err != nil {
		return nil, err
	}
	key, err := keyFor(path)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "query_only(1)")
	if key != "" {
		withKey(q, key)
	}
	db, err := openDB(path, q)
	if err != nil {
		return nil, redact(err, key)
	}
	// Force a real open and schema read so a broken file fails here.
	if err := probe(db, path, key); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, path: path}, nil
}

// ErrCheckpointBusy is returned by Checkpoint when another connection (for
// example a running embed) prevented the WAL from being truncated.
var ErrCheckpointBusy = errors.New("wal checkpoint busy")

// Checkpoint runs PRAGMA wal_checkpoint(TRUNCATE) so the main database file is
// complete on its own (-wal empty). It waits at most ~2 s for other
// connections; a busy result is reported as an error. Without a WAL (see
// JournalMode) there is nothing to fold in and it returns nil.
func (s *Store) Checkpoint() error {
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA busy_timeout=2000`); err != nil {
		return err
	}
	var busy, logFrames, ckpt int
	if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &ckpt); err != nil {
		return err
	}
	if busy != 0 {
		return fmt.Errorf("%w (log=%d checkpointed=%d)", ErrCheckpointBusy, logFrames, ckpt)
	}
	return nil
}

// HasColumn reports whether table has a column named col.
func HasColumn(db *sql.DB, table, col string) (bool, error) {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return false, err
		}
		if n == col {
			return true, nil
		}
	}
	return false, rows.Err()
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Path returns the database file path given to Open.
func (s *Store) Path() string { return s.path }

// DB returns the underlying handle.
func (s *Store) DB() *sql.DB { return s.db }

// UsageBackfillKey is the meta key holding the highest records.id whose usage
// "usage backfill" has derived. It is absent while an archive has history
// from before the usage table that has not been read yet.
const UsageBackfillKey = "usage_backfill_upto"

// Migrate applies schema.sql idempotently and adds the profile and mode columns.
func Migrate(db *sql.DB) error { return MigrateWith(db, Opts{}) }

// MigrateProfile is Migrate that also backfills NULL profile values with
// profile when it is non-empty.
func MigrateProfile(db *sql.DB, profile string) error { return MigrateWith(db, Opts{Profile: profile}) }

// MigrateWith applies the schema and column migrations, creates chunk_vec
// (new archives), validates the vector size, normalizes the legacy
// embedder fingerprint and rebuilds the FTS5 tables of an archive written by
// an earlier version (fts_nul.go), as described by o.
func MigrateWith(db *sql.DB, o Opts) error {
	profile := o.Profile
	var hadUsage, hadTables int
	// A database without sqlite_master rows yet (brand new) scans 0 here.
	_ = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='usage'`).Scan(&hadUsage)
	_ = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table'`).Scan(&hadTables)
	if _, err := db.Exec(schemaSQL); err != nil {
		return err
	}
	if hadUsage == 0 {
		// The usage table is new here. An archive with no assistant lines yet
		// gets every usage row from ingest, so it is marked complete; one with
		// history stays unmarked until "usage backfill" reads that history.
		if _, err := db.Exec(`INSERT INTO meta(key,value) SELECT ?, '0' WHERE NOT EXISTS (SELECT 1 FROM records WHERE type='assistant')
			ON CONFLICT(key) DO NOTHING`, UsageBackfillKey); err != nil {
			return err
		}
	}
	if err := ensureVec(db, o); err != nil {
		return err
	}
	if err := ensureFTSRebuilt(db, o, hadTables == 0); err != nil {
		return err
	}
	if err := addColumn(db, "files", "mode", "INTEGER"); err != nil {
		return err
	}
	for _, col := range []string{"failed_at", "fail_reason", "next_retry_at"} {
		if err := addColumn(db, "assets", col, "TEXT"); err != nil {
			return err
		}
	}
	if err := addColumn(db, "summaries", "change_id", "INTEGER NULL REFERENCES file_changes(id)"); err != nil {
		return err
	}
	if _, err := db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS summaries_change ON summaries(change_id)`); err != nil {
		return err
	}
	for _, t := range []string{"files", "sessions"} {
		if err := addColumn(db, t, "profile", "TEXT"); err != nil {
			return err
		}
		if profile != "" {
			if _, err := db.Exec(`UPDATE `+t+` SET profile=? WHERE profile IS NULL`, profile); err != nil {
				return err
			}
		}
	}
	return applyMigrations(db, migrations)
}

// addColumn adds col to table unless it is there. Another process opening
// the archive at the same time may add it between the check and the ALTER
// (parallel hooks on a new archive); that is not an error.
func addColumn(db *sql.DB, table, col, decl string) error {
	ok, err := HasColumn(db, table, col)
	if err != nil || ok {
		return err
	}
	if _, err := db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + col + ` ` + decl); err != nil {
		if ok, herr := HasColumn(db, table, col); herr == nil && ok {
			return nil
		}
		return err
	}
	return nil
}
