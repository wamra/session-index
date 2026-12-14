package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// SnapshotOpts tunes Snapshot.
type SnapshotOpts struct {
	// Key encrypts the copy (32 bytes); nil writes a plaintext copy.
	Key []byte
	// Replace allows dst to exist; it is replaced atomically.
	Replace bool
}

// SnapshotResult describes a finished copy.
type SnapshotResult struct {
	Size   int64            // bytes
	Tables map[string]int64 // row counts of the copy
}

// Snapshot writes a consistent, verified copy of the archive at src to dst
// while other processes may go on writing src.
//
// The copy is made with VACUUM INTO, which reads one snapshot of src (a read
// transaction: writers are not blocked in WAL mode) and writes a compacted
// database whose journal mode is DELETE. It is written under a temporary name
// next to dst, checked (integrity_check, the same tables, row counts within
// what src held just before and just after the copy), flushed, and only then
// renamed to dst, so dst is never seen half-written. src is never written.
func Snapshot(ctx context.Context, src, dst string, o SnapshotOpts) (SnapshotResult, error) {
	var res SnapshotResult
	if o.Key != nil && len(o.Key) != 32 {
		return res, errors.New("invalid key length")
	}
	if sameFile(src, dst) {
		return res, errors.New("the copy cannot replace the archive it is made from")
	}
	if exists(dst) && !o.Replace {
		return res, fmt.Errorf("%s exists", dst)
	}
	if err := checkMarker(src); err != nil {
		return res, err
	}
	srcKey, err := keyFor(src)
	if err != nil {
		return res, err
	}
	if have, err := Sniff(src); err != nil {
		return res, err
	} else if have == FileAbsent {
		return res, fmt.Errorf("no archive at %s", src)
	}
	dstKey := ""
	if o.Key != nil {
		dstKey = fmt.Sprintf("%x", o.Key)
	}
	redactAll := func(e error) error { return redact(redact(e, srcKey), dstKey) }
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return res, err
	}

	// Read-only at the file level, but not query_only: that pragma also
	// refuses VACUUM INTO, which writes only the copy.
	sq := url.Values{}
	sq.Set("mode", "ro")
	sq.Add("_pragma", "busy_timeout(5000)")
	withKey(sq, srcKey)
	db, err := openDB(src, sq)
	if err != nil {
		return res, redact(err, srcKey)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()
	if err := probe(db, src, srcKey); err != nil {
		return res, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return res, redact(err, srcKey)
	}
	defer conn.Close()

	tmp := fmt.Sprintf("%s.tmp-%d", dst, os.Getpid())
	removeDB(tmp)
	done := false
	defer func() {
		if !done {
			removeDB(tmp)
		}
	}()
	// VACUUM INTO cannot run inside a transaction, so the copy's row counts
	// are checked against the counts just before and just after it.
	before, err := tableCounts(ctx, conn)
	if err != nil {
		return res, redact(err, srcKey)
	}
	q := url.Values{}
	withKey(q, dstKey)
	if _, err := conn.ExecContext(ctx, `VACUUM INTO ?`, dsn(tmp, q)); err != nil {
		return res, fmt.Errorf("copy: %w", redactAll(err))
	}
	after, err := tableCounts(ctx, conn)
	if err != nil {
		return res, redact(err, srcKey)
	}
	conn.Close()
	db.Close()
	if err := os.Chmod(tmp, 0o600); err != nil {
		return res, err
	}
	got, err := checkSnapshot(ctx, tmp, dstKey, before, after)
	if err != nil {
		return res, fmt.Errorf("verify: %w", redactAll(err))
	}
	if err := syncFile(tmp); err != nil {
		return res, err
	}
	if exists(dst) && !o.Replace {
		return res, fmt.Errorf("%s exists", dst)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return res, err
	}
	done = true
	if d, err := os.Open(filepath.Dir(dst)); err == nil {
		d.Sync() // best effort: make the rename durable
		d.Close()
	}
	fi, err := os.Stat(dst)
	if err != nil {
		return res, err
	}
	res.Size, res.Tables = fi.Size(), got
	return res, nil
}

// checkSnapshot opens the copy read-only and checks it.
func checkSnapshot(ctx context.Context, path, hexKey string, before, after map[string]int64) (map[string]int64, error) {
	db, err := openRaw(path, hexKey, true)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := probe(db, path, hexKey); err != nil {
		return nil, err
	}
	var res string
	if err := db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&res); err != nil {
		return nil, redact(err, hexKey)
	}
	if res != "ok" {
		return nil, fmt.Errorf("integrity_check of the copy: %s", res)
	}
	var jm string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&jm); err != nil {
		return nil, redact(err, hexKey)
	}
	if !strings.EqualFold(jm, "delete") {
		return nil, fmt.Errorf("journal mode of the copy is %s, want delete", jm)
	}
	got, err := tableCounts(ctx, db)
	if err != nil {
		return nil, redact(err, hexKey)
	}
	if len(got) != len(before) || len(got) != len(after) {
		return nil, fmt.Errorf("the copy has %d tables, the archive %d", len(got), len(after))
	}
	shadow, err := shadowTables(ctx, db)
	if err != nil {
		return nil, redact(err, hexKey)
	}
	for n, g := range got {
		b, okb := before[n]
		a, oka := after[n]
		if !okb || !oka {
			return nil, fmt.Errorf("table %s is not in the archive", n)
		}
		// A virtual table's shadow tables are its private storage: FTS5 merges
		// segments, so their row counts can rise and fall while a writer works.
		// The virtual table itself is counted, and integrity_check covers them.
		if shadow[n] {
			continue
		}
		if g < min(a, b) || g > max(a, b) {
			return nil, fmt.Errorf("table %s: the copy has %d rows, the archive had %d before and %d after the copy", n, g, b, a)
		}
	}
	return got, nil
}

// shadowTables names the shadow tables of every virtual table in db: the
// tables whose name is a virtual table's name followed by "_".
func shadowTables(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT t.name FROM sqlite_master t JOIN sqlite_master v
		ON v.type = 'table' AND v.sql LIKE 'CREATE VIRTUAL TABLE%' AND t.name LIKE v.name || '\_%' ESCAPE '\'
		WHERE t.type = 'table' AND (t.sql IS NULL OR t.sql NOT LIKE 'CREATE VIRTUAL TABLE%')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	return out, rows.Err()
}

func sameFile(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}
