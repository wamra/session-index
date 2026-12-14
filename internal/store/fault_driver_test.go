package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"

	sqlitedriver "github.com/ncruces/go-sqlite3/driver"
)

// A database handle whose n-th operation fails. It wraps the SQLite driver
// below database/sql, so the code under test runs unchanged: it sees a
// statement, a row fetch, a BEGIN or a COMMIT fail at a chosen point, as it
// would on a full disk or a database that another process holds. The sweeps
// in fault_sweep_test.go move that point over a whole operation and require
// that the failure is reported and that the archive is still sound.

var errSQLFault = errors.New("injected statement failure")

// sqlFaults counts the operations of one handle and fails the failAt-th
// (0: none). A ROLLBACK is never failed: it is what the code under test does
// about a failure.
type sqlFaults struct {
	mu     sync.Mutex
	ops    int
	failAt int
	fired  string // the operation that was failed, "" while none was
}

func (f *sqlFaults) step(what string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(strings.TrimSpace(what), "ROLLBACK") {
		return nil
	}
	f.ops++
	if f.ops == f.failAt {
		f.fired = what
		return errSQLFault
	}
	return nil
}

type faultConnector struct {
	inner driver.Connector
	f     *sqlFaults
}

func (c *faultConnector) Driver() driver.Driver { return c.inner.Driver() }

func (c *faultConnector) Connect(ctx context.Context) (driver.Conn, error) {
	dc, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	sc := dc.(sqlitedriver.Conn)
	if err := initConn(sc.Raw()); err != nil {
		dc.Close()
		return nil, err
	}
	return &faultConn{Conn: sc, f: c.f}, nil
}

type faultConn struct {
	sqlitedriver.Conn
	f *sqlFaults
}

func (c *faultConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if err := c.f.step(query); err != nil {
		return nil, err
	}
	s, err := c.Conn.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return &faultStmt{Stmt: s, f: c.f, query: query}, nil
}

func (c *faultConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if len(args) == 0 {
		if err := c.f.step(query); err != nil {
			return nil, err
		}
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *faultConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if err := c.f.step("BEGIN"); err != nil {
		return nil, err
	}
	tx, err := c.Conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &faultTx{Tx: tx, f: c.f}, nil
}

func (c *faultConn) CheckNamedValue(v *driver.NamedValue) error {
	return c.Conn.(driver.NamedValueChecker).CheckNamedValue(v)
}

func (c *faultConn) IsValid() bool { return c.Conn.(driver.Validator).IsValid() }

func (c *faultConn) ResetSession(ctx context.Context) error {
	return c.Conn.(driver.SessionResetter).ResetSession(ctx)
}

type faultTx struct {
	driver.Tx
	f *sqlFaults
}

func (t *faultTx) Commit() error {
	if err := t.f.step("COMMIT"); err != nil {
		t.Tx.Rollback()
		return err
	}
	return t.Tx.Commit()
}

type faultStmt struct {
	driver.Stmt
	f     *sqlFaults
	query string
}

func (s *faultStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	if err := s.f.step("run " + s.query); err != nil {
		return nil, err
	}
	return s.Stmt.(driver.StmtExecContext).ExecContext(ctx, args)
}

func (s *faultStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	if err := s.f.step("run " + s.query); err != nil {
		return nil, err
	}
	r, err := s.Stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
	if err != nil {
		return nil, err
	}
	return &faultRows{Rows: r, f: s.f, query: s.query}, nil
}

func (s *faultStmt) CheckNamedValue(v *driver.NamedValue) error {
	return s.Stmt.(driver.NamedValueChecker).CheckNamedValue(v)
}

type faultRows struct {
	driver.Rows
	f     *sqlFaults
	query string
}

func (r *faultRows) Next(dest []driver.Value) error {
	if err := r.f.step("fetch " + r.query); err != nil {
		return err
	}
	return r.Rows.Next(dest)
}

// openFaulty opens the archive at path for writing, as it is (no migration),
// through the fault-injecting driver. The handle is closed when the test ends.
func openFaulty(t *testing.T, path string, f *sqlFaults) *sql.DB {
	t.Helper()
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(2000)")
	q.Add("_pragma", "journal_mode("+JournalMode+")")
	q.Set("_txlock", "immediate")
	inner, err := (&sqlitedriver.SQLite{}).OpenConnector(dsn(path, q))
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(&faultConnector{inner: inner, f: f})
	t.Cleanup(func() { db.Close() })
	return db
}
