package main

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func backupNames(t *testing.T, pub string) []string {
	t.Helper()
	es, err := os.ReadDir(filepath.Join(pub, backupsDir))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func publishAt(t *testing.T, day string) {
	t.Helper()
	ts, err := time.Parse("2006-01-02 15:04", day)
	if err != nil {
		t.Fatal(err)
	}
	old := nowFn
	nowFn = func() time.Time { return ts }
	defer func() { nowFn = old }()
	if code, out, e := runCLI(t, "publish"); code != 0 {
		t.Fatalf("publish at %s: %d %q %q", day, code, out, e)
	}
}

// With no retention set, publishing keeps one copy, as before.
func TestPublishKeepsNoBackupsByDefault(t *testing.T) {
	pub, _ := publishSetup(t)
	withStdin(t, "correct horse battery\n")
	if code, _, e := runCLI(t, "publish", "init"); code != 0 {
		t.Fatalf("init %s", e)
	}
	publishAt(t, "2026-03-01 10:00")
	publishAt(t, "2026-03-02 10:00")
	if n := backupNames(t, pub); len(n) != 0 {
		t.Fatalf("backups without retention: %v", n)
	}
	if _, err := os.Stat(filepath.Join(pub, backupsDir)); err == nil {
		t.Fatal("the backups folder must not be created without retention")
	}
}

func TestPublishKeepsDailyAndWeeklyBackups(t *testing.T) {
	pub, cfgPath := publishSetup(t)
	writeCfgFile(t, cfgPath, `{"paths": {"publish": "`+filepath.ToSlash(pub)+`"}, "publish": {"keep_daily": 2, "keep_weekly": 2}}`)
	withStdin(t, "correct horse battery\n")
	if code, _, e := runCLI(t, "publish", "init"); code != 0 {
		t.Fatalf("init %s", e)
	}

	// The first publish has nothing earlier to keep.
	publishAt(t, "2026-03-02 09:00") // Monday, ISO week 10
	if n := backupNames(t, pub); len(n) != 0 {
		t.Fatalf("after the first publish: %v", n)
	}
	// Two more on the same day: the day keeps one copy, the latest replaced one.
	publishAt(t, "2026-03-02 12:00")
	firstKept, _ := os.ReadFile(filepath.Join(pub, backupsDir, "archive-20260302.json"))
	publishAt(t, "2026-03-02 18:00")
	want := []string{"archive-20260302.db", "archive-20260302.json", "archive.key"}
	if n := backupNames(t, pub); strings.Join(n, ",") != strings.Join(want, ",") {
		t.Fatalf("same day: %v", n)
	}
	secondKept, _ := os.ReadFile(filepath.Join(pub, backupsDir, "archive-20260302.json"))
	if bytes.Equal(firstKept, secondKept) || !strings.Contains(string(secondKept), "2026-03-02T12:00:00Z") {
		t.Fatalf("the day's backup must be the latest copy replaced that day: %s", secondKept)
	}

	// A kept copy matches its manifest and opens as an archive with its key.
	m, ok := readBackupManifest(filepath.Join(pub, backupsDir, "archive-20260302.db"))
	if !ok {
		t.Fatal("backup manifest unreadable")
	}
	sum, err := fileSHA256(filepath.Join(pub, backupsDir, "archive-20260302.db"))
	if err != nil || sum != m.SHA256 {
		t.Fatalf("backup does not match its manifest: %v", err)
	}

	// Later days and weeks. Kept copies are the replicas of 03-02, 03-03, 03-04, 03-10, 03-11 (each
	// moved aside by the next publish); the live replica is 03-17.
	for _, d := range []string{"2026-03-03 09:00", "2026-03-04 09:00", "2026-03-10 09:00", "2026-03-11 09:00", "2026-03-17 09:00"} {
		publishAt(t, d)
	}
	// keep_daily 2: 03-11, 03-10. keep_weekly 2: newest of week 11 (03-11) and of week 10 (03-04).
	want = []string{"archive-20260304.db", "archive-20260304.json", "archive-20260310.db", "archive-20260310.json", "archive-20260311.db", "archive-20260311.json", "archive.key"}
	if n := backupNames(t, pub); strings.Join(n, ",") != strings.Join(want, ",") {
		t.Fatalf("retention kept %v, want %v", n, want)
	}

	// The live replica is still what peers read, and status lists the backups.
	for _, f := range []string{"archive.db", "manifest.json"} {
		if _, err := os.Stat(filepath.Join(pub, f)); err != nil {
			t.Fatal(err)
		}
	}
	code, out, _ := runCLI(t, "publish", "status")
	if code != 0 || !strings.Contains(out, "publish: backups: 3 kept, 2026-03-04 to 2026-03-11") {
		t.Fatalf("status: %q", out)
	}

	// Rolling back: a kept copy and the key, used as the archive, restore a session.
	restored := filepath.Join(t.TempDir(), "restore")
	os.MkdirAll(restored, 0o700)
	for src, dst := range map[string]string{filepath.Join(backupsDir, "archive-20260310.db"): "archive.db", "archive.key": "archive.key"} {
		b, err := os.ReadFile(filepath.Join(pub, src))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(restored, dst), b, 0o600)
	}
	copyDB := filepath.Join(restored, "archive.db")
	t.Setenv("SESSION_INDEX_DB", copyDB)
	if code, out, e := runCLI(t, "restore", tsid, "--to", t.TempDir()); code != 0 {
		t.Fatalf("restore from a backup: %d %q %q", code, out, e)
	}
	// The copy also serves as the archive itself: it is searched and written.
	if code, out, e := runCLI(t, "search", "zebrafish", "--mode", "fts", "--json"); code != 0 || !strings.Contains(out, tsid) {
		t.Fatalf("search a backup as the archive: %d %q %q", code, out, e)
	}
	if code, out, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep into a backup used as the archive: %d %q %q", code, out, e)
	}
	// And another machine searches a kept copy where it lies, as a peer.
	t.Setenv("SESSION_INDEX_DB", filepath.Join(t.TempDir(), "other", "archive.db"))
	t.Setenv("SESSION_INDEX_ROOT", t.TempDir())
	t.Setenv("SESSION_INDEX_PEERS", filepath.Join(pub, backupsDir, "archive-20260310.db"))
	if code, out, e := runCLI(t, "search", "zebrafish", "--mode", "fts", "--json"); code != 0 || !strings.Contains(out, tsid) {
		t.Fatalf("search a backup as a peer: %d %q %q", code, out, e)
	}
}

// A replica that does not match its manifest (half synced, damaged) is not
// kept as a backup, and files the tool did not write are never deleted.
func TestPublishBackupSkipsADamagedReplicaAndForeignFiles(t *testing.T) {
	pub, cfgPath := publishSetup(t)
	writeCfgFile(t, cfgPath, `{"paths": {"publish": "`+filepath.ToSlash(pub)+`"}, "publish": {"keep_daily": 1}}`)
	withStdin(t, "correct horse battery\n")
	if code, _, e := runCLI(t, "publish", "init"); code != 0 {
		t.Fatalf("init %s", e)
	}
	publishAt(t, "2026-03-02 09:00")
	os.MkdirAll(filepath.Join(pub, backupsDir), 0o700)
	foreign := filepath.Join(pub, backupsDir, "notes.txt")
	os.WriteFile(foreign, []byte("mine"), 0o600)
	odd := filepath.Join(pub, backupsDir, "archive-2026.db")
	os.WriteFile(odd, []byte("mine"), 0o600)

	f, _ := os.OpenFile(filepath.Join(pub, "archive.db"), os.O_APPEND|os.O_WRONLY, 0o600)
	f.Write([]byte("x"))
	f.Close()
	old := nowFn
	nowFn = func() time.Time { return time.Date(2026, 3, 3, 9, 0, 0, 0, time.UTC) }
	code, _, e := runCLI(t, "publish")
	nowFn = old
	if code != 0 || !strings.Contains(e, "not kept as a backup") {
		t.Fatalf("publish over a damaged replica: %d %q", code, e)
	}
	// The waiter's output goes to a log nobody reads, so status says it too, until a publish keeps its copy.
	if _, out, _ := runCLI(t, "publish", "status"); !strings.Contains(out, "publish: WARNING the replica replaced by the last publish was not kept as a backup: its size") {
		t.Fatalf("status after a skipped backup: %q", out)
	}
	publishAt(t, "2026-03-04 09:00")
	if _, out, _ := runCLI(t, "publish", "status"); strings.Contains(out, "not kept as a backup") {
		t.Fatalf("status after a kept backup: %q", out)
	}
	publishAt(t, "2026-03-05 09:00")
	want := []string{"archive-2026.db", "archive-20260304.db", "archive-20260304.json", "archive.key", "notes.txt"}
	if n := backupNames(t, pub); strings.Join(n, ",") != strings.Join(want, ",") {
		t.Fatalf("kept %v, want %v", n, want)
	}
}

// A reader whose peer's replica fails its manifest check (still syncing,
// damaged, or between the two renames of a publish) reads the newest kept
// copy that passes its own, and says which one.
func TestPeerFallsBackToTheNewestKeptCopy(t *testing.T) {
	pub, cfgPath := publishSetup(t)
	writeCfgFile(t, cfgPath, `{"paths": {"publish": "`+filepath.ToSlash(pub)+`"}, "publish": {"keep_daily": 2}}`)
	withStdin(t, "correct horse battery\n")
	if code, _, e := runCLI(t, "publish", "init"); code != 0 {
		t.Fatalf("init %s", e)
	}
	publishAt(t, "2026-03-02 09:00")
	publishAt(t, "2026-03-03 09:00")
	publishAt(t, "2026-03-04 09:00")
	if n := backupNames(t, pub); strings.Join(n, ",") != "archive-20260302.db,archive-20260302.json,archive-20260303.db,archive-20260303.json,archive.key" {
		t.Fatalf("kept %v", n)
	}
	damage := func(p string) {
		t.Helper()
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte("x"))
		f.Close()
	}
	replica := filepath.Join(pub, "archive.db")
	t.Setenv("SESSION_INDEX_DB", filepath.Join(t.TempDir(), "other", "archive.db"))
	t.Setenv("SESSION_INDEX_ROOT", t.TempDir())
	t.Setenv("SESSION_INDEX_PEERS", replica)
	search := func() (int, string, string) { return runCLI(t, "search", "zebrafish", "--mode", "fts", "--json") }

	// A good replica is read itself: no note.
	if code, out, e := search(); code != 0 || !strings.Contains(out, tsid) || strings.Contains(e, "copy of") {
		t.Fatalf("good replica: %d %q %q", code, out, e)
	}
	damage(replica)
	code, out, e := search()
	if code != 0 || !strings.Contains(out, tsid) || !strings.Contains(e, "still syncing") || !strings.Contains(e, "reading its copy of 2026-03-03 instead") {
		t.Fatalf("damaged replica: %d %q %q", code, out, e)
	}
	// A kept copy is checked like the replica: a damaged one is passed over.
	damage(filepath.Join(pub, backupsDir, "archive-20260303.db"))
	if code, out, e := search(); code != 0 || !strings.Contains(out, tsid) || !strings.Contains(e, "reading its copy of 2026-03-02 instead") {
		t.Fatalf("damaged newest copy: %d %q %q", code, out, e)
	}
	// The replica is away for a moment while a publish swaps it.
	os.Remove(replica)
	if code, out, e := search(); code != 0 || !strings.Contains(out, tsid) || !strings.Contains(e, "reading its copy of 2026-03-02 instead") {
		t.Fatalf("missing replica: %d %q %q", code, out, e)
	}
	// A copy without its manifest is not trusted; with none left the peer is skipped as before.
	os.Remove(filepath.Join(pub, backupsDir, "archive-20260302.json"))
	if code, out, e := search(); code != 1 || strings.Contains(out, tsid) || !strings.Contains(e, "skipping peer") || strings.Contains(e, "copy of") {
		t.Fatalf("no usable copy: %d %q %q", code, out, e)
	}
}

func TestBackupsToPrune(t *testing.T) {
	days := []string{"20260302", "20260303", "20260304", "20260310", "20260311", "20260401"}
	for _, c := range []struct {
		daily, weekly int
		keep          string
	}{
		{0, 0, ""},
		{1, 0, "20260401"},
		{3, 0, "20260310,20260311,20260401"},
		{0, 2, "20260311,20260401"},
		{1, 3, "20260304,20260311,20260401"},
		{9, 9, "20260302,20260303,20260304,20260310,20260311,20260401"},
	} {
		drop := map[string]bool{}
		for _, d := range backupsToPrune(days, c.daily, c.weekly) {
			drop[d] = true
		}
		var kept []string
		for _, d := range days {
			if !drop[d] {
				kept = append(kept, d)
			}
		}
		if got := strings.Join(kept, ","); got != c.keep {
			t.Errorf("daily %d weekly %d: kept %s, want %s", c.daily, c.weekly, got, c.keep)
		}
	}
}
