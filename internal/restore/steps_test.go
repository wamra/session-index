package restore

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/ingest"
	"github.com/wamra/session-index/internal/store"
)

// Reusable steps for the tests of this package: given an archived profile,
// when an id is restored, then a folder holds exactly the wanted files.

// profileFile is one file of the archived profile, by its path below the
// profile folder (with forward slashes).
type profileFile struct {
	rel, content string
}

// archivedProfile is a profile folder that was swept into the archive.
type archivedProfile struct {
	dir   string // the profile folder; projects/ is the transcript root
	files []profileFile
	mtime time.Time
}

// The files of the profile givenArchivedProfile writes, by group.
var (
	transcriptFiles = []profileFile{
		{"projects/proj/" + sid + ".jsonl", userLine(1, longText) + "\n" + asstLine(2, longText)},
		{"projects/proj/" + sid + "/subagents/agent-x.jsonl", userLine(3, "subagent "+longText)},
	}
	toolResultFiles  = []profileFile{{"projects/proj/" + sid + "/tool-results/out.txt", "forty lines of tool output"}}
	memoryFiles      = []profileFile{{"projects/proj/memory/MEMORY.md", "# memory notes for the project"}}
	fileHistoryFiles = []profileFile{{"file-history/" + sid + "/abc@v1", "old snapshot"}}
	planFiles        = []profileFile{{"plans/a.md", "# plan a\n\nfirst"}, {"plans/b.md", "# plan b\n\nsecond"}}
	pasteFiles       = []profileFile{{"paste-cache/0123456789abcdef.txt", "pasted text"}}
	sessionTaskFiles = []profileFile{{"tasks/" + sid + "/1.json", `{"id":1}`}}
	sessionUploads   = []profileFile{{"uploads/" + sid + "/a.png", "\x89PNG bytes"}}
	looseTaskFiles   = []profileFile{{"tasks/top.json", `{"lists":[]}`}}
	looseUploads     = []profileFile{{"uploads/loose.bin", "loose upload"}}
)

func join(groups ...[]profileFile) []profileFile {
	var out []profileFile
	for _, g := range groups {
		out = append(out, g...)
	}
	return out
}

// givenArchivedProfile writes a profile named "p" with one session (main and
// subagent transcript, a tool result, a file-history snapshot, a task file
// and an upload), a memory file, two plans, a pasted text and a task file
// and an upload that belong to no session, and sweeps it into st.
func givenArchivedProfile(t *testing.T, st *store.Store) archivedProfile {
	t.Helper()
	p := archivedProfile{dir: t.TempDir(), mtime: time.Unix(1700000000, 0),
		files: join(transcriptFiles, toolResultFiles, memoryFiles, fileHistoryFiles, planFiles, pasteFiles,
			sessionTaskFiles, sessionUploads, looseTaskFiles, looseUploads)}
	for _, f := range p.files {
		path := p.path(f.rel)
		writeFile(t, path, f.content)
		if err := os.Chtimes(path, p.mtime, p.mtime); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := ingest.Sweep(context.Background(), st, filepath.Join(p.dir, "projects"), "p")
	if err != nil || sum.Files != 2 || sum.Failed != 0 || sum.AssetsFailed != 0 || sum.AssetsArchived != len(p.files)-2 {
		t.Fatalf("sweep of the profile: %+v %v", sum, err)
	}
	return p
}

// path is the place of rel in the profile folder.
func (p archivedProfile) path(rel string) string {
	return filepath.Join(p.dir, filepath.FromSlash(rel))
}

// givenOriginalsGone deletes the given files of the profile, as Claude
// Code's retention sweep does.
func givenOriginalsGone(t *testing.T, p archivedProfile, files []profileFile) {
	t.Helper()
	for _, f := range files {
		if err := os.Remove(p.path(f.rel)); err != nil {
			t.Fatal(err)
		}
	}
}

// toDirRel is where a file of the profile lands below a --to folder:
// transcripts and their assets at their path below projects/, every other
// file at its path below the profile.
func toDirRel(rel string) string {
	return strings.TrimPrefix(rel, "projects/")
}

// treeOf lists the regular files below dir as rel (forward slashes) -> content.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// thenTreeHolds fails unless the files below dir are exactly want, byte for
// byte. A leftover temp file of the restore shows up as an unwanted file.
func thenTreeHolds(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	got := treeOf(t, dir)
	var names []string
	for k := range got {
		names = append(names, k)
	}
	for k := range want {
		if _, ok := got[k]; !ok {
			names = append(names, k)
		}
	}
	sort.Strings(names)
	for _, k := range names {
		g, inGot := got[k]
		w, inWant := want[k]
		switch {
		case !inWant:
			t.Errorf("%s: unexpected file %s", dir, k)
		case !inGot:
			t.Errorf("%s: missing file %s", dir, k)
		case g != w:
			t.Errorf("%s: %s holds %q, want %q", dir, k, g, w)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

// thenPlaced fails unless placed is exactly the wanted paths, in any order.
func thenPlaced(t *testing.T, placed, want []string) {
	t.Helper()
	g, w := append([]string(nil), placed...), append([]string(nil), want...)
	sort.Strings(g)
	sort.Strings(w)
	if strings.Join(g, "\n") != strings.Join(w, "\n") {
		t.Fatalf("placed\n%s\nwant\n%s", strings.Join(g, "\n"), strings.Join(w, "\n"))
	}
}

// thenMtime fails unless path has the modification time want.
func thenMtime(t *testing.T, path string, want time.Time) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(want) {
		t.Fatalf("%s: mtime %v, want %v", path, fi.ModTime(), want)
	}
}

// thenRefused fails unless err is an error whose text holds want.
func thenRefused(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error %v, want one holding %q", err, want)
	}
}
