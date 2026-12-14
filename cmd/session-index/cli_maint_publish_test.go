package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/filelock"
	"github.com/wamra/session-index/internal/keys"
	"github.com/wamra/session-index/internal/paths"
)

// pubConfig is a config body with the replica folder pub and extra top-level
// members (each written as `"name": value`).
func pubConfig(pub string, extra ...string) string {
	return `{` + strings.Join(append([]string{`"paths": {"publish": "` + filepath.ToSlash(pub) + `"}`}, extra...), ", ") + `}`
}

// givenReplicaKey runs publish init with the test passphrase.
func givenReplicaKey(t *testing.T) {
	t.Helper()
	thenExit(t, whenRunWithInput(t, testPass+"\n", "publish", "init"), 0)
}

func TestPublishUsageErrors(t *testing.T) {
	for _, c := range []struct {
		args   []string
		stderr string
	}{
		{[]string{"publish", "extra"}, "publish: usage: publish [--dir DIR] | publish init [--dir DIR] [--import KEYFILE] | publish status"},
		{[]string{"publish", "--no-such-flag"}, "publish: usage: publish [--dir DIR]"},
		{[]string{"publish", "init", "extra"}, ""},
		{[]string{"publish", "init", "--no-such-flag"}, "flag provided but not defined"},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			pub, _ := publishSetup(t)
			r := whenRunWithInput(t, testPass+"\n", c.args...)
			thenExit(t, r, 2)
			thenStderrHas(t, r, c.stderr)
			thenLacksFile(t, pub) // nothing was set up
		})
	}
}

// Without a replica folder, and with a config file that cannot be read, no
// publish command does anything.
func TestPublishNeedsAFolderAndAConfig(t *testing.T) {
	for _, c := range []struct {
		name, config string
		args         []string
		code         int
		stdout       string
		stderr       string
	}{
		{"no folder: publish", `{}`, []string{"publish"}, 1, "", "publish: no replica folder: set paths.publish in the config or pass --dir"},
		{"no folder: init", `{}`, []string{"publish", "init"}, 1, "", "publish init: no replica folder"},
		{"no folder: status", `{}`, []string{"publish", "status"}, 0, "publish: not set up (paths.publish is empty)", ""},
		{"broken config: publish", `{"paths": `, []string{"publish"}, 1, "", "publish: "},
		{"broken config: init", `{"paths": `, []string{"publish", "init"}, 1, "", "publish init: "},
		{"broken config: status", `{"paths": `, []string{"publish", "status"}, 1, "", "publish status: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, cfgPath := publishSetup(t)
			writeCfgFile(t, cfgPath, c.config)
			r := whenRunWithInput(t, testPass+"\n", c.args...)
			thenExit(t, r, c.code)
			if c.stdout != "" {
				thenStdoutHas(t, r, c.stdout)
			}
			if c.stderr != "" {
				thenStderrHas(t, r, c.stderr)
			}
			if c.code != 0 && r.out != "" {
				t.Fatalf("a refused command printed %q", r.out)
			}
		})
	}
}

// publish init: a new key, the existing key, or another machine's key.
func TestPublishInitKeys(t *testing.T) {
	t.Run("new key", func(t *testing.T) {
		for _, c := range []struct {
			input, stderr string
			code          int
		}{
			{"", "publish init: no passphrase given", 1},
			{"short\n", "publish init: the passphrase must have at least 8 characters", 1},
			{testPass + "\n", "", 0},
		} {
			pub, _ := publishSetup(t)
			r := whenRunWithInput(t, c.input, "publish", "init")
			thenExit(t, r, c.code)
			thenStderrHas(t, r, c.stderr)
			_, err := keys.ID(filepath.Join(pub, keys.FileName))
			if made := err == nil; made != (c.code == 0) {
				t.Fatalf("input %q: key file made = %v", c.input, made)
			}
			if c.code == 0 {
				thenStdoutHas(t, r, "ready in "+pub+" and unlocked on this machine", `Run `+"`session-index publish`"+` once, then set "publish": {"enabled": true}`)
			}
		}
	})
	t.Run("publishing already on: no hint to turn it on", func(t *testing.T) {
		pub, cfgPath := publishSetup(t)
		writeCfgFile(t, cfgPath, pubConfig(pub, `"publish": {"enabled": true}`))
		r := whenRunWithInput(t, testPass+"\n", "publish", "init")
		thenExit(t, r, 0)
		thenStdoutHas(t, r, "publish init: key ")
		thenStdoutLacks(t, r, "enabled")
	})
	t.Run("existing key", func(t *testing.T) {
		for _, c := range []struct {
			input, stdout, stderr string
			code                  int
		}{
			{"", "", "publish init: no passphrase given", 1},
			{"not the passphrase\n", "", "publish init: wrong passphrase", 1},
			{testPass + "\n", "unlocked on this machine", "", 0},
		} {
			pub, _ := publishSetup(t)
			givenReplicaKey(t)
			thenExit(t, whenRun(t, "lock"), 0)
			before := fileBytes(t, filepath.Join(pub, keys.FileName))
			r := whenRunWithInput(t, c.input, "publish", "init")
			thenExit(t, r, c.code)
			thenStdoutHas(t, r, c.stdout)
			thenStderrHas(t, r, c.stderr)
			id, _ := keys.ID(filepath.Join(pub, keys.FileName))
			if _, err := keys.Load(id); (err == nil) != (c.code == 0) {
				t.Fatalf("input %q: key cached on this machine: %v", c.input, err)
			}
			if !bytes.Equal(before, fileBytes(t, filepath.Join(pub, keys.FileName))) {
				t.Fatal("the existing key file was rewritten")
			}
		}
	})
	t.Run("import", func(t *testing.T) {
		// Another machine's replica key, made with its own passphrase.
		other := filepath.Join(t.TempDir(), "other", keys.FileName)
		if err := os.MkdirAll(filepath.Dir(other), 0o700); err != nil {
			t.Fatal(err)
		}
		otherID, _, err := keys.Create(other, []byte("their passphrase"), keys.Params{Time: 1, MemoryKiB: 8, Threads: 1})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			name, from, input string
			ownKeyFirst       bool
			code              int
			stderr            string
		}{
			{"right passphrase", other, "their passphrase\n", false, 0, ""},
			{"wrong passphrase", other, testPass + "\n", false, 1, "publish init: wrong passphrase"},
			{"no passphrase", other, "", false, 1, "publish init: no passphrase given"},
			{"no such key file", filepath.Join(filepath.Dir(other), "missing.key"), "their passphrase\n", false, 1, "publish init: "},
			{"the folder holds another key", other, "their passphrase\n", true, 1, "already holds another key ("},
		} {
			t.Run(c.name, func(t *testing.T) {
				pub, _ := publishSetup(t)
				kf := filepath.Join(pub, keys.FileName)
				var before []byte
				if c.ownKeyFirst {
					givenReplicaKey(t)
					before = fileBytes(t, kf)
				}
				r := whenRunWithInput(t, c.input, "publish", "init", "--import", c.from)
				thenExit(t, r, c.code)
				thenStderrHas(t, r, c.stderr)
				switch {
				case c.code == 0:
					thenStdoutHas(t, r, "publish init: key "+otherID[:8]+" ready in "+pub)
					if !bytes.Equal(fileBytes(t, kf), fileBytes(t, other)) {
						t.Fatal("the imported key file is not a copy of the other machine's")
					}
					if _, err := keys.Load(otherID); err != nil {
						t.Fatalf("the imported key is not unlocked: %v", err)
					}
					// Importing the same key again is fine.
					thenExit(t, whenRunWithInput(t, c.input, "publish", "init", "--import", c.from), 0)
				case c.ownKeyFirst:
					if !bytes.Equal(before, fileBytes(t, kf)) {
						t.Fatal("the folder's own key was replaced")
					}
				default:
					thenLacksFile(t, kf)
				}
			})
		}
	})
	t.Run("--dir wins over the config and ~ is the home folder", func(t *testing.T) {
		pub, _ := publishSetup(t)
		r := whenRunWithInput(t, testPass+"\n", "publish", "init", "--dir", "~/replica")
		thenExit(t, r, 0)
		want := filepath.Join(homeDir(), "replica")
		thenStdoutHas(t, r, "ready in "+want)
		if _, err := keys.ID(filepath.Join(want, keys.FileName)); err != nil {
			t.Fatal(err)
		}
		thenLacksFile(t, pub)
	})
	t.Run("the folder cannot be made", func(t *testing.T) {
		_, cfgPath := publishSetup(t)
		file := filepath.Join(t.TempDir(), "a-file")
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		writeCfgFile(t, cfgPath, pubConfig(filepath.Join(file, "replica")))
		r := whenRunWithInput(t, testPass+"\n", "publish", "init")
		thenExit(t, r, 1)
		thenStderrHas(t, r, "publish init: ")
	})
}

// A publish that cannot run says why, records it, and writes no replica.
func TestPublishRefusals(t *testing.T) {
	t.Run("the replica key is locked", func(t *testing.T) {
		pub, _ := publishSetup(t)
		givenReplicaKey(t)
		thenExit(t, whenRun(t, "lock"), 0)
		r := whenRun(t, "publish")
		thenExit(t, r, 1)
		thenStderrHas(t, r, "publish: the replica key ", "is locked on this machine: run `session-index publish init`")
		thenLacksFile(t, filepath.Join(pub, replicaName))
		thenLacksFile(t, filepath.Join(pub, manifestName))

		r = whenRun(t, "publish", "status")
		thenExit(t, r, 0)
		thenStdoutHas(t, r, "publish: off -> "+pub, "publish: never published", "publish: WARNING last attempt failed: the replica key ")
	})
	t.Run("the replica key file is unreadable", func(t *testing.T) {
		pub, _ := publishSetup(t)
		if err := os.MkdirAll(pub, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pub, keys.FileName), []byte("{not a key file"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := whenRun(t, "publish")
		thenExit(t, r, 1)
		thenStderrHas(t, r, "publish: ")
		thenLacksFile(t, filepath.Join(pub, replicaName))
	})
	t.Run("what is cached for the replica key is not a key", func(t *testing.T) {
		pub, _ := publishSetup(t)
		givenReplicaKey(t)
		id, _ := keys.ID(filepath.Join(pub, keys.FileName))
		dir, _ := keys.Dir()
		if err := os.WriteFile(filepath.Join(dir, id+".key"), []byte("not hex\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := whenRun(t, "publish")
		thenExit(t, r, 1)
		thenStderrHas(t, r, "publish: cached key ", "is malformed")
		thenLacksFile(t, filepath.Join(pub, replicaName))
	})
	t.Run("another publish is running", func(t *testing.T) {
		pub, _ := publishSetup(t)
		givenReplicaKey(t)
		lk, err := filelock.Try(filepath.Join(filepath.Dir(dbPath()), "publish.lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer lk.Release()
		r := whenRun(t, "publish")
		thenExit(t, r, 0) // not an error: the other run publishes
		thenStderrHas(t, r, "publish: another publish is running")
		thenLacksFile(t, filepath.Join(pub, replicaName))
	})
	t.Run("there is no archive to publish", func(t *testing.T) {
		pub, _ := publishSetup(t)
		givenReplicaKey(t)
		t.Setenv("SESSION_INDEX_DB", filepath.Join(t.TempDir(), "nowhere", "archive.sqlite"))
		if err := os.MkdirAll(filepath.Dir(dbPath()), 0o700); err != nil {
			t.Fatal(err)
		}
		r := whenRun(t, "publish")
		thenExit(t, r, 1)
		thenStderrHas(t, r, "publish: ")
		thenLacksFile(t, filepath.Join(pub, replicaName))
		thenLacksFile(t, filepath.Join(pub, manifestName))
		if s := readPublishState(); s.LastError == "" || !s.LastPublish.IsZero() {
			t.Fatalf("state after a failed publish: %+v", s)
		}
	})
}

func TestPublishStatusLines(t *testing.T) {
	pub, cfgPath := publishSetup(t)
	writeCfgFile(t, cfgPath, pubConfig(pub, `"publish": {"enabled": true, "idle_minutes": 45, "max_hours": 6}`))
	r := whenRun(t, "publish", "status")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "publish: on, after 45 min idle, at least every 6 h -> "+pub, "publish: never published")
	thenStdoutLacks(t, r, "a waiter is running", "WARNING")

	lk, err := filelock.Try(filepath.Join(filepath.Dir(dbPath()), "publish-wait.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lk.Release()
	r = whenRun(t, "publish", "status")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "publish: a waiter is running")

	// A second waiter leaves at once and silently: the first one is on it.
	givenReplicaKey(t)
	r = whenRun(t, "publish", "--wait")
	thenExit(t, r, 0)
	if r.out != "" || r.err != "" {
		t.Fatalf("second waiter printed %q %q", r.out, r.err)
	}
	thenLacksFile(t, filepath.Join(pub, replicaName))
}

// With activity that never stops, the waiter still publishes once the last
// publish is older than publish.max_hours.
func TestPublishWaiterMaxAge(t *testing.T) {
	pub, cfgPath := publishSetup(t)
	writeCfgFile(t, cfgPath, pubConfig(pub, `"publish": {"enabled": true, "idle_minutes": 30, "max_hours": 2}`))
	givenReplicaKey(t)
	clock := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	oldNow, oldSleep := nowFn, sleepFn
	t.Cleanup(func() { nowFn, sleepFn = oldNow, oldSleep })
	nowFn = func() time.Time { return clock }
	var sleeps []time.Duration
	sleepFn = func(d time.Duration) {
		sleeps = append(sleeps, d)
		clock = clock.Add(d)
		updatePublishState(func(s *publishState) { s.LastActivity = clock }) // a hook fired just now
	}
	// Published 1 h 50 min ago, active right now.
	if err := updatePublishState(func(s *publishState) {
		s.LastPublish, s.LastActivity = clock.Add(-110*time.Minute), clock
	}); err != nil {
		t.Fatal(err)
	}
	r := whenRun(t, "publish", "--wait")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "publish: last publish older than 2h0m0s", filepath.Join(pub, replicaName))
	// One wait, to the 2 h mark (10 minutes away), not to the end of the idle time.
	if len(sleeps) != 1 || sleeps[0] != 10*time.Minute+time.Second {
		t.Fatalf("sleeps %v, want one of 10m1s", sleeps)
	}
	if s := readPublishState(); !s.LastPublish.Equal(clock) || s.LastSize == 0 {
		t.Fatalf("state %+v, want a publish at %v", s, clock)
	}
}

// The hook records activity and starts a waiter unless one runs; it never fails.
func TestPublishAfterHook(t *testing.T) {
	setup := func(t *testing.T, enabled bool) *int {
		pub, cfgPath := publishSetup(t)
		writeCfgFile(t, cfgPath, pubConfig(pub, fmt.Sprintf(`"publish": {"enabled": %v}`, enabled)))
		old := spawnWaiter
		t.Cleanup(func() { spawnWaiter = old })
		n := 0
		spawnWaiter = func() error { n++; return nil }
		return &n
	}
	t.Run("publishing off: nothing recorded, nothing started", func(t *testing.T) {
		n := setup(t, false)
		var errw bytes.Buffer
		publishAfterHook(&errw)
		if *n != 0 || !readPublishState().LastActivity.IsZero() || errw.Len() != 0 {
			t.Fatalf("spawned %d, state %+v, stderr %q", *n, readPublishState(), errw.String())
		}
	})
	t.Run("a waiter is running: activity recorded, none started", func(t *testing.T) {
		n := setup(t, true)
		lk, err := filelock.Try(filepath.Join(filepath.Dir(dbPath()), "publish-wait.lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer lk.Release()
		publishAfterHook(io.Discard)
		if *n != 0 || readPublishState().LastActivity.IsZero() {
			t.Fatalf("spawned %d, state %+v", *n, readPublishState())
		}
	})
	t.Run("the waiter cannot start: said, not fatal", func(t *testing.T) {
		setup(t, true)
		spawnWaiter = func() error { return errors.New("no such binary") }
		var errw bytes.Buffer
		publishAfterHook(&errw)
		if got := errw.String(); got != "session-index: start publish: no such binary\n" {
			t.Fatalf("stderr %q", got)
		}
		if readPublishState().LastActivity.IsZero() {
			t.Fatal("the activity was not recorded")
		}
	})
	t.Run("the state cannot be written: said, nothing started", func(t *testing.T) {
		n := setup(t, true)
		// publish.json is a folder that is not empty: the new state cannot replace it.
		if err := os.MkdirAll(filepath.Join(publishStatePath(), "inner"), 0o700); err != nil {
			t.Fatal(err)
		}
		var errw bytes.Buffer
		publishAfterHook(&errw)
		if !strings.HasPrefix(errw.String(), "session-index: publish state: ") || *n != 0 {
			t.Fatalf("stderr %q, spawned %d", errw.String(), *n)
		}
		left, _ := filepath.Glob(publishStatePath() + ".tmp-*")
		if len(left) != 0 {
			t.Fatalf("temporary files left: %v", left)
		}
	})
}

// The real spawnWaiter runs `<self> publish --wait` detached, with its
// output in publish.log next to the archive.
func TestSpawnWaiterRunsSelfPublishWait(t *testing.T) {
	_, db := seedRoot(t)
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	old := selfPath
	t.Cleanup(func() { selfPath = old })
	selfPath = func() (string, error) { return "", errors.New("cannot find myself") }
	if err := spawnWaiter(); err == nil || err.Error() != "cannot find myself" {
		t.Fatalf("spawnWaiter = %v, want the selfPath error", err)
	}
	selfPath = func() (string, error) { return filepath.Join(t.TempDir(), "no-such-binary"), nil }
	if err := spawnWaiter(); err == nil {
		t.Fatal("a binary that does not exist was started")
	}
	if runtime.GOOS == "windows" {
		t.Skip("the fake self is a #!/bin/sh script; Windows cannot run it")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "args.txt")
	fake := filepath.Join(dir, "fake-self")
	// The marker is renamed into place, so it is complete when it appears.
	script := "#!/bin/sh\necho waiter-log\necho \"$@\" > " + marker + ".tmp\nmv " + marker + ".tmp " + marker + "\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	selfPath = func() (string, error) { return fake, nil }
	if err := spawnWaiter(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	var b []byte
	for time.Now().Before(deadline) {
		if b, _ = os.ReadFile(marker); len(b) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := strings.TrimSpace(string(b)); got != "publish --wait" {
		t.Fatalf("the waiter was started with %q, want publish --wait", got)
	}
	if lb := fileBytes(t, filepath.Join(filepath.Dir(db), "publish.log")); !strings.Contains(string(lb), "waiter-log") {
		t.Fatalf("publish.log %q", lb)
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "state.json")
	for _, body := range []string{"first", "second"} {
		if err := writeFileAtomic(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := string(fileBytes(t, p)); got != body {
			t.Fatalf("content %q, want %q", got, body)
		}
	}
	if err := writeFileAtomic(filepath.Join(dir, "no-such-folder", "x"), []byte("x"), 0o600); err == nil {
		t.Fatal("writing into a folder that does not exist succeeded")
	}
	// The target is a folder that is not empty: the rename fails and the
	// temporary file is removed.
	target := filepath.Join(dir, "taken")
	if err := os.MkdirAll(filepath.Join(target, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(target, []byte("x"), 0o600); err == nil {
		t.Fatal("replacing a folder succeeded")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, ","); got != "state.json,taken" {
		t.Fatalf("folder holds %s, want state.json,taken (no temporary file)", got)
	}
}

// A replica is read as a peer only while it matches its manifest.
func TestCheckPeerAgainstManifest(t *testing.T) {
	pub, _ := publishSetup(t)
	givenReplicaKey(t)
	thenExit(t, whenRun(t, "publish"), 0)
	replica := filepath.Join(pub, replicaName)
	peer := paths.Peer{Name: "folder-name", Path: replica}
	good := fileBytes(t, replica)

	// Twice: the second answer comes from the cache of verified replicas.
	for i := 0; i < 2; i++ {
		if name, ok, why := checkPeer(peer); name != "default" || !ok || why != "" {
			t.Fatalf("check %d of a good replica: %q %v %q", i, name, ok, why)
		}
	}
	if b := fileBytes(t, verifiedPath()); !strings.Contains(string(b), `"sha256"`) {
		t.Fatalf("verified cache %s", b)
	}

	// Same size, other content: a copy still being synced.
	bad := append([]byte{}, good...)
	bad[len(bad)-1] ^= 0xFF
	if err := os.WriteFile(replica, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(replica, later, later); err != nil {
		t.Fatal(err)
	}
	if name, ok, why := checkPeer(peer); name != "default" || ok || why != "content does not match its manifest: still syncing?" {
		t.Fatalf("changed content: %q %v %q", name, ok, why)
	}
	var notes bytes.Buffer
	if got := usablePeers([]paths.Peer{peer}, "search", &notes); len(got) != 0 ||
		!strings.Contains(notes.String(), "search: skipping peer default ("+replica+"): content does not match its manifest") {
		t.Fatalf("usablePeers kept %v, notes %q", got, notes.String())
	}

	// Shorter than the manifest says.
	if err := os.WriteFile(replica, good[:len(good)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("size %d does not match its manifest (%d): still syncing?", len(good)/2, len(good))
	if _, ok, why := checkPeer(peer); ok || why != want {
		t.Fatalf("short file: %v %q, want %q", ok, why, want)
	}

	// The manifest is there but the replica is not yet.
	if err := os.Remove(replica); err != nil {
		t.Fatal(err)
	}
	if name, ok, why := checkPeer(peer); name != "default" || ok || why == "" {
		t.Fatalf("missing replica: %q %v %q", name, ok, why)
	}

	// No manifest: an archive read as before, under the name it was given.
	if err := os.Remove(filepath.Join(pub, manifestName)); err != nil {
		t.Fatal(err)
	}
	if name, ok, why := checkPeer(peer); name != "folder-name" || !ok || why != "" {
		t.Fatalf("no manifest: %q %v %q", name, ok, why)
	}
}
