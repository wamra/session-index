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
