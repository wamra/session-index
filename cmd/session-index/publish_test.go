package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/keys"
)

// publishSetup gives an archive with one session, a config with a replica
// folder, a key directory and cheap key stretching.
func publishSetup(t *testing.T) (pub, cfgPath string) {
	t.Helper()
	seedRoot(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(t.TempDir(), "keys"))
	old := kdfParams
	kdfParams = keys.Params{Time: 1, MemoryKiB: 8, Threads: 1}
	t.Cleanup(func() { kdfParams = old })
	pub = filepath.Join(t.TempDir(), "synced", "session-index", "workstation")
	cfgPath = filepath.Join(t.TempDir(), "config.json")
	writeCfgFile(t, cfgPath, `{"paths": {"publish": "`+filepath.ToSlash(pub)+`"}}`)
	t.Setenv("SESSION_INDEX_CONFIG", cfgPath)
	return pub, cfgPath
}

func writeCfgFile(t *testing.T, p, js string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
}

func withStdin(t *testing.T, s string) {
	t.Helper()
	old := stdin
	stdin = strings.NewReader(s)
	t.Cleanup(func() { stdin = old })
}

func TestPublishInitPublishAndReadAsPeer(t *testing.T) {
	pub, _ := publishSetup(t)

	if code, _, e := runCLI(t, "publish"); code != 1 || !strings.Contains(e, "publish init") {
		t.Fatalf("publish before init: %d %q", code, e)
	}
	withStdin(t, "correct horse battery\n")
	if code, out, e := runCLI(t, "publish", "init"); code != 0 || !strings.Contains(out, "ready") {
		t.Fatalf("init: %d %q %q", code, out, e)
	}
	for i := 0; i < 3; i++ {
		if code, out, e := runCLI(t, "publish"); code != 0 || !strings.Contains(out, "archive.db") {
			t.Fatalf("publish %d: %d %q %q", i, code, out, e)
		}
	}
	for _, f := range []string{"archive.db", "archive.key", "manifest.json"} {
		if _, err := os.Stat(filepath.Join(pub, f)); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
	}
	for _, f := range []string{"archive.prev.db", "archive.next.db", "archive.db-wal", "archive.db-journal"} {
		if _, err := os.Stat(filepath.Join(pub, f)); err == nil {
			t.Fatalf("%s must not exist", f)
		}
	}
	var m manifest
	b, _ := os.ReadFile(filepath.Join(pub, "manifest.json"))
	if err := json.Unmarshal(b, &m); err != nil || m.Machine != "default" || m.Size == 0 || len(m.SHA256) != 64 || m.Tables["sessions"] != 1 {
		t.Fatalf("manifest %v %+v", err, m)
	}
	if st := readPublishState(); st.LastPublish.IsZero() || st.LastError != "" {
		t.Fatalf("state %+v", st)
	}
	if code, out, _ := runCLI(t, "publish", "status"); code != 0 || !strings.Contains(out, "publish: last") {
		t.Fatalf("status: %q", out)
	}

	// Another machine reads the replica: no own archive (a read never creates one), the replica as its only peer.
	replica := filepath.Join(pub, "archive.db")
	t.Setenv("SESSION_INDEX_DB", filepath.Join(t.TempDir(), "other", "archive.db"))
	t.Setenv("SESSION_INDEX_ROOT", t.TempDir())
	t.Setenv("SESSION_INDEX_PEERS", replica)
	code, out, e := runCLI(t, "search", "zebrafish", "--mode", "fts", "--json")
	if code != 0 || !strings.Contains(out, tsid) {
		t.Fatalf("search the replica: %d %q %q", code, out, e)
	}
	if _, err := os.Stat(filepath.Dir(os.Getenv("SESSION_INDEX_DB"))); err == nil {
		t.Fatal("searching only a peer created the own archive directory")
	}

	// A replica that does not match its manifest (still syncing) is skipped and said so.
	f, _ := os.OpenFile(replica, os.O_APPEND|os.O_WRONLY, 0o600)
	f.Write([]byte("x"))
	f.Close()
	code, out, e = runCLI(t, "search", "zebrafish", "--mode", "fts", "--json")
	if code != 1 || strings.Contains(out, tsid) || !strings.Contains(e, "still syncing") || !strings.Contains(e, "no archive") {
		t.Fatalf("a mismatched replica must be skipped: %d %q %q", code, out, e)
	}
}

// The replica is the off-machine copy of the transcripts: it restores a session.
func TestPublishedReplicaRestoresASession(t *testing.T) {
	pub, _ := publishSetup(t)
	withStdin(t, "correct horse battery\n")
	if code, _, e := runCLI(t, "publish", "init"); code != 0 {
		t.Fatalf("init %s", e)
	}
	if code, _, e := runCLI(t, "publish"); code != 0 {
		t.Fatalf("publish %s", e)
	}
	// Copy the replica and its key out, as a restore would, and use it as the archive.
	restored := filepath.Join(t.TempDir(), "restore")
	os.MkdirAll(restored, 0o700)
	for _, f := range []string{"archive.db", "archive.key"} {
		b, err := os.ReadFile(filepath.Join(pub, f))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(restored, f), b, 0o600)
	}
	t.Setenv("SESSION_INDEX_DB", filepath.Join(restored, "archive.db"))
	dir := t.TempDir()
	if code, out, e := runCLI(t, "restore", tsid, "--to", dir); code != 0 {
		t.Fatalf("restore: %d %q %q", code, out, e)
	}
	var found bool
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && strings.HasSuffix(p, tsid+".jsonl") {
			b, _ := os.ReadFile(p)
			found = bytes.Contains(b, []byte("zebrafish"))
		}
		return nil
	})
	if !found {
		t.Fatal("the restored transcript is missing or empty")
	}
}

func TestPublishDue(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	idle, maxAge := 30*time.Minute, 24*time.Hour
	for _, c := range []struct {
		name     string
		activity time.Duration // before now
		publish  time.Duration // before now; 0 = never
		want     bool
	}{
		{"busy, never published", 5 * time.Minute, 0, false},
		{"idle, never published", 31 * time.Minute, 0, true},
		{"busy, published an hour ago", 1 * time.Minute, time.Hour, false},
		{"busy, published 25 hours ago", 1 * time.Minute, 25 * time.Hour, true},
		{"idle after a recent publish", 40 * time.Minute, time.Hour, true},
	} {
		s := publishState{LastActivity: t0.Add(-c.activity)}
		if c.publish != 0 {
			s.LastPublish = t0.Add(-c.publish)
		}
		if got, _ := publishDue(s, t0, idle, maxAge); got != c.want {
			t.Errorf("%s: due=%v, want %v", c.name, got, c.want)
		}
	}
}

// The waiter sleeps while activity continues and publishes once idle.
func TestPublishWaiterDebounces(t *testing.T) {
	_, cfgPath := publishSetup(t)
	writeCfgFile(t, cfgPath, `{"paths": {"publish": "`+filepath.ToSlash(filepath.Join(t.TempDir(), "pub"))+`"}, "publish": {"enabled": true, "idle_minutes": 30}}`)
	withStdin(t, "correct horse battery\n")
	if code, _, e := runCLI(t, "publish", "init"); code != 0 {
		t.Fatalf("init %s", e)
	}
	clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	oldNow, oldSleep, oldSpawn := nowFn, sleepFn, spawnWaiter
	t.Cleanup(func() { nowFn, sleepFn, spawnWaiter = oldNow, oldSleep, oldSpawn })
	nowFn = func() time.Time { return clock }
	var sleeps []time.Duration
	activityAt := 0 // a hook fires during the first sleep
	sleepFn = func(d time.Duration) {
		sleeps = append(sleeps, d)
		clock = clock.Add(d)
		if activityAt == 0 {
			activityAt++
			updatePublishState(func(s *publishState) { s.LastActivity = clock })
		}
	}
	spawned := 0
	spawnWaiter = func() error { spawned++; return nil }

	// A hook records activity and starts a waiter.
	publishAfterHook(io.Discard)
	if spawned != 1 {
		t.Fatalf("the hook started %d waiters, want 1", spawned)
	}
	if code, out, e := runCLI(t, "publish", "--wait"); code != 0 || !strings.Contains(out, "no activity for 30m0s") {
		t.Fatalf("waiter: %d %q %q", code, out, e)
	}
	if len(sleeps) != 2 || sleeps[0] < 30*time.Minute || sleeps[1] < 30*time.Minute {
		t.Fatalf("sleeps %v: want two waits of about 30 minutes (activity during the first)", sleeps)
	}
	st := readPublishState()
	if !st.LastPublish.Equal(clock) {
		t.Fatalf("published at %v, clock %v", st.LastPublish, clock)
	}
	// Nothing new since: a second waiter exits without publishing.
	sleeps = nil
	if code, out, _ := runCLI(t, "publish", "--wait"); code != 0 || out != "" || len(sleeps) != 0 {
		t.Fatalf("idle waiter: %d %q %v", code, out, sleeps)
	}
}

// paths.profile names this machine when ~/.claude is a plain folder.
func TestProfileSettingWinsOverAPlainClaudeFolder(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	os.MkdirAll(filepath.Join(home, ".claude"), 0o700)
	t.Setenv("SESSION_INDEX_CONFIG", filepath.Join(t.TempDir(), "none.json"))
	if name, _ := ownProfile(); name != "default" {
		t.Fatalf("without the setting: %q", name)
	}
	t.Setenv("SESSION_INDEX_PROFILE", "workstation")
	if name, pdir := ownProfile(); name != "workstation" || pdir != "" {
		t.Fatalf("with the setting: %q %q", name, pdir)
	}
}

// A session in both this archive and a peer replica is one hit, not two.
func TestSearchShowsASessionInTwoArchivesOnce(t *testing.T) {
	pub, _ := publishSetup(t)
	withStdin(t, "correct horse battery\n")
	if code, _, e := runCLI(t, "publish", "init"); code != 0 {
		t.Fatalf("init %s", e)
	}
	if code, _, e := runCLI(t, "publish"); code != 0 {
		t.Fatalf("publish %s", e)
	}
	t.Setenv("SESSION_INDEX_PEERS", filepath.Join(pub, "archive.db"))
	code, out, e := runCLI(t, "search", "zebrafish", "--mode", "fts", "--json")
	if code != 0 || strings.Count(out, `"session_id": "`+tsid+`"`) != 1 {
		t.Fatalf("want one hit for the session: %d %q %q", code, out, e)
	}
}
