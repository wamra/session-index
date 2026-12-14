package restore

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
)

// restoredFiles is the documented selection: which files of the profile an
// id restores under the given options. A session restores its transcripts
// and the assets below its project folder; its file-history snapshots only
// with FileHistory; its tasks and uploads (and the snapshots) only with
// ProfileDirs. A memory id restores the memory files of the project. A
// pseudo-session of a profile folder restores the files of that folder that
// belong to no session, without any option; a per-file id restores that one
// file. An id the archive does not know restores nothing and is an error.
func restoredFiles(id, options string) []profileFile {
	switch id {
	case "session":
		out := join(transcriptFiles, toolResultFiles)
		if options == "file-history" || options == "profile-dirs" {
			out = join(out, fileHistoryFiles)
		}
		if options == "profile-dirs" {
			out = join(out, sessionTaskFiles, sessionUploads)
		}
		return out
	case "memory":
		return memoryFiles
	case "plans":
		return planFiles
	case "one-plan":
		return planFiles[1:]
	case "paste-cache":
		return pasteFiles
	case "tasks":
		return looseTaskFiles
	case "uploads":
		return looseUploads
	}
	return nil
}

// Pairwise: 96 combinations. The options only change what a real session
// restores, and the destination and its state apply to every id alike, so
// every pair of levels is enough.
func TestRestoreSelectionMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("takes several seconds")
	}
	ids := map[string]string{
		"session": sid, "memory": "memory:proj", "plans": "plans:p", "one-plan": "plans:p/b.md",
		"paste-cache": "paste-cache:p", "tasks": "tasks:p", "uploads": "uploads:p",
		"unknown": "99999999-9999-9999-9999-999999999999",
	}
	m := matrixtest.Matrix{
		Name: "restore-selection",
		Dims: []matrixtest.Dim{
			{Name: "id", Levels: []string{"session", "memory", "plans", "one-plan", "paste-cache", "tasks", "uploads", "unknown"}},
			{Name: "options", Levels: []string{"none", "file-history", "profile-dirs"}},
			{Name: "destination", Levels: []string{"to-folder", "in-place"}},
			{Name: "target", Levels: []string{"free", "taken"}},
		},
		Strategy: matrixtest.Pairwise,
		Exclude: []matrixtest.Exclusion{{
			Reason: "an id with no archived file has no target that could be taken",
			Match:  func(c matrixtest.Combo) bool { return c.Is("id", "unknown") && c.Is("target", "taken") },
		}},
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		st := openStore(t)
		p := givenArchivedProfile(t, st)
		want := restoredFiles(c.Get("id"), c.Get("options"))
		opts := Options{InPlace: c.Is("destination", "in-place"),
			FileHistory: c.Is("options", "file-history"), ProfileDirs: c.Is("options", "profile-dirs")}
		taken := c.Is("target", "taken")

		// The folder the restore writes below, what it holds before, and
		// where each wanted file lands in it.
		dir := t.TempDir()
		place := toDirRel
		before := map[string]string{}
		if opts.InPlace {
			dir, place = p.dir, func(rel string) string { return rel }
			for _, f := range p.files {
				before[f.rel] = f.content
			}
			gone := want
			if taken {
				gone = want[:len(want)-1] // the last original is still there
			}
			givenOriginalsGone(t, p, gone)
			for _, f := range gone {
				delete(before, f.rel)
			}
		} else if taken {
			rel := place(want[len(want)-1].rel)
			writeFile(t, filepath.Join(dir, filepath.FromSlash(rel)), "keep me")
			before[rel] = "keep me"
		}
		toDir := dir
		if opts.InPlace {
			toDir = ""
		}

		placed, err := SessionOptions(context.Background(), st, ids[c.Get("id")], toDir, opts)

		switch {
		case len(want) == 0:
			thenRefused(t, err, "no files for session "+ids[c.Get("id")])
			thenTreeHolds(t, dir, before)
		case taken:
			// Refused before anything is written; what was there is untouched.
			thenRefused(t, err, "already exists")
			if len(placed) != 0 {
				t.Fatalf("a refused restore placed %v", placed)
			}
			thenTreeHolds(t, dir, before)
		default:
			if err != nil {
				t.Fatal(err)
			}
			after := before
			var targets []string
			for _, f := range want {
				after[place(f.rel)] = f.content
				targets = append(targets, filepath.Join(dir, filepath.FromSlash(place(f.rel))))
			}
			thenPlaced(t, placed, targets)
			thenTreeHolds(t, dir, after)
			for _, target := range targets {
				thenMtime(t, target, p.mtime)
			}
		}
	})
}
