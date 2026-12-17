package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/wamra/session-index/internal/config"
	"github.com/wamra/session-index/internal/filelock"
	"github.com/wamra/session-index/internal/keys"
	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/store"
)

// The replica folder holds archive.db (encrypted, journal mode DELETE),
// archive.key (the passphrase-locked key, the same file on every machine),
// and manifest.json (written last).
const (
	replicaName  = "archive.db"
	manifestName = "manifest.json"
	manifestFmt  = 1
)

// manifest describes the replica next to it. A reader trusts the replica only
// when its size and SHA-256 match: anything else is a copy still being
// written or synced.
type manifest struct {
	Format    int              `json:"format"`
	Machine   string           `json:"machine"`
	Published string           `json:"published"`
	Size      int64            `json:"size"`
	SHA256    string           `json:"sha256"`
	KeyID     string           `json:"key_id"`
	Tables    map[string]int64 `json:"tables,omitempty"`
}

// publishState is this machine's publish bookkeeping, next to the archive.
type publishState struct {
	LastActivity time.Time `json:"last_activity"`
	LastPublish  time.Time `json:"last_publish"`
	LastSize     int64     `json:"last_size,omitempty"`
	LastError    string    `json:"last_error,omitempty"`
	// Why the replica the last publish replaced was not kept as a backup.
	BackupSkipped string `json:"backup_skipped,omitempty"`
}

// Seams for tests.
var (
	nowFn   = time.Now
	sleepFn = time.Sleep
	// spawnWaiter starts `<self> publish --wait` detached.
	spawnWaiter = func() error {
		self, err := selfPath()
		if err != nil {
			return err
		}
		lf, err := os.OpenFile(filepath.Join(filepath.Dir(dbPath()), "publish.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		defer lf.Close()
		cmd := exec.Command(self, "publish", "--wait")
		cmd.Stdin = nil
		cmd.Stdout, cmd.Stderr = lf, lf
		detach(cmd)
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	}
)

func publishStatePath() string { return filepath.Join(filepath.Dir(dbPath()), "publish.json") }

func readPublishState() publishState {
	var s publishState
	if b, err := os.ReadFile(publishStatePath()); err == nil {
		json.Unmarshal(b, &s)
	}
	return s
}

// updatePublishState changes the state under a short lock, so a hook and the
// waiter do not lose each other's writes.
func updatePublishState(f func(*publishState)) error {
	p := publishStatePath()
	var lk *filelock.Lock
	var err error
	for i := 0; i < 50; i++ {
		if lk, err = filelock.Try(p + ".lock"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	defer lk.Release()
	s := readPublishState()
	f(&s)
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(p, append(b, '\n'), 0o600)
}

func writeFileAtomic(p string, b []byte, mode os.FileMode) error {
	tmp := fmt.Sprintf("%s.tmp-%d", p, os.Getpid())
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func publishDir(cfg config.Config, flagDir string) (string, error) {
	d := flagDir
	if d == "" {
		d = cfg.Paths.Publish
	}
	if d == "" {
		return "", errors.New("no replica folder: set paths.publish in the config or pass --dir")
	}
	if d == "~" || strings.HasPrefix(d, "~/") {
		d = filepath.Join(homeDir(), strings.TrimPrefix(d[1:], "/"))
	}
	return filepath.Abs(d)
}

// cmdPublish: publish (now), publish init, publish --wait, publish status.
func cmdPublish(args []string, out, errw io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "init":
			return publishInit(args[1:], out, errw)
		case "status":
			return publishStatus(out, errw)
		}
	}
	fs := newFlags("publish", errw)
	dir := fs.String("dir", "", "replica folder (default: paths.publish from the config)")
	wait := fs.Bool("wait", false, "wait for inactivity before publishing (what the hooks start)")
	if pos, err := parseInterspersed(fs, args); err != nil || len(pos) > 0 {
		fmt.Fprintln(errw, "publish: usage: publish [--dir DIR] | publish init [--dir DIR] [--import KEYFILE] | publish status")
		return 2
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(errw, "publish: %v\n", err)
		return 1
	}
	d, err := publishDir(cfg, *dir)
	if err != nil {
		fmt.Fprintf(errw, "publish: %v\n", err)
		return 1
	}
	if *wait {
		return publishWait(cfg, d, out, errw)
	}
	return publishNow(cfg, d, out, errw)
}

// publishInit creates the replica folder's key, or unlocks an existing one,
// or imports the key another machine uses.
func publishInit(args []string, out, errw io.Writer) int {
	fs := newFlags("publish init", errw)
	dir := fs.String("dir", "", "replica folder (default: paths.publish from the config)")
	imp := fs.String("import", "", "the archive.key of another machine's replica: use the same key here")
	if pos, err := parseInterspersed(fs, args); err != nil || len(pos) > 0 {
		return 2
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(errw, "publish init: %v\n", err)
		return 1
	}
	d, err := publishDir(cfg, *dir)
	if err != nil {
		fmt.Fprintf(errw, "publish init: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		fmt.Fprintf(errw, "publish init: %v\n", err)
		return 1
	}
	kf := filepath.Join(d, keys.FileName)
	pr := newPassReader(errw)
	var id string
	var key []byte
	switch {
	case *imp != "":
		pass, err := pr.read("Passphrase of the key to import: ")
		if err != nil {
			fmt.Fprintf(errw, "publish init: %v\n", err)
			return 1
		}
		if id, key, err = keys.Unwrap(*imp, pass); err != nil {
			fmt.Fprintf(errw, "publish init: %v\n", err)
			return 1
		}
		b, err := os.ReadFile(*imp)
		if err != nil {
			fmt.Fprintf(errw, "publish init: %v\n", err)
			return 1
		}
		if old, err := keys.ID(kf); err == nil && old != id {
			fmt.Fprintf(errw, "publish init: %s already holds another key (%s); remove it first\n", kf, shortID(old))
			return 1
		}
		if err := writeFileAtomic(kf, b, 0o600); err != nil {
			fmt.Fprintf(errw, "publish init: %v\n", err)
			return 1
		}
	case fileExists(kf):
		pass, err := pr.read("Passphrase: ")
		if err != nil {
			fmt.Fprintf(errw, "publish init: %v\n", err)
			return 1
		}
		if id, key, err = keys.Unwrap(kf, pass); err != nil {
			fmt.Fprintf(errw, "publish init: %v\n", err)
			return 1
		}
	default:
		pass, err := pr.readNew()
		if err != nil {
			fmt.Fprintf(errw, "publish init: %v\n", err)
			return 1
		}
		if id, key, err = keys.Create(kf, pass, kdfParams); err != nil {
			fmt.Fprintf(errw, "publish init: %v\n", err)
			return 1
		}
	}
	if err := keys.Store(id, key); err != nil {
		fmt.Fprintf(errw, "publish init: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "publish init: key %s ready in %s and unlocked on this machine\n", shortID(id), d)
	if !cfg.Publish.Enabled {
		fmt.Fprintln(out, "Run `session-index publish` once, then set \"publish\": {\"enabled\": true} in the config so the hooks publish after inactivity.")
	}
	return 0
}

// publishNow writes the replica: a verified encrypted snapshot, then the
// manifest.
func publishNow(cfg config.Config, d string, out, errw io.Writer) int {
	lk, err := filelock.Try(filepath.Join(filepath.Dir(dbPath()), "publish.lock"))
	if err != nil {
		fmt.Fprintln(errw, "publish: another publish is running")
		return 0
	}
	defer lk.Release()
	start := nowFn()
	res, skipped, err := publishOnce(cfg, d, errw)
	updatePublishState(func(s *publishState) {
		if err != nil {
			s.LastError = err.Error()
			return
		}
		s.LastPublish, s.LastSize, s.LastError, s.BackupSkipped = start, res.Size, "", skipped
	})
	if err != nil {
		fmt.Fprintf(errw, "publish: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "publish: %s (%s) in %s\n", filepath.Join(d, replicaName), humanBytes(res.Size), time.Since(start).Round(time.Millisecond))
	return 0
}

func publishOnce(cfg config.Config, d string, errw io.Writer) (res store.SnapshotResult, skipped string, err error) {
	kf := filepath.Join(d, keys.FileName)
	id, err := keys.ID(kf)
	if errors.Is(err, keys.ErrNoKeyFile) {
		return res, skipped, fmt.Errorf("%s has no key: run `session-index publish init` first", d)
	} else if err != nil {
		return res, skipped, err
	}
	key, err := keys.Load(id)
	if errors.Is(err, keys.ErrLocked) {
		return res, skipped, fmt.Errorf("the replica key %s is locked on this machine: run `session-index publish init` (it asks for the passphrase)", shortID(id))
	} else if err != nil {
		return res, skipped, err
	}
	next := filepath.Join(d, "archive.next.db")
	res, err = store.Snapshot(context.Background(), dbPath(), next, store.SnapshotOpts{Key: key, Replace: true})
	if err != nil {
		return res, skipped, err
	}
	sum, err := fileSHA256(next)
	if err != nil {
		os.Remove(next)
		return res, skipped, err
	}
	cur := filepath.Join(d, replicaName)
	if backupsOn(cfg.Publish) {
		// A backup that cannot be kept never stops the publish: peers still
		// get the new replica, and the reason is reported.
		if kept, why, err := keepReplaced(d); err != nil {
			skipped = err.Error()
		} else if !kept {
			skipped = why
		}
		if skipped != "" {
			fmt.Fprintf(errw, "publish: the replaced replica was not kept as a backup: %s\n", skipped)
		}
	}
	if err := os.Rename(next, cur); err != nil {
		return res, skipped, err
	}
	own, _ := ownProfile()
	m := manifest{Format: manifestFmt, Machine: own, Published: nowFn().UTC().Format(time.RFC3339), Size: res.Size, SHA256: sum, KeyID: id,
		Tables: map[string]int64{"records": res.Tables["records"], "sessions": res.Tables["sessions"]}}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return res, skipped, err
	}
	if err := writeFileAtomic(filepath.Join(d, manifestName), append(b, '\n'), 0o600); err != nil {
		return res, skipped, err
	}
	if backupsOn(cfg.Publish) {
		pruneBackups(d, cfg.Publish, errw)
	}
	return res, skipped, nil
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// publishWait is the debounce: it publishes once the archive has had no
// activity for publish.idle_minutes, or at once when the last publish is older
// than publish.max_hours, then exits. Only one waiter runs at a time.
func publishWait(cfg config.Config, d string, out, errw io.Writer) int {
	lk, err := filelock.Try(filepath.Join(filepath.Dir(dbPath()), "publish-wait.lock"))
	if err != nil {
		return 0 // another waiter is on it
	}
	defer lk.Release()
	idle := time.Duration(cfg.Publish.IdleMinutes) * time.Minute
	maxAge := time.Duration(cfg.Publish.MaxHours) * time.Hour
	for {
		s := readPublishState()
		now := nowFn()
		if !s.LastPublish.IsZero() && !s.LastActivity.After(s.LastPublish) {
			return 0 // nothing new since the last publish
		}
		due, why := publishDue(s, now, idle, maxAge)
		if due {
			fmt.Fprintf(out, "%s publish: %s\n", now.UTC().Format(time.RFC3339), why)
			return publishNow(cfg, d, out, errw)
		}
		next := s.LastActivity.Add(idle)
		if !s.LastPublish.IsZero() {
			if t := s.LastPublish.Add(maxAge); t.Before(next) {
				next = t
			}
		}
		sleepFn(max(next.Sub(now), 0) + time.Second)
	}
}

// publishDue reports whether a waiter should publish now, and why.
func publishDue(s publishState, now time.Time, idle, maxAge time.Duration) (bool, string) {
	if now.Sub(s.LastActivity) >= idle {
		return true, fmt.Sprintf("no activity for %s", idle)
	}
	if !s.LastPublish.IsZero() && now.Sub(s.LastPublish) >= maxAge {
		return true, fmt.Sprintf("last publish older than %s", maxAge)
	}
	return false, ""
}

// publishAfterHook is called by the archive hook: it records the activity and
// makes sure a waiter is running. It never fails the hook.
func publishAfterHook(errw io.Writer) {
	cfg, err := loadConfig()
	if err != nil || !cfg.Publish.Enabled || cfg.Paths.Publish == "" {
		return
	}
	if err := updatePublishState(func(s *publishState) { s.LastActivity = nowFn() }); err != nil {
		fmt.Fprintf(errw, "session-index: publish state: %v\n", err)
		return
	}
	lk, err := filelock.Try(filepath.Join(filepath.Dir(dbPath()), "publish-wait.lock"))
	if err != nil {
		return // a waiter is running and will see the new activity
	}
	lk.Release()
	if err := spawnWaiter(); err != nil {
		fmt.Fprintf(errw, "session-index: start publish: %v\n", err)
	}
}

func publishStatus(out, errw io.Writer) int {
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(errw, "publish status: %v\n", err)
		return 1
	}
	doctorPublish(cfg, out)
	return 0
}

// doctorPublish prints the publish settings, the last publish and the waiter.
func doctorPublish(cfg config.Config, out io.Writer) {
	if cfg.Paths.Publish == "" {
		fmt.Fprintln(out, "publish: not set up (paths.publish is empty)")
		return
	}
	d, _ := publishDir(cfg, "")
	state := "off"
	if cfg.Publish.Enabled {
		state = fmt.Sprintf("on, after %d min idle, at least every %d h", cfg.Publish.IdleMinutes, cfg.Publish.MaxHours)
	}
	fmt.Fprintf(out, "publish: %s -> %s\n", state, d)
	s := readPublishState()
	switch {
	case s.LastPublish.IsZero():
		fmt.Fprintln(out, "publish: never published")
	default:
		fmt.Fprintf(out, "publish: last %s (%s ago, %s)\n", s.LastPublish.Local().Format("2006-01-02 15:04"), nowFn().Sub(s.LastPublish).Round(time.Minute), humanBytes(s.LastSize))
	}
	if s.LastError != "" {
		fmt.Fprintf(out, "publish: WARNING last attempt failed: %s\n", s.LastError)
	}
	if s.BackupSkipped != "" {
		fmt.Fprintf(out, "publish: WARNING the replica replaced by the last publish was not kept as a backup: %s\n", s.BackupSkipped)
	}
	doctorBackups(cfg, d, out)
	if lk, err := filelock.Try(filepath.Join(filepath.Dir(dbPath()), "publish-wait.lock")); err != nil {
		fmt.Fprintln(out, "publish: a waiter is running")
	} else {
		lk.Release()
	}
}

// ---- reading replicas as peers ----

func readManifest(dbFile string) (manifest, bool) {
	var m manifest
	b, err := os.ReadFile(filepath.Join(filepath.Dir(dbFile), manifestName))
	if err != nil || json.Unmarshal(b, &m) != nil || m.Format != manifestFmt {
		return m, false
	}
	return m, true
}

// verifiedPeers is a cache of replicas whose SHA-256 matched their manifest,
// so a 2 GB file is hashed once per publish, not on every search.
type verifiedEntry struct {
	Size   int64  `json:"size"`
	MTime  int64  `json:"mtime"`
	SHA256 string `json:"sha256"`
}

func verifiedPath() string {
	d, err := keys.Dir()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(d), "peers-verified.json")
}

// checkPeer decides whether a peer archive can be read. A file without a
// manifest is read as before. A replica with a manifest is read only when its
// size and SHA-256 match the manifest: otherwise it is still being written or
// synced. name is the manifest's machine name when there is one.
func checkPeer(p paths.Peer) (name string, ok bool, why string) {
	m, has := readManifest(p.Path)
	if !has {
		return p.Name, true, ""
	}
	name = p.Name
	if m.Machine != "" {
		name = m.Machine
	}
	ok, why = matchesManifest(p.Path, m)
	return name, ok, why
}

// matchesManifest reports whether the file at path has the size and SHA-256
// its manifest m gives.
func matchesManifest(path string, m manifest) (ok bool, why string) {
	fi, err := os.Stat(path)
	if err != nil {
		return false, err.Error()
	}
	if fi.Size() != m.Size {
		return false, fmt.Sprintf("size %d does not match its manifest (%d): still syncing?", fi.Size(), m.Size)
	}
	cache := map[string]verifiedEntry{}
	vp := verifiedPath()
	if vp != "" {
		if b, err := os.ReadFile(vp); err == nil {
			json.Unmarshal(b, &cache)
		}
	}
	e, hit := cache[path]
	if hit && e.Size == fi.Size() && e.MTime == fi.ModTime().UnixNano() && e.SHA256 == m.SHA256 {
		return true, ""
	}
	sum, err := fileSHA256(path)
	if err != nil {
		return false, err.Error()
	}
	if sum != m.SHA256 {
		return false, "content does not match its manifest: still syncing?"
	}
	if vp != "" {
		cache[path] = verifiedEntry{fi.Size(), fi.ModTime().UnixNano(), sum}
		if b, err := json.MarshalIndent(cache, "", "  "); err == nil {
			os.MkdirAll(filepath.Dir(vp), 0o700)
			writeFileAtomic(vp, append(b, '\n'), 0o600)
		}
	}
	return true, ""
}

// usablePeers keeps the peers that can be read, named by their manifest, and
// notes the others on errw. A replica that cannot be read is replaced by the
// newest kept copy of it that can, when its machine keeps any.
func usablePeers(peers []paths.Peer, label string, errw io.Writer) []paths.Peer {
	var out []paths.Peer
	for _, p := range peers {
		name, ok, why := checkPeer(p)
		if !ok {
			if copyPath, day, found := keptCopyFor(p.Path); found {
				fmt.Fprintf(errw, "%s: peer %s (%s): %s; reading its copy of %s instead (%s)\n", label, name, p.Path, why, day, copyPath)
				out = append(out, paths.Peer{Name: name, Path: copyPath})
				continue
			}
			fmt.Fprintf(errw, "%s: skipping peer %s (%s): %s\n", label, name, p.Path, why)
			continue
		}
		out = append(out, paths.Peer{Name: name, Path: p.Path})
	}
	return out
}
