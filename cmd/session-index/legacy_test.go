package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The doctor reports leftovers of older install routes with the documented
// commands and writes nothing into the Claude Code folder.
func TestCLIDoctorLegacyLeftoversAreReadOnly(t *testing.T) {
	seedRoot(t)
	home := t.TempDir()
	setHome(t, home)
	claude := filepath.Join(home, ".claude")
	settings := filepath.Join(claude, "settings.json")
	os.MkdirAll(filepath.Join(claude, "skills", "session-search"), 0o755)
	os.MkdirAll(filepath.Join(claude, "agents"), 0o755)
	os.WriteFile(filepath.Join(claude, "skills", "session-search", "SKILL.md"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(claude, "agents", "session-searcher.md"), []byte("x"), 0o644)
	os.WriteFile(settings, []byte(`{"enabledPlugins":{"session-index@session-index":true},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"session-index ingest --stdin-hook"}]}]}}`+"\n"), 0o644)
	before := listTree(t, claude)
	code, out, _ := runCLI(t, "doctor")
	if code != 1 {
		t.Fatalf("doctor exit %d, want 1\n%s", code, out)
	}
	for _, want := range []string{
		"claude plugin uninstall session-index@session-index",
		"claude plugin marketplace add wamra/wammy-plugins",
		"claude plugin install session-index@wammy-plugins",
		"remove the three ingest entries",
		filepath.Join(claude, "skills", "session-search"),
		filepath.Join(claude, "agents", "session-searcher.md"),
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q\n%s", want, out)
		}
	}
	if after := listTree(t, claude); after != before {
		t.Fatalf("doctor changed %s:\nbefore:\n%s\nafter:\n%s", claude, before, after)
	}
}

func listTree(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err == nil {
			b.WriteString(p + " " + fi.ModTime().String() + " " + string(rune('0'+fi.Size()%10)) + "\n")
		}
		return nil
	})
	return b.String()
}
