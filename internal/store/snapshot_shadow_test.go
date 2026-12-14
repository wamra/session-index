package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The row-count check of a snapshot skips FTS5 shadow tables, whose counts can
// fall while a writer merges segments, and keeps every ordinary table.
func TestShadowTablesListsOnlyVirtualTableStorage(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.db")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := openRaw(p, "", false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`CREATE TABLE notes(id INTEGER PRIMARY KEY, body TEXT)`,
		`CREATE TABLE notes_extra(id INTEGER PRIMARY KEY)`,
		`CREATE VIRTUAL TABLE body_fts USING fts5(body)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	got, err := shadowTables(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"body_fts_data", "body_fts_idx", "body_fts_config"} {
		if !got[n] {
			t.Errorf("%s not listed: %v", n, got)
		}
	}
	for _, n := range []string{"notes", "notes_extra", "body_fts"} {
		if got[n] {
			t.Errorf("%s listed as a shadow table", n)
		}
	}
}
