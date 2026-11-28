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
	if got := ArchivePath(dir); got != filepath.Join(dir, "archive.db") {
		t.Fatalf("new archive: %s", got)
	}
	touchFile(t, filepath.Join(dir, "archive.sqlite"))
	if got := ArchivePath(dir); got != filepath.Join(dir, "archive.sqlite") {
		t.Fatalf("legacy archive kept: %s", got)
	}
	touchFile(t, filepath.Join(dir, "archive.db"))
	if got := ArchivePath(dir); got != filepath.Join(dir, "archive.db") {
		t.Fatalf("archive.db wins: %s", got)
	}
}

func TestDiscoverPeersBothNames(t *testing.T) {
	root := t.TempDir()
	touchFile(t, filepath.Join(root, "desktop", ArchiveRel))
	touchFile(t, filepath.Join(root, "laptop", LegacyArchiveRel))
	touchFile(t, filepath.Join(root, "tablet", ArchiveRel))
	touchFile(t, filepath.Join(root, "tablet", LegacyArchiveRel))
	got := DiscoverPeers(root, "desktop")
	if len(got) != 2 || got[0].Name != "laptop" || got[1].Name != "tablet" {
		t.Fatalf("peers: %+v", got)
	}
	if filepath.Base(got[0].Path) != "archive.sqlite" || filepath.Base(got[1].Path) != "archive.db" {
		t.Fatalf("paths: %+v", got)
	}
}

func TestDefaultArchive(t *testing.T) {
	home := t.TempDir()
	claude := filepath.Join(home, ".claude")
	idx := filepath.Join(home, ".index", "archive.db")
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
