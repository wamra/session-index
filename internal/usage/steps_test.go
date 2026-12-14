package usage

import (
	"context"
	"database/sql"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/zst"
)

// Reusable steps for the tests of this package: given an archive with
// sessions, files, usage rows or raw records, and given a pricing section.

// givenArchive opens a new archive in a temp folder; it is closed when the
// test ends.
func givenArchive(t *testing.T) *sql.DB {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "archive.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s.DB()
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// givenSession stores a session row.
func givenSession(t *testing.T, db *sql.DB, sid, project, title, customTitle string) {
	t.Helper()
	mustExec(t, db, `INSERT INTO sessions(session_id, project, title, custom_title) VALUES(?,?,?,?)`, sid, project, title, customTitle)
}

// givenFile stores a transcript file row.
func givenFile(t *testing.T, db *sql.DB, id int64, sid, kind, agentID, profile string) {
	t.Helper()
	mustExec(t, db, `INSERT INTO files(id, path, session_id, kind, agent_id, profile) VALUES(?,?,?,?,?,?)`,
		id, filepath.Join("root", sid, kind+agentID+".jsonl"), sid, kind, agentID, profile)
}

// givenUsage stores r the way ingest does, as read from record recordID of
// file fileID in session sid.
func givenUsage(t *testing.T, db *sql.DB, r Row, recordID, fileID int64, sid string) {
	t.Helper()
	mustExec(t, db, UpsertSQL, Args(r, recordID, fileID, sid)...)
}

// givenRecord stores one archived transcript line of the given type.
func givenRecord(t *testing.T, db *sql.DB, id, fileID int64, sid, typ, line string) {
	t.Helper()
	mustExec(t, db, `INSERT INTO records(id, file_id, line_no, byte_off, byte_len, type, session_id, raw) VALUES(?,?,?,?,?,?,?,?)`,
		id, fileID, id, 0, len(line), typ, sid, zst.Compress([]byte(line)))
}

// givenPricing makes the JSON pricing section effective for the test and
// restores the built-in prices afterwards. It returns SetPricing's error.
// The price table is a package global: tests that use this step must not
// run in parallel.
func givenPricing(t *testing.T, js string) error {
	t.Helper()
	t.Cleanup(func() { SetPricing(PricingConfig{}) })
	return SetPricing(pricingFrom(t, js))
}

// whenLoaded returns the usage rows matching f.
func whenLoaded(t *testing.T, db *sql.DB, f Filter) []Rec {
	t.Helper()
	recs, err := Load(context.Background(), db, f)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// thenUSD fails unless got is want to within a millionth of a cent.
func thenUSD(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("%s: $%.9f, want $%.9f", what, got, want)
	}
}

// localTime is a wall-clock time in the zone the reports use.
func localTime(y int, m time.Month, d, h int) time.Time {
	return time.Date(y, m, d, h, 0, 0, 0, time.Local)
}
