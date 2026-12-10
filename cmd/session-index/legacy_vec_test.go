package main

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/store"
)

// installLegacyArchive puts the vec0 archive of internal/store/testdata (an
// earlier version's format, 4-dim vectors) at the archive path.
func installLegacyArchive(t *testing.T, db string) {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "..", "internal", "store", "testdata", "legacy-vec0.db.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Dir(db), 0o700)
	out, err := os.Create(db)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if _, err := io.Copy(out, zr); err != nil {
		t.Fatal(err)
	}
}

func chunkVecLayout(t *testing.T, db string) store.VecLayout {
	t.Helper()
	ro, err := store.OpenReadOnly(db)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	l, err := store.ChunkVecLayout(context.Background(), ro.DB())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// The hook leaves the conversion of an earlier version's vec0 table to the
// detached embed it starts (hooks have a time limit); embed converts it.
func TestCLIHookDefersVec0ConversionToEmbed(t *testing.T) {
	root, db := seedRoot(t)
	installLegacyArchive(t, db)
	cfg := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(cfg, []byte(`{"embed":{"dims":4}}`), 0o600)
	t.Setenv("SESSION_INDEX_CONFIG", cfg)
	p := filepath.Join(root, "proj", tsid+".jsonl")
	called := 0
	old := spawnEmbed
	spawnEmbed = func(*store.Store) error { called++; return nil }
	defer func() { spawnEmbed = old }()
	stdin = strings.NewReader(fmt.Sprintf(`{"session_id":"%s","transcript_path":%q}`, tsid, p))
	defer func() { stdin = os.Stdin }()
	if code, _, e := runCLI(t, "ingest", "--stdin-hook", "--embed"); code != 0 || called != 1 {
		t.Fatalf("%d %s (spawned %d)", code, e, called)
	}
	deferVecConvert = false
	if l := chunkVecLayout(t, db); l != store.VecLegacy {
		t.Fatalf("layout %v after the hook", l)
	}
	runCLI(t, "embed") // the embedder is down; the open converts all the same
	if l := chunkVecLayout(t, db); l != store.VecTable {
		t.Fatalf("layout %v after embed", l)
	}
}

// rebuild-derived replaces a vec0 table that could not be converted.
func TestCLIRebuildDerivedResetsUnconvertibleVec0(t *testing.T) {
	_, db := seedRoot(t)
	installLegacyArchive(t, db)
	cfg := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(cfg, []byte(`{"embed":{"dims":4}}`), 0o600)
	t.Setenv("SESSION_INDEX_CONFIG", cfg)
	st, err := store.OpenWith(db, store.Opts{DeferVecConvert: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE chunk_vec_rowids SET chunk_offset = 6 WHERE rowid = 8`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if code, _, e := runCLI(t, "rebuild-derived"); code != 0 {
		t.Fatalf("rebuild-derived %d %s", code, e)
	}
	if l := chunkVecLayout(t, db); l != store.VecTable {
		t.Fatalf("layout %v after rebuild-derived", l)
	}
}

// A hook on a not yet converted vec0 archive must still archive a rewritten
// transcript: superseding its old chunks deletes their vectors, which on the
// vec0 table goes to its rowids shadow table. The conversion copies only rows
// listed there, so the deleted vectors do not come back.
func TestCLIHookRewritesTranscriptOnUnconvertedVec0(t *testing.T) {
	root, db := seedRoot(t)
	installLegacyArchive(t, db)
	cfg := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(cfg, []byte(`{"embed":{"dims":4}}`), 0o600)
	t.Setenv("SESSION_INDEX_CONFIG", cfg)
	p := filepath.Join(root, "proj", tsid+".jsonl")
	old := spawnEmbed
	spawnEmbed = func(*store.Store) error { return nil }
	defer func() { spawnEmbed = old; deferVecConvert = false; stdin = os.Stdin }()
	hook := func() {
		t.Helper()
		stdin = strings.NewReader(fmt.Sprintf(`{"session_id":"%s","transcript_path":%q,"hook_event_name":"Stop"}`, tsid, p))
		if code, _, e := runCLI(t, "ingest", "--stdin-hook", "--embed"); code != 0 || strings.Contains(e, "session-index: ingest") {
			t.Fatalf("hook: %d %s", code, e)
		}
	}
	hook()
	ro, err := store.OpenReadOnly(db)
	if err != nil {
		t.Fatal(err)
	}
	var chunkIDs []int64
	rows, _ := ro.DB().Query(`SELECT id FROM chunks ORDER BY id`)
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		chunkIDs = append(chunkIDs, id)
	}
	rows.Close()
	ro.Close()
	if len(chunkIDs) == 0 {
		t.Fatal("the first hook archived no chunks")
	}
	// rewrite the transcript: the stored prefix no longer matches
	l := fmt.Sprintf(`{"type":"user","uuid":"u9","sessionId":"%s","timestamp":"2026-01-02T00:00:01Z","cwd":"/w","message":{"role":"user","content":"An entirely rewritten transcript about the okapi reintroduction plan"}}`, tsid)
	if err := os.WriteFile(p, []byte(l+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hook()
	deferVecConvert = false
	if l := chunkVecLayout(t, db); l != store.VecLegacy {
		t.Fatalf("layout %v after the hooks", l)
	}
	ftsMarked := func() bool {
		t.Helper()
		ro, err := store.OpenReadOnly(db)
		if err != nil {
			t.Fatal(err)
		}
		defer ro.Close()
		var n int
		ro.DB().QueryRow(`SELECT count(*) FROM meta WHERE key=?`, store.FTSRebuiltKey).Scan(&n)
		return n == 1
	}
	if ftsMarked() {
		t.Fatal("a hook ran the one-time FTS rebuild")
	}
	code, out, e := runCLI(t, "search", "okapi", "--mode", "fts", "--json")
	if code != 0 || !strings.Contains(out, tsid) {
		t.Fatalf("the rewritten transcript is not archived: %d %s %s", code, out, e)
	}
	runCLI(t, "embed") // converts; the embedder is down
	if l := chunkVecLayout(t, db); l != store.VecTable {
		t.Fatalf("layout %v after embed", l)
	}
	if !ftsMarked() {
		t.Fatal("embed did not run the one-time FTS rebuild")
	}
	ro, err = store.OpenReadOnly(db)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	for _, id := range chunkIDs {
		var n int
		ro.DB().QueryRow(`SELECT count(*) FROM chunk_vec WHERE id=?`, id).Scan(&n)
		if n != 0 {
			t.Fatalf("vector %d of a superseded chunk came back after the conversion", id)
		}
	}
	var total int
	ro.DB().QueryRow(`SELECT count(*) FROM chunk_vec`).Scan(&total)
	if total != 963-len(chunkIDs) {
		t.Fatalf("%d vectors after the conversion, want %d", total, 963-len(chunkIDs))
	}
}
