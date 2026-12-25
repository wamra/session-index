package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/matrixtest"
	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/zst"
)

// assetCase is one kind of non-transcript file of profile "p1": where it
// sits, and what the archive must record for it (see paths.ClassifyAsset,
// ClassifyFileHistory and ClassifyProfileDir).
type assetCase struct {
	path    string
	kind    string // assets.kind
	session string // assets.session_id, "<nil>" for a file of no session
	text    bool   // indexed in asset_fts (.txt, .md, .json, .js)
	// chunk and docSession are the "kind|session_id|title" of the chunked
	// documents: memory files and plans get a session row and chunks.
	chunkKind, docSession, docProject, docTitle string
	binary                                      bool // a tool result that is not text is recorded as skipped (binary
	// archive hands the file to the entry point that sweeps its folder.
	archive func(ctx context.Context, st *store.Store) (AssetResult, error)
}

func givenAssetCase(name, profDir, root string) assetCase {
	inRoot := func(rel ...string) (string, func(context.Context, *store.Store) (AssetResult, error)) {
		p := filepath.Join(append([]string{root}, rel...)...)
		return p, func(ctx context.Context, st *store.Store) (AssetResult, error) { return Asset(ctx, st, root, p, "p1") }
	}
	inDir := func(kind string, rel ...string) (string, func(context.Context, *store.Store) (AssetResult, error)) {
		dir := filepath.Join(profDir, kind)
		p := filepath.Join(append([]string{dir}, rel...)...)
		return p, func(ctx context.Context, st *store.Store) (AssetResult, error) {
			return ProfileDirAsset(ctx, st, dir, kind, p, "p1")
		}
	}
	var a assetCase
	switch name {
	case "memory":
		a = assetCase{kind: paths.AssetMemory, session: "memory:proj", text: true, chunkKind: "memory", docSession: "memory:proj", docProject: "proj", docTitle: "memory"}
		a.path, a.archive = inRoot("proj", "memory", "notes.md")
	case "plan":
		a = assetCase{kind: paths.AssetPlans, session: "plans:p1", text: true, chunkKind: "plan", docSession: "plans:p1/plan.md", docProject: "<nil>", docTitle: "plan.md"}
		a.path, a.archive = inDir(paths.AssetPlans, "plan.md")
	case "tool-result-text":
		a = assetCase{kind: paths.AssetToolResult, session: sid, text: true}
		a.path, a.archive = inRoot("proj", sid, "tool-results", "out.txt")
	case "tool-result-binary":
		a = assetCase{kind: paths.AssetToolResult, session: sid, binary: true}
		a.path, a.archive = inRoot("proj", sid, "tool-results", "shot.png")
	case "paste-cache":
		a = assetCase{kind: paths.AssetPasteCache, session: "paste-cache:p1", text: true}
		a.path, a.archive = inDir(paths.AssetPasteCache, "abc.txt")
	case "task":
		a = assetCase{kind: paths.AssetTasks, session: sid, text: true}
		a.path, a.archive = inDir(paths.AssetTasks, sid, "1.json")
	case "upload":
		a = assetCase{kind: paths.AssetUploads, session: sid}
		a.path, a.archive = inDir(paths.AssetUploads, sid, "photo.bin")
	case "file-history":
		dir := filepath.Join(profDir, paths.AssetFileHistory)
		p := filepath.Join(dir, sid, "abc@v1")
		a = assetCase{kind: paths.AssetFileHistory, session: sid, path: p}
		a.archive = func(ctx context.Context, st *store.Store) (AssetResult, error) {
			return FileHistory(ctx, st, dir, p, "p1")
		}
	case "other":
		a = assetCase{kind: paths.AssetOther, session: "<nil>", text: true}
		a.path, a.archive = inRoot("proj", "bridge.json")
	default:
		panic("no asset case " + name)
	}
	return a
}

// thenAssetHolds fails unless the archive holds exactly one asset, a's, with
// content as its bytes and everything derived from that content.
func thenAssetHolds(t *testing.T, st *store.Store, a assetCase, content string, mtime time.Time) {
	t.Helper()
	h := sha256.Sum256([]byte(content))
	thenRows(t, st, []string{fmt.Sprintf("%s|%s|%s|p1|%d|%d|%s", a.path, a.kind, a.session, len(content), mtime.UnixNano(), hex.EncodeToString(h[:]))},
		`SELECT path, kind, session_id, profile, size, mtime, sha256 FROM assets`)
	var raw []byte
	if err := st.DB().QueryRow(`SELECT raw FROM assets`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if got, err := zst.Decompress(raw); err != nil || string(got) != content {
		t.Fatalf("archived bytes %q (%v), want %q", got, err, content)
	}
	fts := 0
	if a.text {
		fts = 1
	}
	thenCount(t, st, fts, `SELECT count(*) FROM asset_fts`)
	var chunks, sessions, parked []string
	if a.chunkKind != "" {
		name := filepath.Base(a.path)
		chunks = []string{a.chunkKind + "|" + a.docSession + "|" + name + "\n" + content}
		sessions = []string{a.docSession + "|" + a.chunkKind + "|" + a.docProject + "|" + a.docTitle}
	}
	if a.binary {
		parked = []string{"skipped|binary||"}
	}
	thenRows(t, st, chunks, `SELECT kind, session_id, text FROM chunks`)
	thenCount(t, st, len(chunks), `SELECT count(*) FROM chunk_fts`)
	thenRows(t, st, sessions, `SELECT session_id, kind, project, title FROM sessions`)
	thenRows(t, st, parked, `SELECT status, fail_reason, COALESCE(model,''), text FROM summaries`)
}

const (
	assetV1 = "The first version of the file, long enough to be indexed as a chunk."
	assetV2 = "A second, edited version of the same file, with other words in it."
)

// A sweep archives the latest version of every non-transcript file of a
// profile. What is stored depends on the kind of file; whether the sweep
// stores it again depends on what changed since the last one. Full: 36
// combinations; the kind decides the derived rows that a change must replace.
func TestAssetSweepMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("every combination opens an archive of its own: several seconds on a busy machine")
	}
	m := matrixtest.Matrix{
		Name: "asset-sweep",
		Dims: []matrixtest.Dim{
			{Name: "kind", Levels: []string{"memory", "plan", "tool-result-text", "tool-result-binary", "paste-cache", "task", "upload", "file-history", "other"}},
			{Name: "since-last-sweep", Levels: []string{"new", "unchanged", "touched", "edited"}},
		},
		Strategy: matrixtest.Full,
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		st, _ := setup(t)
		profDir, root := givenProfileTree(t)
		a := givenAssetCase(c.Get("kind"), profDir, root)
		mt := time.Unix(1700000000, 0)
		writeMode(t, a.path, assetV1, 0o600, mt)
		sum := whenSwept(t, st, root, "p1")
		if want := (Summary{Assets: 1, AssetsArchived: 1}); sum != want {
			t.Fatalf("first sweep %+v, want %+v", sum, want)
		}
		content, mtime, archived := assetV1, mt, 1
		switch c.Get("since-last-sweep") {
		case "new":
		case "unchanged":
			sum, archived = whenSwept(t, st, root, "p1"), 0
		case "touched": // same bytes, later mtime: only the metadata is updated
			mtime = mt.Add(time.Hour)
			writeMode(t, a.path, assetV1, 0o600, mtime)
			sum, archived = whenSwept(t, st, root, "p1"), 0
		case "edited":
			content, mtime = assetV2, mt.Add(time.Hour)
			writeMode(t, a.path, assetV2, 0o600, mtime)
			sum = whenSwept(t, st, root, "p1")
		}
		if want := (Summary{Assets: 1, AssetsArchived: archived}); sum != want {
			t.Fatalf("sweep %+v, want %+v", sum, want)
		}
		thenAssetHolds(t, st, a, content, mtime)
	})
}

// givenRetryDue moves the retry time of the asset at path into the past.
func givenRetryDue(t *testing.T, st *store.Store, path string) {
	t.Helper()
	r, err := st.DB().Exec(`UPDATE assets SET next_retry_at=? WHERE path=?`, time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), path)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := r.RowsAffected(); n != 1 {
		t.Fatalf("no asset row for %s", path)
	}
}

// An asset that cannot be archived now is recorded as failed, with the
// reason and a retry time, and is left alone until then; the first attempt
// after that archives it and clears the failure. A fault on a write the kind
// of file does not need must not fail it. Full: 25 combinations; which
// writes an asset needs depends on its kind.
func TestAssetFaultMatrix(t *testing.T) {
	// The writes beyond the asset row itself: memory files and plans get an
	// anchor record, a session row and chunks; a tool result that is not
	// text gets a summaries row that parks it.
	needs := map[string][]string{
		"memory":             {"insert:records", "insert:sessions", "insert:chunks"},
		"plan":               {"insert:records", "insert:sessions", "insert:chunks"},
		"tool-result-binary": {"insert:summaries"},
	}
	m := matrixtest.Matrix{
		Name: "asset-fault",
		Dims: []matrixtest.Dim{
			{Name: "kind", Levels: []string{"memory", "plan", "tool-result-binary", "tool-result-text", "other"}},
			{Name: "fault", Levels: []string{"file-gone", "insert:records", "insert:sessions", "insert:chunks", "insert:summaries"}},
		},
		Strategy: matrixtest.Full,
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		ctx := context.Background()
		st, _ := setup(t)
		profDir, root := givenProfileTree(t)
		a := givenAssetCase(c.Get("kind"), profDir, root)
		fault := c.Get("fault")
		mt := time.Unix(1700000000, 0)
		mustFail := fault == "file-gone"
		for _, n := range needs[c.Get("kind")] {
			mustFail = mustFail || n == fault
		}
		lift := func() { writeMode(t, a.path, assetV1, 0o600, mt) }
		if event, table, ok := strings.Cut(fault, ":"); ok {
			lift()
			lift = givenFailingWrite(t, st, strings.ToUpper(event), table)
		}

		res, err := a.archive(ctx, st)
		if !mustFail {
			if err != nil || res != (AssetResult{Archived: true}) {
				t.Fatalf("%+v %v, want the asset archived", res, err)
			}
			thenAssetHolds(t, st, a, assetV1, mt)
			return
		}
		if err == nil || res != (AssetResult{Failed: true}) {
			t.Fatalf("%+v %v, want a failure", res, err)
		}
		wantReason := "injected fault on " + strings.TrimPrefix(fault, "insert:")
		if fault == "file-gone" {
			wantReason = "<path>" // the path is not repeated in the stored reason
			if !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("error %v, want file-not-found", err)
			}
		}
		// The failure is on the asset's row, which has no content yet.
		var reason, retry string
		if err := st.DB().QueryRow(`SELECT fail_reason, next_retry_at FROM assets WHERE path=? AND raw IS NULL AND kind=? AND failed_at IS NOT NULL`,
			a.path, a.kind).Scan(&reason, &retry); err != nil {
			t.Fatalf("no failure row: %v", err)
		}
		if at, perr := time.Parse(time.RFC3339, retry); perr != nil || !at.After(time.Now()) || !strings.Contains(reason, wantReason) || strings.Contains(reason, a.path) {
			t.Fatalf("reason %q retry %q", reason, retry)
		}
		thenRows(t, st, []string{"1"}, `SELECT value FROM meta WHERE key=?`, assetFailKey(a.path))
		thenCount(t, st, 0, `SELECT count(*) FROM chunks`)
		thenCount(t, st, 0, `SELECT count(*) FROM summaries`)

		// Until the retry time the asset is not tried again, even when the
		// cause is gone.
		lift()
		if res, err := a.archive(ctx, st); err != nil || res != (AssetResult{Failed: true}) {
			t.Fatalf("in backoff: %+v %v", res, err)
		}
		givenRetryDue(t, st, a.path)
		if res, err := a.archive(ctx, st); err != nil || res != (AssetResult{Archived: true}) {
			t.Fatalf("after the retry time: %+v %v", res, err)
		}
		thenAssetHolds(t, st, a, assetV1, mt)
		thenCount(t, st, 0, `SELECT count(*) FROM assets WHERE failed_at IS NOT NULL OR fail_reason IS NOT NULL OR next_retry_at IS NOT NULL`)
		thenCount(t, st, 0, `SELECT count(*) FROM meta WHERE key=?`, assetFailKey(a.path))
	})
}

// The wait before an asset is retried doubles with every failure in a row
// and never exceeds an hour; a long reason is cut to 200 bytes.
func TestAssetFailureBackoffGrows(t *testing.T) {
	// backoffBase is a package variable: this test must not call t.Parallel.
	old := backoffBase
	t.Cleanup(func() { backoffBase = old })
	backoffBase = 30 * time.Second
	st, _ := setup(t)
	_, root := givenProfileTree(t)
	a := givenAssetCase("other", "", root)
	ctx := context.Background()
	for i, want := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute,
		16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour} {
		if i > 0 {
			givenRetryDue(t, st, a.path)
		}
		lo := time.Now().Add(want).Truncate(time.Second)
		if res, err := a.archive(ctx, st); err == nil || !res.Failed {
			t.Fatalf("attempt %d: %+v %v", i+1, res, err)
		}
		hi := time.Now().Add(want)
		var retry string
		if err := st.DB().QueryRow(`SELECT next_retry_at FROM assets WHERE path=?`, a.path).Scan(&retry); err != nil {
			t.Fatal(err)
		}
		at, err := time.Parse(time.RFC3339, retry)
		if err != nil || at.Before(lo) || at.After(hi) {
			t.Fatalf("failure %d: retry at %s, want %v after the attempt (between %s and %s)", i+1, retry, want, lo, hi)
		}
	}

	if err := os.MkdirAll(filepath.Dir(a.path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a.path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("the archive is damaged ", 20)
	if _, err := st.DB().Exec(`CREATE TRIGGER long_reason BEFORE UPDATE OF raw ON assets BEGIN SELECT RAISE(ABORT, '` + long + `'); END`); err != nil {
		t.Fatal(err)
	}
	givenRetryDue(t, st, a.path)
	if res, err := a.archive(ctx, st); err == nil || !res.Failed {
		t.Fatalf("%+v %v", res, err)
	}
	var reason string
	if err := st.DB().QueryRow(`SELECT fail_reason FROM assets WHERE path=?`, a.path).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if len(reason) != 200 || !strings.Contains(reason, "the archive is damaged") {
		t.Fatalf("reason of %d bytes: %q", len(reason), reason)
	}
}
