package paths

import (
	"os"
	"path/filepath"
	"sort"
)

// Archive file names. New archives are archive.db; archives created before the
// rename keep working under their old name and are never renamed automatically.
const (
	ArchiveName       = "archive.db"
	LegacyArchiveName = "archive.sqlite"
)

// ArchiveRel is the archive database location relative to a profile dir.
var ArchiveRel = filepath.Join("cache", "session-archive", ArchiveName)

// LegacyArchiveRel is the location used by archives created before the rename.
var LegacyArchiveRel = filepath.Join("cache", "session-archive", LegacyArchiveName)

// ArchivePath returns the archive file in dir: archive.db when it exists, else
// an existing archive.sqlite, else archive.db (the default for a new archive).
func ArchivePath(dir string) string {
	db := filepath.Join(dir, ArchiveName)
	if _, err := os.Stat(db); err == nil {
		return db
	}
	old := filepath.Join(dir, LegacyArchiveName)
	if _, err := os.Stat(old); err == nil {
		return old
	}
	return db
}

// IndexDirName is the folder under the home directory where a new archive is
// created: ~/.index/archive.db.
const IndexDirName = ".index"

// DefaultArchive picks the archive when nothing is configured: an existing
// archive wins (~/.index first, then the older cache/session-archive folder of
// claudeDir, each as archive.db or archive.sqlite); with none, the new default
// ~/.index/archive.db. Nothing is moved or renamed.
func DefaultArchive(home, claudeDir string) string {
	fresh := filepath.Join(home, IndexDirName, ArchiveName)
	for _, dir := range []string{filepath.Join(home, IndexDirName), filepath.Join(claudeDir, "cache", "session-archive")} {
		if p := ArchivePath(dir); p != filepath.Join(dir, ArchiveName) || exists(p) {
			return p
		}
	}
	return fresh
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

// DiscoverPeers lists each <profilesDir>/*/cache/session-archive/archive.db
// (or, for an older archive, archive.sqlite) file, excluding the profile named own.
func DiscoverPeers(profilesDir, own string) []Peer {
	have := map[string]bool{}
	var out []Peer
	for _, rel := range []string{ArchiveRel, LegacyArchiveRel} {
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
