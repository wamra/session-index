package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// A read-then-write transaction on a writable handle (embed's commitBatch,
// usage, summarize) must not fail with SQLITE_BUSY_SNAPSHOT when another
// process commits between its read and its write: writable handles begin
// IMMEDIATE, so the other writer waits instead.
func TestWritableTransactionsBeginImmediate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.sqlite")
	a, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx := context.Background()
	tx, err := a.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM meta`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := b.DB().Exec(`INSERT INTO meta(key, value) VALUES ('other', '1')`)
		done <- err
	}()
	time.Sleep(200 * time.Millisecond) // the other writer commits now under a deferred begin
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES ('mine', '1')`); err != nil {
		tx.Rollback()
		t.Fatalf("write after read: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the other writer: %v", err)
	}
}

// A read-only transaction on a writable handle stays DEFERRED, so it does not
// hold the write lock against other writers.
func TestReadOnlyTransactionDoesNotBlockWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.sqlite")
	a, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx := context.Background()
	tx, err := a.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var n int
	tx.QueryRowContext(ctx, `SELECT count(*) FROM meta`).Scan(&n)
	start := time.Now()
	if _, err := b.DB().Exec(`INSERT INTO meta(key, value) VALUES ('other', '1')`); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("writer waited %s behind a read-only transaction", d)
	}
}
