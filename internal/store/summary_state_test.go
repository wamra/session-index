package store

import (
	"path/filepath"
	"testing"
)

// beforeSummaryState turns a current archive into one written before the
// "summary state" migration, holding one finished summary, one parked failure
// and one binary marker in the old form.
func beforeSummaryState(t *testing.T, path string) {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DELETE FROM migrations WHERE id=4`,
		`ALTER TABLE summaries DROP COLUMN status`,
		`ALTER TABLE summaries DROP COLUMN fail_reason`,
		`INSERT INTO summaries(text, model, created_at) VALUES('a summary', 'ollama:m', '2026-01-01T00:00:00Z')`,
		`INSERT INTO summaries(text, model, created_at) VALUES('', 'failed:http 400', '2026-01-01T00:00:00Z')`,
		`INSERT INTO summaries(text, model, created_at) VALUES('', 'failed:binary', '2026-01-01T00:00:00Z')`,
	} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if HasSummaryState(s.DB()) {
		t.Fatal("the columns are still there")
	}
	s.Checkpoint()
	s.Close()
}

func summaryStates(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.DB().Query(`SELECT status || '|' || COALESCE(fail_reason,'') || '|' || COALESCE(model,'') || '|' || text FROM summaries ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func TestNewArchiveHasSummaryState(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !HasSummaryState(s.DB()) {
		t.Fatal("a new archive lacks the summary state columns")
	}
}

func TestSummaryStateMigrationConvertsTheOldMarkersOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	beforeSummaryState(t, path)
	want := []string{"ok||ollama:m|a summary", "failed|http 400||", "skipped|binary||"}
	for pass := 1; pass <= 2; pass++ {
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		got := summaryStates(t, s)
		var breaking int
		s.DB().QueryRow(`SELECT breaking FROM migrations WHERE id=4`).Scan(&breaking)
		s.Close()
		if len(got) != len(want) {
			t.Fatalf("pass %d: rows %v, want %v", pass, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("pass %d: row %d is %q, want %q", pass, i, got[i], want[i])
			}
		}
		if breaking != 1 {
			t.Fatalf("pass %d: the migration is recorded as breaking=%d, want 1", pass, breaking)
		}
	}
}
