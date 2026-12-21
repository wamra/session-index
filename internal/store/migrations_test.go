package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

func migrationIDs(t *testing.T, db *sql.DB) []int {
	t.Helper()
	var ids []int
	rows, err := db.Query(`SELECT id FROM migrations ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		rows.Scan(&id)
		ids = append(ids, id)
	}
	return ids
}

// earlier turns a current archive into one written before the migrations
// table and the message flags existed.
func earlier(t *testing.T, path string) {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE migrations`, `ALTER TABLE messages DROP COLUMN is_compact_summary`, `ALTER TABLE messages DROP COLUMN is_meta`} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	s.Checkpoint()
	s.Close()
}

func TestNewArchiveRecordsEveryMigration(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if got := migrationIDs(t, s.DB()); len(got) != len(migrations) {
		t.Fatalf("recorded %v, want %d migrations", got, len(migrations))
	}
	if !HasMessageFlags(s.DB()) {
		t.Fatal("a new archive lacks the message flags")
	}
}

func TestEarlierArchiveIsUpgradedOnceAndKeepsItsRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	earlier(t, path)
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	if HasMessageFlags(ro.DB()) {
		t.Fatal("fixture still has the flags")
	}
	u, err := PendingUpgrade(context.Background(), ro.DB())
	if err != nil || len(u.Missing) != 0 || len(u.Notes) == 0 {
		t.Fatalf("a reader must work on an earlier archive and note the upgrade: %+v %v", u, err)
	}
	ro.Close()

	AppVersion = "9.9.9"
	defer func() { AppVersion = "" }()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if !HasMessageFlags(s.DB()) {
		t.Fatal("flags not added")
	}
	var app, at string
	if err := s.DB().QueryRow(`SELECT app, applied_at FROM migrations WHERE id=2`).Scan(&app, &at); err != nil || app != "9.9.9" || at == "" {
		t.Fatalf("app=%q at=%q err=%v", app, at, err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var at2 string
	s.DB().QueryRow(`SELECT applied_at FROM migrations WHERE id=2`).Scan(&at2)
	if at2 != at || len(migrationIDs(t, s.DB())) != len(migrations) {
		t.Fatalf("second open changed the record: %q vs %q", at2, at)
	}
	if u, _ := PendingUpgrade(context.Background(), s.DB()); len(u.Notes) != 0 || len(u.Missing) != 0 {
		t.Fatalf("nothing should be pending: %+v", u)
	}
}

// counting returns a migration that adds one row to table t each time it runs.
func counting(id int) migration {
	return migration{id: id, name: fmt.Sprintf("m%d", id), run: func(ctx context.Context, c *sql.Conn) error {
		_, err := c.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES(?, '1')`, fmt.Sprintf("ran:%d:%p", id, new(int)))
		return err
	}}
}

func ran(t *testing.T, db *sql.DB, id int) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM meta WHERE key LIKE ?`, fmt.Sprintf("ran:%d:%%", id)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestEachMigrationRunsOnceAndOnlyMissingOnesRun(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db := s.DB()
	list := append(append([]migration{}, migrations...), counting(101))
	for i := 0; i < 3; i++ { // three "releases" with no new migration
		if err := applyMigrations(db, list); err != nil {
			t.Fatal(err)
		}
	}
	if n := ran(t, db, 101); n != 1 {
		t.Fatalf("migration 101 ran %d times", n)
	}
	// A user several releases behind gets every missing one, in order.
	list = append(list, counting(102), counting(103))
	if err := applyMigrations(db, list); err != nil {
		t.Fatal(err)
	}
	if ran(t, db, 101) != 1 || ran(t, db, 102) != 1 || ran(t, db, 103) != 1 {
		t.Fatalf("ran: %d %d %d", ran(t, db, 101), ran(t, db, 102), ran(t, db, 103))
	}
	ids := migrationIDs(t, db)
	if ids[len(ids)-1] != 103 || len(ids) != len(migrations)+3 {
		t.Fatalf("ids %v", ids)
	}
}

func TestParallelOpensRunAMigrationOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	list := append(append([]migration{}, migrations...), counting(201))
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := Open(path)
			if err != nil {
				errs <- err
				return
			}
			defer st.Close()
			errs <- applyMigrations(st.DB(), list)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	s, _ = Open(path)
	defer s.Close()
	if n := ran(t, s.DB(), 201); n != 1 {
		t.Fatalf("ran %d times", n)
	}
}

func TestFailedMigrationLeavesNoTraceAndIsTriedAgain(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db := s.DB()
	fail := true
	list := append(append([]migration{}, migrations...), counting(301), migration{id: 302, name: "breaks", run: func(ctx context.Context, c *sql.Conn) error {
		if fail {
			return errors.New("boom")
		}
		return nil
	}})
	if err := applyMigrations(db, list); err == nil {
		t.Fatal("no error")
	}
	// One transaction: the migration before the failing one is rolled back too.
	if ran(t, db, 301) != 0 || len(migrationIDs(t, db)) != len(migrations) {
		t.Fatalf("a failed run left rows: %v", migrationIDs(t, db))
	}
	fail = false
	if err := applyMigrations(db, list); err != nil {
		t.Fatal(err)
	}
	if ran(t, db, 301) != 1 || len(migrationIDs(t, db)) != len(migrations)+2 {
		t.Fatalf("retry: %v", migrationIDs(t, db))
	}
}

func TestArchiveFromANewerVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	// A later version's additive migration: this binary keeps working.
	s.DB().Exec(`INSERT INTO migrations(id,name,breaking,applied_at) VALUES(9001,'later','0','x')`)
	s.Close()
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	// One it cannot write around: refuse, and say why.
	s.DB().Exec(`INSERT INTO migrations(id,name,breaking,applied_at) VALUES(9002,'later, breaking',1,'x')`)
	s.Close()
	if _, err = Open(path); !errors.Is(err, ErrNewerArchive) {
		t.Fatalf("err=%v", err)
	}
	ro, err := OpenReadOnly(path) // reading is still allowed
	if err != nil {
		t.Fatal(err)
	}
	ro.Close()
}

func TestToolCallsMigrationCreatesTheTableOnAnEarlierArchive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE tool_calls`, `DROP INDEX tool_outputs_tool_use`, `DELETE FROM migrations WHERE id=3`} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	s.Checkpoint()
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('tool_calls','tool_calls_session','tool_calls_unanswered','tool_outputs_tool_use')`).Scan(&n); err != nil || n != 4 {
		t.Fatalf("tool_calls and its indexes: %d (%v)", n, err)
	}
	if got := migrationIDs(t, s.DB()); len(got) != len(migrations) {
		t.Fatalf("recorded %v", got)
	}
}
