package paths

import (
	"os"
	"path/filepath"
	"sort"
)

// Database file names. A new database is sessions.db. Earlier versions wrote
// archive.db and, before that, archive.sqlite; either is renamed when a
// writing command has it to itself (store.RenameToSessions).
const (
	ArchiveName       = "sessions.db"
	OldArchiveName    = "archive.db"
	LegacyArchiveName = "archive.sqlite"
)

// OldNames are the names a database had in earlier versions, newest first.
var OldNames = []string{OldArchiveName, LegacyArchiveName}

// ArchiveRel is the database location relative to a profile dir.
var ArchiveRel = filepath.Join("cache", "session-archive", ArchiveName)

// OldArchiveRel and LegacyArchiveRel are the locations under the old names.
var (
	OldArchiveRel    = filepath.Join("cache", "session-archive", OldArchiveName)
	LegacyArchiveRel = filepath.Join("cache", "session-archive", LegacyArchiveName)
)

// Rels lists every relative location, the current name first.
var Rels = []string{ArchiveRel, OldArchiveRel, LegacyArchiveRel}

// ArchivePath returns the database in dir: the first of sessions.db,
// archive.db and archive.sqlite that exists, else sessions.db.
func ArchivePath(dir string) string {
	if old := halfRenamed(dir); old != "" {
		return old
	}
	db := filepath.Join(dir, ArchiveName)
	for _, n := range append([]string{ArchiveName}, OldNames...) {
		if p := filepath.Join(dir, n); exists(p) {
			return p
		}
	}
	return db
}

// IndexDirName is the folder under the home directory where a new archive is
// created: ~/.index/sessions.db.
const IndexDirName = ".index"

// DefaultArchive picks the database when nothing is configured: an existing
// one wins (~/.index first, then the older cache/session-archive folder of
// claudeDir, see ArchivePath); with none, the new default ~/.index/sessions.db.
func DefaultArchive(home, claudeDir string) string {
	for _, dir := range []string{filepath.Join(home, IndexDirName), filepath.Join(claudeDir, "cache", "session-archive")} {
		if p := ArchivePath(dir); exists(p) {
			return p
		}
	}
	return filepath.Join(home, IndexDirName, ArchiveName)
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Peer is another profile's archive database.
type Peer struct {
	Name string // profile name
	Path string // archive database path
}

// Profiles locates the own profile from claudeDir (normally ~/.claude): the
// symlink is resolved, the own profile name is the basename of the resolved
// directory and the profiles directory is its parent.
func Profiles(claudeDir string) (own, profilesDir string) {
	real, err := filepath.EvalSymlinks(claudeDir)
	if err != nil {
		real = filepath.Clean(claudeDir)
	}
	return filepath.Base(real), filepath.Dir(real)
}

// ProfileRoots lists <profilesDir>/*/projects directories (sorted by profile
// name) as Peer{Name: profile, Path: projects dir}.
func ProfileRoots(profilesDir string) []Peer {
	return glob(profilesDir, "projects", true, "")
}

// DiscoverPeers lists each <profilesDir>/*/cache/session-archive/sessions.db
// (or, for an older database, archive.db or archive.sqlite) file, excluding the profile named own.
func DiscoverPeers(profilesDir, own string) []Peer {
	have := map[string]bool{}
	var out []Peer
	for _, rel := range Rels {
		for _, p := range glob(profilesDir, rel, false, own) {
			if !have[p.Name] {
				have[p.Name] = true
				out = append(out, p)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ProfileDirs lists the profile directories under profilesDir.
func ProfileDirs(profilesDir string) []Peer {
	return glob(profilesDir, "", true, "")
}

func glob(profilesDir, rel string, wantDir bool, skip string) []Peer {
	entries, err := os.ReadDir(profilesDir)
	if err != nil {
		return nil
	}
	var out []Peer
	for _, e := range entries {
		if e.Name() == skip || e.Name()[0] == '.' {
			continue
		}
		p := filepath.Join(profilesDir, e.Name(), rel)
		if fi, err := os.Stat(p); err != nil || fi.IsDir() != wantDir {
			continue
		}
		out = append(out, Peer{Name: e.Name(), Path: p})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
