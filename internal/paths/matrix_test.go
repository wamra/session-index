package paths

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
)

// Reusable steps: a tree of files under a temp folder, and the sorted list
// of what a walk visits.

// givenTree creates the files (paths with forward slashes, relative to the
// returned root).
func givenTree(t *testing.T, files ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, f := range files {
		touch(t, filepath.Join(root, filepath.FromSlash(f)))
	}
	return root
}

// thenVisited fails unless got is exactly the files want below root.
func thenVisited(t *testing.T, root string, got []string, want ...string) {
	t.Helper()
	for i, w := range want {
		want[i] = filepath.Join(root, filepath.FromSlash(w))
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("visited %v, want %v", got, want)
	}
}

// Where a file that is not a transcript sits in the projects tree decides
// its kind and its owning session; the file name decides the rest.
// Full factorial: 9 x 4 is small and the two conditions interact (a
// tool result stays a tool result whatever its name).
var assetMatrix = matrixtest.Matrix{
	Name: "asset classification",
	Dims: []matrixtest.Dim{
		{Name: "place", Levels: []string{"outside-root", "in-root", "in-project", "memory", "below-memory", "in-session", "tool-results", "workflows", "wf-folder"}},
		{Name: "name", Levels: []string{"notes.md", "agent.meta.json", "out.txt", "log.jsonl"}},
	},
	Strategy: matrixtest.Full,
}

// assetPlaces is the folder of each place, below the root.
var assetPlaces = map[string]string{
	"outside-root": "..",
	"in-root":      ".",
	"in-project":   "slug",
	"memory":       "slug/memory",
	"below-memory": "slug/memory/sub",
	"in-session":   "slug/sid",
	"tool-results": "slug/sid/tool-results",
	"workflows":    "slug/sid/workflows/run1",
	"wf-folder":    "slug/sid/subagents/wf_7",
}

// assetOracle is the documented classification (see ClassifyAsset).
func assetOracle(c matrixtest.Combo) (AssetInfo, bool) {
	place, name := c.Get("place"), c.Get("name")
	if name == "log.jsonl" || place == "outside-root" || place == "in-root" {
		return AssetInfo{}, false
	}
	switch place {
	case "in-project":
		return AssetInfo{Kind: AssetOther, ProjectSlug: "slug"}, true
	case "memory":
		kind := AssetOther
		if name == "notes.md" {
			kind = AssetMemory
		}
		return AssetInfo{SessionID: "memory:slug", Kind: kind, ProjectSlug: "slug"}, true
	case "below-memory":
		return AssetInfo{SessionID: "memory:slug", Kind: AssetOther, ProjectSlug: "slug"}, true
	}
	info := AssetInfo{SessionID: "sid", Kind: AssetOther, ProjectSlug: "slug"}
	switch {
	case place == "tool-results":
		info.Kind = AssetToolResult
	case name == "agent.meta.json":
		info.Kind = AssetMeta
	case place == "workflows" || place == "wf-folder":
		info.Kind = AssetWorkflow
	}
	return info, true
}

func TestClassifyAssetMatrix(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	matrixtest.Run(t, assetMatrix, func(t *testing.T, c matrixtest.Combo) {
		p := filepath.Join(root, filepath.FromSlash(assetPlaces[c.Get("place")]), c.Get("name"))
		want, wantOK := assetOracle(c)
		// The root is accepted with and without a trailing separator.
		for _, r := range []string{root, root + string(filepath.Separator)} {
			got, ok := ClassifyAsset(r, p)
			if ok != wantOK || got != want {
				t.Errorf("ClassifyAsset(%q, %q) = %+v, %v; want %+v, %v", r, p, got, ok, want, wantOK)
			}
		}
	})
}

// With nothing configured the archive in use is an existing one: the home
// index folder before the older cache folder, archive.db before
// archive.sqlite in each; without any, a new sessions.db in the index folder.
// (sessions.db beside an old name is TestArchivePath's.)
// Full factorial: 4 x 4 is small and the two folders interact.
var defaultArchiveMatrix = matrixtest.Matrix{
	Name: "default archive location",
	Dims: []matrixtest.Dim{
		{Name: "index-folder", Levels: []string{"none", "db", "sqlite", "both"}},
		{Name: "cache-folder", Levels: []string{"none", "db", "sqlite", "both"}},
	},
	Strategy: matrixtest.Full,
}

func TestDefaultArchiveMatrix(t *testing.T) {
	matrixtest.Run(t, defaultArchiveMatrix, func(t *testing.T, c matrixtest.Combo) {
		home := t.TempDir()
		claude := filepath.Join(home, ".claude")
		dirs := map[string]string{"index-folder": filepath.Join(home, ".index"), "cache-folder": filepath.Join(claude, "cache", "session-archive")}
		for dim, dir := range dirs {
			if c.Is(dim, "db") || c.Is(dim, "both") {
				touch(t, filepath.Join(dir, "archive.db"))
			}
			if c.Is(dim, "sqlite") || c.Is(dim, "both") {
				touch(t, filepath.Join(dir, "archive.sqlite"))
			}
		}
		name := func(dim string) string {
			if c.Is(dim, "sqlite") {
				return "archive.sqlite"
			}
			return "archive.db"
		}
		want := filepath.Join(dirs["index-folder"], "sessions.db")
		switch {
		case !c.Is("index-folder", "none"):
			want = filepath.Join(dirs["index-folder"], name("index-folder"))
		case !c.Is("cache-folder", "none"):
			want = filepath.Join(dirs["cache-folder"], name("cache-folder"))
		}
		if got := DefaultArchive(home, claude); got != want {
			t.Errorf("DefaultArchive = %s, want %s", got, want)
		}
		// Looking never creates, moves or renames anything.
		for dim, dir := range dirs {
			entries, _ := os.ReadDir(dir)
			wantN := map[string]int{"none": 0, "db": 1, "sqlite": 1, "both": 2}[c.Get(dim)]
			if len(entries) != wantN {
				t.Errorf("%s holds %d files after the call, want %d", dir, len(entries), wantN)
			}
		}
	})
}

func TestWalkAssets(t *testing.T) {
	root := givenTree(t,
		"slug/sid.jsonl",
		"slug/notes.txt",
		"slug/memory/MEMORY.md",
		"slug/sid/tool-results/out.txt",
		"slug/sid/subagents/agent-abc.jsonl",
		"slug/sid/subagents/agent-abc.meta.json",
	)
	if err := os.MkdirAll(filepath.Join(root, "slug", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := WalkAssets(root, func(p string) { got = append(got, p) }); err != nil {
		t.Fatal(err)
	}
	thenVisited(t, root, got, "slug/notes.txt", "slug/memory/MEMORY.md", "slug/sid/tool-results/out.txt", "slug/sid/subagents/agent-abc.meta.json")

	// Walk is the complement: only the transcripts.
	got = nil
	if err := Walk(root, func(p string) { got = append(got, p) }); err != nil {
		t.Fatal(err)
	}
	thenVisited(t, root, got, "slug/sid.jsonl", "slug/sid/subagents/agent-abc.jsonl")

	missing := filepath.Join(root, "no-such-folder")
	called := false
	if err := WalkAssets(missing, func(string) { called = true }); err == nil || called {
		t.Errorf("a root that does not exist: err %v, called %v", err, called)
	}
	if err := Walk(missing, func(string) { called = true }); err == nil || called {
		t.Errorf("Walk of a root that does not exist: err %v, called %v", err, called)
	}
}

func TestClassifyFileHistory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "file-history")
	for _, tc := range []struct {
		rel  string
		want AssetInfo
		ok   bool
	}{
		{"sid/abc@v1", AssetInfo{SessionID: "sid", Kind: AssetFileHistory}, true},
		{"sid/deep/er/abc@v2", AssetInfo{SessionID: "sid", Kind: AssetFileHistory}, true},
		{"stray-file", AssetInfo{}, false}, // no session folder above it
		{".", AssetInfo{}, false},
		{"..", AssetInfo{}, false},
		{"../elsewhere/sid/abc@v1", AssetInfo{}, false},
	} {
		got, ok := ClassifyFileHistory(dir, filepath.Join(dir, filepath.FromSlash(tc.rel)))
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: %+v, %v; want %+v, %v", tc.rel, got, ok, tc.want, tc.ok)
		}
	}
}

func TestClassifyProfileDirRefusesPathsOutside(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plans")
	for _, p := range []string{dir, filepath.Dir(dir), filepath.Join(filepath.Dir(dir), "tasks", "a.json")} {
		if got, ok := ClassifyProfileDir(dir, AssetPlans, "mac", p); ok {
			t.Errorf("%s: %+v, want it refused", p, got)
		}
	}
}

func TestProfileDirs(t *testing.T) {
	profiles := fakeProfiles(t)
	if err := os.MkdirAll(filepath.Join(profiles, ".hidden"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Every profile folder, sorted by name, whether or not it has an
	// archive; files and dot folders are not profiles.
	want := []Peer{
		{Name: "default", Path: filepath.Join(profiles, "default")},
		{Name: "desktop", Path: filepath.Join(profiles, "desktop")},
		{Name: "laptop", Path: filepath.Join(profiles, "laptop")},
	}
	if got := ProfileDirs(profiles); !reflect.DeepEqual(got, want) {
		t.Errorf("ProfileDirs = %+v, want %+v", got, want)
	}
	if got := ProfileDirs(filepath.Join(profiles, "missing")); got != nil {
		t.Errorf("a folder that does not exist: %+v", got)
	}
}
