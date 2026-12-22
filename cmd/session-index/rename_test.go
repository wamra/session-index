package main

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/store"
)

// A writing open renames an old default name, rewrites a paths.db that pins it
// (keeping the previous file) and leaves a path set by SESSION_INDEX_DB alone.
func TestOpenRenamesAndRepinsConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the old name is kept on Windows")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := filepath.Join(home, "config.json")
	t.Setenv("SESSION_INDEX_CONFIG", cfg)
	for _, k := range []string{"SESSION_INDEX_DB", "SESSION_ARCHIVE_DB"} {
		t.Setenv(k, "")
	}
	old := filepath.Join(home, "data", "archive.db")
	st, err := store.Open(old)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	before := `{"paths":{"db":"~/data/archive.db"},"search":{"default_k":7}}`
	if err := os.WriteFile(cfg, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	now := filepath.Join(home, "data", "sessions.db")

	t.Setenv("SESSION_INDEX_DB", old)
	if got := renameDatabase(old, io.Discard); got != old {
		t.Fatalf("a path from the environment was renamed: %s", got)
	}
	t.Setenv("SESSION_INDEX_DB", "")

	st, err = openStore()
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if st.Path() != now || dbPath() != now {
		t.Fatalf("opened %s, configured %s", st.Path(), dbPath())
	}
	got, _ := os.ReadFile(cfg)
	if !strings.Contains(string(got), `"~/data/sessions.db"`) || !strings.Contains(string(got), `"default_k": 7`) {
		t.Errorf("config: %s", got)
	}
	if bak, _ := os.ReadFile(cfg + ".bak"); string(bak) != before {
		t.Errorf("backup: %q", bak)
	}
	if other := otherArchive(now); other != "" {
		t.Errorf("the link was taken for a second database: %s", other)
	}
}
