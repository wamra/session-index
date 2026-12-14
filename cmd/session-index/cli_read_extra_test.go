package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/store"
)

// Without a peer list the usage report adds every archive found next to the
// own profile folder. A peer without the usage table (an archive from before
// usage tracking) is skipped with a note that says what to run there.
func TestCLIUsageDiscoversPeerProfiles(t *testing.T) {
	profiles := fakeProfiles(t)
	ownDB, ownRoot := dbPath(), defaultRoot()
	sweepProfile := func(name, sid, msg, model string) string {
		t.Helper()
		root := filepath.Join(profiles, name, "projects")
		db := filepath.Join(profiles, name, paths.ArchiveRel)
		givenTranscript(t, root, "usage", sid, requestLine(sid, "r1", msg, model, "2026-01-05T10:00:00Z", 1_000_000, 1_000_000))
		t.Setenv("SESSION_INDEX_DB", db)
		t.Setenv("SESSION_INDEX_ROOT", root)
		t.Setenv("SESSION_INDEX_PROFILE", name)
		thenExit(t, whenRun(t, "sweep"), 0)
		return db
	}
	sweepProfile("laptop", "aaaaaaaa-0000-0000-0000-000000000001", "msg_laptop", "claude-haiku-4-5")
	oldDB := sweepProfile("default", "aaaaaaaa-0000-0000-0000-000000000002", "msg_default", "claude-haiku-4-5")
	st, err := store.Open(oldDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE usage`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	givenTranscript(t, ownRoot, "usage", "aaaaaaaa-0000-0000-0000-000000000003", requestLine("aaaaaaaa-0000-0000-0000-000000000003", "r1", "msg_desktop", "claude-opus-5-5", "2026-01-05T10:00:00Z", 1_000_000, 1_000_000))
	t.Setenv("SESSION_INDEX_DB", ownDB)
	t.Setenv("SESSION_INDEX_ROOT", ownRoot)
	t.Setenv("SESSION_INDEX_PROFILE", "")
	thenExit(t, whenRun(t, "sweep"), 0)

	r := whenRun(t, "usage", "--json", "--by", "profile")
	thenExit(t, r, 0)
	var got struct {
		Groups []struct {
			Key  string
			Cost float64 `json:"cost_usd"`
		}
		Archives []string
	}
	decodeJSON(t, r.out, &got)
	// Opus 5.5 on the desktop: $4 + $20; Haiku 4.5 on the laptop: $1 + $5.
	if len(got.Groups) != 2 || got.Groups[0].Key != "desktop" || got.Groups[0].Cost != 24 || got.Groups[1].Key != "laptop" || got.Groups[1].Cost != 6 {
		t.Fatalf("want desktop $24 and laptop $6:\n%s", r.out)
	}
	if strings.Join(got.Archives, ",") != "desktop,laptop" {
		t.Fatalf("archives read: %v", got.Archives)
	}
	thenStderrHas(t, r, "usage: skipping peer default (", `it may predate usage tracking: run "session-index usage backfill" on that machine`)
}

// A config path that cannot be read or written is reported by config set and
// config init, and nothing is created.
func TestCLIConfigOnAPathThatCannotBeUsed(t *testing.T) {
	setHome(t, t.TempDir())
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Below a regular file: no folder can be made there.
	t.Setenv("SESSION_INDEX_CONFIG", filepath.Join(blocker, "sub", "config.json"))
	r := whenRun(t, "config", "init")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "config init: ")
	r = whenRun(t, "config", "set", "paths.profile=desk")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "config set: ")

	// A folder where the file should be.
	dir := filepath.Join(t.TempDir(), "config.json")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SESSION_INDEX_CONFIG", dir)
	r = whenRun(t, "config", "init", "--force")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "config init: ")
	r = whenRun(t, "config", "set", "paths.profile=desk")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "config set: ")
	if left, _ := filepath.Glob(dir + ".tmp-*"); len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}
	if b, _ := os.ReadFile(blocker); string(b) != "x" {
		t.Fatalf("the blocking file changed: %q", b)
	}
}

// drainReport: an unreachable embedder is exit 0 for a hook (not strict) and
// exit 1 for a command (strict); a run that was told to stop says so and
// exits 0.
func TestDrainReportExitCodes(t *testing.T) {
	givenWorkArchive(t)
	st, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, tc := range []struct {
		strict bool
		code   int
	}{{false, 0}, {true, 1}} {
		var out, errw bytes.Buffer
		if code := drainReport(context.Background(), st, 8, tc.strict, &out, &errw); code != tc.code {
			t.Errorf("strict=%v: exit %d, want %d (%s)", tc.strict, code, tc.code, errw.String())
		}
		if out.Len() != 0 || !strings.Contains(errw.String(), "warning: ollama unreachable at http://127.0.0.1:1; embedded 0 chunks, rest stay pending") {
			t.Errorf("strict=%v: stdout %q stderr %q", tc.strict, out.String(), errw.String())
		}
	}

	t.Setenv("SESSION_INDEX_OLLAMA", fakeOllama(t).URL)
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errw bytes.Buffer
	if code := drainReport(stopped, st, 8, true, &out, &errw); code != 0 || out.String() != "embedded 0 chunks (stopped early)\n" {
		t.Fatalf("a stopped run: exit %d, stdout %q, stderr %q", code, out.String(), errw.String())
	}

	// A config that does not validate is reported, not ignored.
	givenConfig(t, `{"embed": {"provider": "no-such-provider"}}`)
	out.Reset()
	errw.Reset()
	if code := drainReport(context.Background(), st, 8, true, &out, &errw); code != 1 || !strings.Contains(errw.String(), "embed: config "+configPath()) {
		t.Fatalf("invalid config: exit %d, stderr %q", code, errw.String())
	}
}

// An archive file that holds no table yet (its first writer has only just
// created it) is no archive to a reader.
func TestCLIReadOfAnArchiveBeingCreated(t *testing.T) {
	_, db := givenArchive(t, archiveAbsent)
	if err := os.MkdirAll(filepath.Dir(db), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := readRetryWindow
	readRetryWindow = 0
	t.Cleanup(func() { readRetryWindow = old })
	for _, args := range [][]string{{"stats"}, {"show", tsid}, {"usage", "--own"}} {
		r := whenRun(t, args...)
		thenExit(t, r, 1)
		thenStderrHas(t, r, "no archive at "+db+" yet; the first ingest creates it")
	}
	if fi, err := os.Stat(db); err != nil || fi.Size() != 0 {
		t.Fatalf("the read wrote to the file: %v %v", fi, err)
	}
}
