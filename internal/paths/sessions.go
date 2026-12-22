package paths

import (
	"os"
	"path/filepath"
)

// Canonical returns the file a database path stands for: the sessions.db
// beside it when path is the link an old name was left as, else path.
func Canonical(path string) string {
	if isOldName(filepath.Base(path)) && linksToArchive(path) {
		return filepath.Join(filepath.Dir(path), ArchiveName)
	}
	return path
}

// SidecarBase is the path the files named after the database (markers, locks,
// failure notes) are built on. A renamed database keeps the old name there, so
// this version and older ones, which open it through the link, agree on them.
func SidecarBase(path string) string {
	if filepath.Base(path) != ArchiveName {
		return path
	}
	for _, n := range OldNames {
		if old := filepath.Join(filepath.Dir(path), n); linksToArchive(old) {
			return old
		}
	}
	return path
}

func isOldName(n string) bool { return n == OldArchiveName || n == LegacyArchiveName }

func linksToArchive(p string) bool {
	t, err := os.Readlink(p)
	return err == nil && t == ArchiveName
}

// halfRenamed returns the old name in dir that is a second hard link of
// sessions.db: a rename stopped before the old name became a link. That
// database is still the old name's.
func halfRenamed(dir string) string {
	db, err := os.Lstat(filepath.Join(dir, ArchiveName))
	if err != nil {
		return ""
	}
	for _, n := range OldNames {
		p := filepath.Join(dir, n)
		if fi, err := os.Lstat(p); err == nil && os.SameFile(db, fi) {
			return p
		}
	}
	return ""
}
