package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func touchFile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestArchivePath(t *testing.T) {
	dir := t.TempDir()
	want := func(name, why string) {
		t.Helper()
		if got := ArchivePath(dir); got != filepath.Join(dir, name) {
			t.Fatalf("%s: %s", why, got)
		}
	}
	want("sessions.db", "new database")
	touchFile(t, filepath.Join(dir, "archive.sqlite"))
	want("archive.sqlite", "legacy database kept")
	touchFile(t, filepath.Join(dir, "archive.db"))
	want("archive.db", "archive.db wins over archive.sqlite")
	touchFile(t, filepath.Join(dir, "sessions.db"))
	want("sessions.db", "sessions.db wins")
}

// A rename that stopped between the second name and the link leaves one file
// under both names: it is still the old name's.
func TestHalfRenamedAndLinked(t *testing.T) {
	dir := t.TempDir()
	old, db := filepath.Join(dir, "archive.db"), filepath.Join(dir, "sessions.db")
	touchFile(t, old)
	if err := os.Link(old, db); err != nil {
		t.Skip(err)
	}
	if got := ArchivePath(dir); got != old {
		t.Fatalf("half renamed: %s", got)
	}
	if Canonical(old) != old || SidecarBase(db) != db {
		t.Fatal("no link yet")
	}
	os.Remove(old)
	if err := os.Symlink("sessions.db", old); err != nil {
		t.Skip(err)
	}
	if ArchivePath(dir) != db || Canonical(old) != db || SidecarBase(db) != old {
		t.Fatalf("linked: %s %s %s", ArchivePath(dir), Canonical(old), SidecarBase(db))
	}
}

func TestDiscoverPeersBothNames(t *testing.T) {
	root := t.TempDir()
	touchFile(t, filepath.Join(root, "desktop", ArchiveRel))
	touchFile(t, filepath.Join(root, "laptop", LegacyArchiveRel))
	touchFile(t, filepath.Join(root, "tablet", ArchiveRel))
	touchFile(t, filepath.Join(root, "tablet", LegacyArchiveRel))
	touchFile(t, filepath.Join(root, "phone", OldArchiveRel))
	got := DiscoverPeers(root, "desktop")
	if len(got) != 3 || got[0].Name != "laptop" || got[1].Name != "phone" || got[2].Name != "tablet" {
		t.Fatalf("peers: %+v", got)
	}
	if filepath.Base(got[0].Path) != "archive.sqlite" || filepath.Base(got[1].Path) != "archive.db" || filepath.Base(got[2].Path) != "sessions.db" {
		t.Fatalf("paths: %+v", got)
	}
}

func TestDefaultArchive(t *testing.T) {
	home := t.TempDir()
	claude := filepath.Join(home, ".claude")
	idx := filepath.Join(home, ".index", "sessions.db")
	oldDB := filepath.Join(claude, "cache", "session-archive", "archive.db")
	oldSQ := filepath.Join(claude, "cache", "session-archive", "archive.sqlite")
	if got := DefaultArchive(home, claude); got != idx {
		t.Fatalf("new install: %s", got)
	}
	touchFile(t, oldSQ)
	if got := DefaultArchive(home, claude); got != oldSQ {
		t.Fatalf("existing archive.sqlite kept: %s", got)
	}
	touchFile(t, oldDB)
	if got := DefaultArchive(home, claude); got != oldDB {
		t.Fatalf("old folder archive.db wins over archive.sqlite: %s", got)
	}
	touchFile(t, idx)
	if got := DefaultArchive(home, claude); got != idx {
		t.Fatalf("~/.index wins: %s", got)
	}
}
