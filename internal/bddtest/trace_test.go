package bddtest

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repoRoot is the module root: this package lives in internal/bddtest.
const repoRoot = "../.."

// TestScenarioTraceability checks every features_behaviour directory of the
// repository: each scenario has one well-formed id, no id is used twice
// anywhere, every directory is loaded by a Go suite, and the table of gaps
// matches the scenarios tagged @gap in both directions. (Whether a scenario's
// steps are bound to Go code is checked by its own suite, which runs with
// godog's strict mode; Runner.Check there fails on a scenario that never ran.)
func TestScenarioTraceability(t *testing.T) {
	var dirs []string
	err := filepath.WalkDir(repoRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() && d.Name() == DirName {
			dirs = append(dirs, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) == 0 {
		t.Fatalf("no %s directory under %s", DirName, repoRoot)
	}
	byID := map[string]Scenario{}
	gapIDs := map[string]bool{}
	total := 0
	for _, dir := range dirs {
		if !loadedBySuite(dir) {
			t.Errorf("%s: no Go test of the package loads this directory", dir)
		}
		list, problems, err := Scan(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range problems {
			t.Error(p)
		}
		for _, s := range list {
			total++
			if s.ID == "" {
				continue
			}
			if prev, dup := byID[s.ID]; dup {
				t.Errorf("id %s is used at %s:%d and at %s:%d", s.ID, prev.File, prev.Line, s.File, s.Line)
			}
			byID[s.ID] = s
			if s.Gap {
				gapIDs[s.ID] = true
			}
		}
	}
	for id := range gapIDs {
		if Gaps[id] == "" {
			t.Errorf("%s is tagged @gap but bddtest.Gaps has no reason for it", id)
		}
	}
	for id, why := range Gaps {
		s, ok := byID[id]
		switch {
		case !ok:
			t.Errorf("bddtest.Gaps names %s, which no scenario has", id)
		case !s.Gap:
			t.Errorf("bddtest.Gaps names %s, which is not tagged @gap", id)
		case strings.TrimSpace(why) == "" || strings.Contains(why, "\n"):
			t.Errorf("the reason for %s must be one non-empty line", id)
		}
	}
	t.Logf("%d scenarios in %d directories, %d of them gaps", total, len(dirs), len(gapIDs))
	for id := range gapIDs {
		t.Logf("gap %s: %s", id, Gaps[id])
	}
}

// loadedBySuite reports whether a test file next to the directory names it as
// a godog path.
func loadedBySuite(dir string) bool {
	parent := filepath.Dir(dir)
	files, _ := filepath.Glob(filepath.Join(parent, "*_test.go"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err == nil && strings.Contains(string(b), `"`+DirName+`"`) {
			return true
		}
	}
	return false
}
