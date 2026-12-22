package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/wamra/session-index/internal/filelock"
	"github.com/wamra/session-index/internal/paths"
)

// renameLock serializes the processes of this version that rename a database.
const renameLock = "rename.lock"

// guardSuffixes name the directories left where SQLite would put the journal
// files of the old name. A process that resolved the old name before it became
// a link would otherwise write its own -wal beside the one everyone else uses,
// which corrupts the database; with a directory there its write fails instead.
// Nothing else opens them: SQLite follows the link and names its files after
// sessions.db.
var guardSuffixes = []string{"-wal", "-journal"}

// RenameToSessions renames a database called archive.db or archive.sqlite to
// sessions.db, leaving the old name as a link to it so that older versions
// keep using the same data, and returns the path to open. It does so only when
// no other connection has the database open. Otherwise, on Windows, or where
// no link can be made, it returns path as it is. It never returns an error:
// every step leaves a database that works, and a later call finishes the job.
func RenameToSessions(path string) string {
	base := filepath.Base(path)
	if runtime.GOOS == "windows" || (base != paths.OldArchiveName && base != paths.LegacyArchiveName) {
		return path
	}
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		return paths.Canonical(path)
	}
	dir := filepath.Dir(path)
	var lk *filelock.Lock
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var err error
		if lk, err = filelock.Try(filepath.Join(dir, renameLock)); err == nil {
			break
		}
		if !errors.Is(err, filelock.ErrLocked) || time.Now().After(deadline) {
			return paths.Canonical(path)
		}
	}
	defer lk.Release()
	_ = renameLocked(path) // skipped or stopped: a later call finishes it
	return paths.Canonical(path)
}

var errSkipRename = errors.New("not renamed")

// BeforeRenameStep, when set, runs before each step of a rename and stops it
// with its error (for tests).
var BeforeRenameStep func(step string) error

func renameStep(name string) error {
	if BeforeRenameStep != nil {
		return BeforeRenameStep(name)
	}
	return nil
}

func renameLocked(path string) error {
	dir := filepath.Dir(path)
	target := filepath.Join(dir, paths.ArchiveName)
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return errSkipRename // another process did it
	}
	// Left by a restore by hand over the link: they would stop this database
	// from being opened. Only an empty directory is removed.
	for _, s := range guardSuffixes {
		if g, err := os.Lstat(path + s); err == nil && g.IsDir() {
			os.Remove(path + s)
		}
	}
	if t, err := os.Lstat(target); err == nil {
		if !os.SameFile(t, fi) {
			return errSkipRename // two databases: doctor reports it
		}
		if err := os.Remove(target); err != nil { // a rename that stopped halfway
			return err
		}
	}
	// An encrypt or decrypt run owns the database, or one was interrupted.
	if checkMarker(path) != nil {
		return errSkipRename
	}
	// Can a link be made here at all?
	tmp := path + ".link"
	os.Remove(tmp)
	if err := os.Symlink(paths.ArchiveName, tmp); err != nil {
		return err
	}
	defer os.Remove(tmp)

	key, err := keyFor(path)
	if err != nil {
		return err
	}
	ctx := context.Background()
	db, err := openRaw(path, key, false)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return redact(err, key)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA busy_timeout=100`); err != nil {
		return redact(err, key)
	}
	// Leaving WAL mode folds the WAL into the file and succeeds only when no
	// other connection has it open; the exclusive lock is then kept until
	// conn closes.
	if err := holdExclusively(ctx, conn, 0); err != nil {
		return redact(err, key)
	}
	for _, s := range sideFiles {
		if exists(path + s) {
			return errSkipRename
		}
	}
	if err := renameStep("link"); err != nil {
		return err
	}
	// A second name first, then the link over the old one in a single step:
	// there is no moment without a database under the old name.
	if err := os.Link(path, target); err != nil {
		return err
	}
	if err := renameStep("swap"); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(target)
		return err
	}
	if err := renameStep("guard"); err != nil {
		return err
	}
	for _, s := range guardSuffixes {
		if err := os.Mkdir(path+s, 0o700); err != nil {
			return err
		}
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync() // best effort: make the renames durable
		d.Close()
	}
	return nil
}
