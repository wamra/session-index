package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/filelock"
	"github.com/wamra/session-index/internal/keys"
	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/zst"
)

// Multi-process stress tests: many hook-style ingests of growing transcripts,
// searches and maintenance commands run as separate OS processes against one
// scratch archive while processes are killed at random (Process.Kill:
// SIGKILL on Unix, TerminateProcess on Windows). Afterwards a catch-up
// ingest runs and the archive must pass integrity_check and the FTS5
// integrity checks, and records must hold exactly the lines of the fixture
// transcripts: none lost, none duplicated, none rewritten.
//
// A normal `go test` runs a short window per scenario (skipped with -short).
// SI_STRESS_LONG=1 runs the long mode (more processes, a 5-minute window set
// by SI_STRESS_SECS, encrypt and decrypt under load). SI_STRESS_SEED replays
// a seed; SI_STRESS_KEEP=DIR keeps the scratch folder (archive, logs) there.

type stressMode struct {
	name        string
	window      time.Duration
	sessions    int // main transcripts; every second one also has a subagent transcript
	hookWorkers int // parallel hook processes
	searchers   int
	killMean    time.Duration // mean time between kills
	maintEvery  time.Duration
	convert     bool // encrypt and decrypt during the window
	minKills    int
}

func stressModeFromEnv(t *testing.T) stressMode {
	t.Helper()
	if os.Getenv("SI_STRESS_LONG") != "" {
		secs, _ := strconv.Atoi(os.Getenv("SI_STRESS_SECS"))
		if secs <= 0 {
			secs = 300
		}
		return stressMode{name: "long", window: time.Duration(secs) * time.Second, sessions: 16, hookWorkers: 16,
			searchers: 4, killMean: 100 * time.Millisecond, maintEvery: 3 * time.Second, convert: true, minKills: secs}
	}
	if testing.Short() {
		t.Skip("-short; the stress tests start many processes")
	}
	return stressMode{name: "short", window: 10 * time.Second, sessions: 6, hookWorkers: 6,
		searchers: 2, killMean: 150 * time.Millisecond, maintEvery: 2 * time.Second, minKills: 10}
}

func TestStressPlaintext(t *testing.T) { runStress(t, stressModeFromEnv(t), false) }

func TestStressEncrypted(t *testing.T) { runStress(t, stressModeFromEnv(t), true) }

// corruptRE matches what a damaged archive, a crashed process or a failing
// statement (SQL logic error) prints.
var corruptRE = regexp.MustCompile(`(?i)malformed|not a database|SQLITE_CORRUPT|SQLITE_PROTOCOL|disk I/O error|SQL logic error|panic|fatal error`)

// ckptIORE is the one line a writer prints when its exit-time WAL checkpoint
// fails. The checkpoint is best effort: the data stays in the -wal.
var ckptIORE = regexp.MustCompile(`(?m)^session-index: wal checkpoint: sqlite3: disk I/O error\r?$`)

type stressProc struct {
	cmd    *exec.Cmd
	role   string
	log    string
	killed bool
}

type stressRun struct {
	t *testing.T
	// tolerateCkptIO lets a process print the exit-time checkpoint failure
	// (ckptIORE) seen on Windows when other processes have the archive open;
	// each one is counted. Any other "disk I/O error" still fails the run.
	tolerateCkptIO bool
	seed           int64
	rmu            sync.Mutex
	rng            *rand.Rand
	dir            string // scratch
	root           string // transcripts root
	db             string
	pids           string
	logs           string
	pub            string
	self           string
	env            []string
	words          []string
	files          []*fixtureFile
	hooks          [][]string // per main transcript: hook input files (Stop, SubagentStop, SessionEnd)
	mu             sync.Mutex
	procs          map[int]*stressProc
	seq            int
	fails          []string
	counts         map[string]int
	kills          atomic.Int64
}

func (r *stressRun) intn(n int) int {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	return r.rng.Intn(n)
}

func (r *stressRun) expDuration(mean time.Duration) time.Duration {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	return time.Duration(r.rng.ExpFloat64() * float64(mean))
}

func (r *stressRun) count(key string, n int) {
	r.mu.Lock()
	r.counts[key] += n
	r.mu.Unlock()
}

func (r *stressRun) fail(format string, a ...any) {
	r.mu.Lock()
	if len(r.fails) < 30 {
		r.fails = append(r.fails, fmt.Sprintf(format, a...))
	}
	r.mu.Unlock()
}

// fakeEmbedder answers like a local Ollama: the model list, embeddings of
// dims floats derived from the text, and chat (summaries).
func fakeEmbedder(t *testing.T, dims int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags", "/api/ps":
			fmt.Fprint(w, `{"models":[{"name":"embeddinggemma:latest","model":"embeddinggemma:latest"},{"name":"gemma4:e4b","model":"gemma4:e4b"}]}`)
		case "/api/embed":
			var req struct {
				Input []string `json:"input"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			vs := make([][]float32, len(req.Input))
			for i, s := range req.Input {
				v := make([]float32, dims)
				for j := 0; j < len(s); j++ {
					v[(j+int(s[j]))%dims] += 1
				}
				v[0] += 1
				vs[i] = v
			}
			json.NewEncoder(w).Encode(map[string]any{"embeddings": vs})
		case "/api/chat":
			fmt.Fprint(w, `{"message":{"content":"A short summary of the output."}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newStressRun prepares the scratch folder, the environment of the children
// (and of this process, for the in-process steps) and the fixture files.
func newStressRun(t *testing.T, sessions, dims int) *stressRun {
	t.Helper()
	seed := time.Now().UnixNano()
	if s := os.Getenv("SI_STRESS_SEED"); s != "" {
		seed, _ = strconv.ParseInt(s, 10, 64)
	}
	dir := t.TempDir()
	if k := os.Getenv("SI_STRESS_KEEP"); k != "" {
		dir = filepath.Join(k, fmt.Sprintf("%s-%d", t.Name(), seed))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := &stressRun{t: t, seed: seed, rng: rand.New(rand.NewSource(seed)), dir: dir, self: self,
		root: filepath.Join(dir, "home", ".claude", "projects"), db: filepath.Join(dir, "archive", "archive.sqlite"),
		pids: filepath.Join(dir, "pids"), logs: filepath.Join(dir, "logs"), pub: filepath.Join(dir, "replica"),
		procs: map[int]*stressProc{}, counts: map[string]int{},
		words: []string{"zebrafish", "okapi", "quokka", "narwhal", "axolotl", "pangolin", "capybara", "tapir"}}
	for _, d := range []string{r.root, filepath.Dir(r.db), r.pids, r.logs} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	srv := fakeEmbedder(t, dims)
	cfg := filepath.Join(dir, "config.json")
	js, _ := json.Marshal(map[string]any{"embed": map[string]any{"dims": dims}, "paths": map[string]any{"publish": filepath.ToSlash(r.pub)}})
	if err := os.WriteFile(cfg, js, 0o600); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{
		"HOME": filepath.Join(dir, "home"), "USERPROFILE": filepath.Join(dir, "home"),
		"SESSION_INDEX_DB": r.db, "SESSION_INDEX_ROOT": r.root, "SESSION_INDEX_CONFIG": cfg,
		"SESSION_INDEX_OLLAMA": srv.URL, "SESSION_INDEX_KEY_DIR": filepath.Join(dir, "keys"),
		"SESSION_INDEX_PEERS": filepath.Join(dir, "no-peers.sqlite"),
	}
	for k, v := range vars {
		t.Setenv(k, v)
	}
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if _, ours := vars[k]; ours || strings.HasPrefix(k, "SESSION_INDEX_") || strings.HasPrefix(k, "SESSION_ARCHIVE_") || strings.HasPrefix(k, "SI_STRESS_") {
			continue
		}
		r.env = append(r.env, kv)
	}
	for k, v := range vars {
		r.env = append(r.env, k+"="+v)
	}
	r.env = append(r.env, stressChildEnv+"=1", stressScratchEnv+"="+dir, stressPidsEnv+"="+r.pids)

	for i := 0; i < sessions; i++ {
		sid := fmt.Sprintf("%08d-0000-4000-8000-%012d", i, seed%1000000000000)
		slug := fmt.Sprintf("-w-proj%d", i%3)
		main := &fixtureFile{path: filepath.Join(r.root, slug, sid+".jsonl"), sid: sid, tag: fmt.Sprintf("m%d", i)}
		r.files = append(r.files, main)
		var hooks []string
		for _, ev := range []string{"Stop", "SubagentStop", "SessionEnd"} {
			p := filepath.Join(dir, "hooks", fmt.Sprintf("%d-%s.json", i, ev))
			os.MkdirAll(filepath.Dir(p), 0o700)
			b, _ := json.Marshal(map[string]string{"session_id": sid, "transcript_path": main.path, "hook_event_name": ev})
			if err := os.WriteFile(p, b, 0o600); err != nil {
				t.Fatal(err)
			}
			hooks = append(hooks, p)
		}
		r.hooks = append(r.hooks, hooks)
		if i%2 == 1 {
			r.files = append(r.files, &fixtureFile{path: filepath.Join(r.root, slug, sid, "subagents", fmt.Sprintf("agent-a%d.jsonl", i)), sid: sid, tag: fmt.Sprintf("s%d", i), sidechain: true})
		}
	}
	for _, f := range r.files {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := f.grow(r, 2, false); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(r.killDetached) // also after a t.Fatal, so no process holds the scratch folder
	t.Logf("seed %d (replay with SI_STRESS_SEED=%d); scratch %s", seed, seed, dir)
	return r
}

// fixtureFile is a transcript that grows during the run. lines holds every
// complete line written (without the newline); pending is a line of which
// only the first pendingN bytes are on disk yet.
type fixtureFile struct {
	mu        sync.Mutex
	path, sid string
	tag       string
	sidechain bool
	lines     [][]byte
	pending   []byte
	pendingN  int
}

func (f *fixtureFile) makeLine(r *stressRun, n int) []byte {
	word := r.words[r.intn(len(r.words))]
	ts := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(n) * time.Second).Format(time.RFC3339)
	uuid := fmt.Sprintf("%s-%s-%d", f.sid[:8], f.tag, n)
	text := fmt.Sprintf("Stress line %d of %s about the %s migration; %s", n, f.tag, word, strings.Repeat("filler words for a longer chunk ", 1+r.intn(12)))
	m := map[string]any{"uuid": uuid, "sessionId": f.sid, "timestamp": ts, "cwd": "/w"}
	if f.sidechain {
		m["isSidechain"] = true
	}
	switch {
	case n%2 == 1:
		m["type"] = "user"
		m["message"] = map[string]any{"role": "user", "content": text}
	case n%6 == 0:
		m["type"] = "assistant"
		m["message"] = map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": text},
			map[string]any{"type": "tool_use", "id": "tu-" + uuid, "name": "Bash", "input": map[string]any{"command": "grep -r " + word + " ."}},
		}}
	default:
		m["type"] = "assistant"
		m["message"] = map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": text}}}
	}
	b, _ := json.Marshal(m)
	return b
}

// grow finishes a pending line, appends n complete lines and, when partial,
// may leave the first part of one more line on disk, as a transcript does
// while it is being written.
func (f *fixtureFile) grow(r *stressRun, n int, partial bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	fh, err := os.OpenFile(f.path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer fh.Close()
	var buf []byte
	if f.pending != nil {
		buf = append(buf, f.pending[f.pendingN:]...)
		buf = append(buf, '\n')
		f.lines = append(f.lines, f.pending)
		f.pending = nil
	}
	for i := 0; i < n; i++ {
		l := f.makeLine(r, len(f.lines)+1)
		buf = append(append(buf, l...), '\n')
		f.lines = append(f.lines, l)
	}
	if partial && r.intn(3) == 0 {
		l := f.makeLine(r, len(f.lines)+1)
		f.pending, f.pendingN = l, 1+r.intn(len(l)-1)
		buf = append(buf, l[:f.pendingN]...)
	}
	_, err = fh.Write(buf)
	return err
}

// spawn starts a child running the command line with args; its output goes
// to a log file, its standard input comes from stdinPath (a file, so a hook
// never waits on a pipe).
func (r *stressRun) spawn(role, stdinPath string, args ...string) (*stressProc, error) {
	return r.spawnEnv(role, stdinPath, nil, args...)
}

// spawnEnv is spawn with extra environment variables.
func (r *stressRun) spawnEnv(role, stdinPath string, extra []string, args ...string) (*stressProc, error) {
	r.mu.Lock()
	r.seq++
	n := r.seq
	r.mu.Unlock()
	logPath := filepath.Join(r.logs, fmt.Sprintf("%05d-%s.log", n, role))
	lf, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	defer lf.Close()
	cmd := exec.Command(r.self, args...)
	cmd.Env = append(append([]string{}, r.env...), extra...)
	cmd.Stdout, cmd.Stderr = lf, lf
	if stdinPath != "" {
		in, err := os.Open(stdinPath)
		if err != nil {
			return nil, err
		}
		defer in.Close()
		cmd.Stdin = in
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &stressProc{cmd: cmd, role: role, log: logPath}
	r.mu.Lock()
	r.procs[cmd.Process.Pid] = p
	r.mu.Unlock()
	return p, nil
}

// wait waits for p and checks its output. It returns the exit code (-1 when
// it was killed) and the output.
func (r *stressRun) wait(p *stressProc) (int, string) {
	err, abandoned := waitKilledBounded(r, p)
	if abandoned {
		r.count(p.role+" killed but never exited (abandoned)", 1)
	}
	r.mu.Lock()
	delete(r.procs, p.cmd.Process.Pid)
	killed := p.killed
	r.mu.Unlock()
	b, _ := os.ReadFile(p.log)
	out := string(b)
	chk := out
	if r.tolerateCkptIO {
		chk = ckptIORE.ReplaceAllString(out, "")
		if chk != out {
			r.count("checkpoint I/O errors tolerated", 1)
		}
	}
	if m := corruptRE.FindString(chk); m != "" {
		r.fail("%s (killed=%v) printed %q: %s", p.role, killed, m, tail(out, 600))
	}
	r.count(p.role+" runs", 1)
	if killed {
		r.count(p.role+" killed", 1)
		return -1, out
	}
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		r.fail("%s: wait: %v", p.role, err)
	}
	if code != 0 {
		r.count(fmt.Sprintf("%s exit %d", p.role, code), 1)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "database is locked") || strings.Contains(l, "busy") {
			r.count(p.role+" busy lines", 1)
		}
	}
	// A hook's error lines, and the output of any other failed command, must
	// be one of the expected kinds; anything else fails the run.
	var msgs []string
	if p.role == "hook" {
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, "session-index:") || strings.HasPrefix(l, "open archive:") {
				msgs = append(msgs, l)
			}
		}
	} else if code != 0 {
		msgs = append(msgs, out)
	}
	for _, m := range msgs {
		if k := expectedFailure(p.role, m); k != "" {
			r.count(p.role+" expected failure: "+k, 1)
		} else {
			r.fail("%s exit %d: unexpected output: %s", p.role, code, tail(m, 400))
		}
	}
	return code, out
}

// expectedFailure names the kind of an expected failure message of role, or
// returns "" for an unexpected one.
func expectedFailure(role, msg string) string {
	switch {
	case strings.Contains(msg, "database is locked"), strings.Contains(msg, "busy"):
		return "locked or busy"
	case strings.Contains(msg, ".migrating exists"), strings.Contains(msg, "being encrypted or decrypted"):
		return "encrypt or decrypt running or interrupted"
	case role == "search" && strings.Contains(msg, " lacks "):
		return "archive still being created (a read never completes it)"
	case role == "search" && (strings.Contains(msg, "no archive") || strings.Contains(msg, "searching the peer archives only")):
		return "no own archive yet (a read never creates it), peers only or none usable"
	case strings.Contains(msg, "embed running, retry"), strings.Contains(msg, "already running"):
		return "another instance running"
	case role == "doctor":
		return "doctor warnings"
	case (role == "encrypt" || role == "decrypt") && (strings.Contains(msg, "sole access") || strings.Contains(msg, "still open") || strings.Contains(msg, "in use")):
		return "no sole access"
	}
	return ""
}

func tail(s string, n int) string {
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

// detached lists the processes alive in the pid folder that this process
// did not start itself (the detached embeds of hooks).
func (r *stressRun) detached() []int {
	ents, _ := os.ReadDir(r.pids)
	r.mu.Lock()
	direct := map[int]bool{}
	for pid := range r.procs {
		direct[pid] = true
	}
	r.mu.Unlock()
	var alive []int
	for _, e := range ents {
		pid, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ".pid"))
		if err != nil || direct[pid] {
			continue
		}
		p := filepath.Join(r.pids, e.Name())
		lk, err := filelock.Try(p)
		if err == nil {
			lk.Release()
			// unlocked: dead, unless it was created a moment ago and not locked yet
			if fi, err := os.Stat(p); err == nil && time.Since(fi.ModTime()) > 2*time.Second {
				os.Remove(p)
			}
			continue
		}
		if errors.Is(err, filelock.ErrLocked) {
			alive = append(alive, pid)
		}
	}
	return alive
}

func killPid(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer p.Release()
	return p.Kill() == nil
}

// killOne kills one running process, chosen at random among the direct
// children and the detached ones.
func (r *stressRun) killOne() {
	det := r.detached()
	r.mu.Lock()
	var cands []*stressProc
	for _, p := range r.procs {
		if !p.killed {
			cands = append(cands, p)
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].cmd.Process.Pid < cands[j].cmd.Process.Pid })
	r.mu.Unlock()
	total := len(cands) + len(det)
	if total == 0 {
		return
	}
	i := r.intn(total)
	if i >= len(cands) {
		if killPid(det[i-len(cands)]) {
			r.kills.Add(1)
			r.count("detached killed", 1)
		}
		return
	}
	p := cands[i]
	r.mu.Lock()
	if _, ok := r.procs[p.cmd.Process.Pid]; ok && !p.killed && p.cmd.Process.Kill() == nil {
		p.killed = true
		r.kills.Add(1)
	}
	r.mu.Unlock()
}

// killDetached kills every detached process and waits until none is left:
// three empty scans in a row (a process started a moment ago may not have
// written its pid file yet) and embed.lock free.
func (r *stressRun) killDetached() {
	deadline := time.Now().Add(30 * time.Second)
	empty := 0
	for time.Now().Before(deadline) {
		det := r.detached()
		for _, pid := range det {
			killPid(pid)
		}
		if len(det) == 0 {
			empty++
		} else {
			empty = 0
		}
		if empty >= 3 {
			lk, err := filelock.Try(filepath.Join(filepath.Dir(r.db), "embed.lock"))
			if err == nil {
				lk.Release()
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	r.fail("detached processes still alive after 30 s: %v", r.detached())
}

// catchUpEmbed runs embed until it reports nothing pending.
func (r *stressRun) catchUpEmbed() {
	out := ""
	for i := 0; i < 5; i++ {
		p, err := r.spawn("catchup-embed", "", "embed")
		if err != nil {
			r.fail("start embed: %v", err)
			return
		}
		var code int
		code, out = r.wait(p)
		if code != 0 {
			r.fail("catch-up embed: exit %d: %s", code, tail(out, 600))
			return
		}
		if strings.Contains(out, "\n0 chunks pending") || strings.HasPrefix(out, "0 chunks pending") {
			return
		}
		r.killDetached()
	}
	r.fail("catch-up embed left chunks pending: %s", tail(out, 400))
}

func runStress(t *testing.T, mode stressMode, encrypted bool) {
	r := newStressRun(t, mode.sessions, 768)
	started := time.Now()
	old := kdfParams
	kdfParams = keys.Params{Time: 1, MemoryKiB: 64, Threads: 1}
	defer func() { kdfParams = old; stdin = os.Stdin }()
	if encrypted {
		if code, _, e := runWith(t, testPass+"\n", "encrypt"); code != 0 {
			t.Fatalf("encrypt: %d %s", code, e)
		}
	}
	if code, _, e := runWith(t, testPass+"\n", "publish", "init"); code != 0 {
		t.Fatalf("publish init: %d %s", code, e)
	}
	passFile := filepath.Join(r.dir, "pass.txt")
	os.WriteFile(passFile, []byte(testPass+"\n"), 0o600)
	wantState := store.FilePlain
	if encrypted {
		wantState = store.FileOpaque
	}
	if encrypted {
		// encrypt before the first archive leaves a key; the first open
		// creates the archive encrypted
		st, err := store.Open(r.db)
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
		if s, err := store.Sniff(r.db); err != nil || s != wantState {
			t.Fatalf("the archive is not encrypted before the run: %v %v", s, err)
		}
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	stopped := func() bool {
		select {
		case <-stop:
			return true
		default:
			return false
		}
	}
	sleep := func(d time.Duration) bool {
		select {
		case <-stop:
			return false
		case <-time.After(d):
			return true
		}
	}
	// transcripts grow
	wg.Add(1)
	go func() {
		defer wg.Done()
		for sleep(time.Duration(10+r.intn(40)) * time.Millisecond) {
			f := r.files[r.intn(len(r.files))]
			if err := f.grow(r, 1+r.intn(3), true); err != nil {
				r.fail("grow %s: %v", f.path, err)
			}
		}
	}()
	// hooks, killed at Claude Code's 10 s hook limit at the latest
	for w := 0; w < mode.hookWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stopped() {
				s := r.intn(len(r.hooks))
				p, err := r.spawn("hook", r.hooks[s][r.intn(3)], "ingest", "--stdin-hook", "--embed")
				if err != nil {
					r.fail("start hook: %v", err)
					return
				}
				limit := time.AfterFunc(10*time.Second, func() {
					r.mu.Lock()
					if !p.killed && p.cmd.Process.Kill() == nil {
						p.killed = true
						r.counts["hook timeouts"]++
					}
					r.mu.Unlock()
				})
				code, _ := r.wait(p)
				limit.Stop()
				if code > 0 {
					r.fail("a hook exited %d (hooks must always exit 0)", code)
				}
			}
		}()
	}
	// searches
	for w := 0; w < mode.searchers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			modes := []string{"fts", "hybrid", "vector", "auto"}
			for !stopped() {
				p, err := r.spawn("search", "", "search", r.words[r.intn(len(r.words))], "--mode", modes[r.intn(len(modes))], "--json", "--k", "5")
				if err != nil {
					r.fail("start search: %v", err)
					return
				}
				r.wait(p)
			}
		}()
	}
	// maintenance
	wg.Add(1)
	go func() {
		defer wg.Done()
		jobs := [][]string{{"vacuum"}, {"repair"}, {"publish"}, {"doctor"}, {"embed"}}
		enc := encrypted
		for sleep(mode.maintEvery) {
			args, in := jobs[r.intn(len(jobs))], ""
			if mode.convert && r.intn(3) == 0 {
				if enc {
					args = []string{"decrypt", "--wait", "5s"}
				} else {
					args, in = []string{"encrypt", "--wait", "5s"}, passFile
				}
			}
			p, err := r.spawn(args[0], in, args...)
			if err != nil {
				r.fail("start %s: %v", args[0], err)
				return
			}
			if code, _ := r.wait(p); code == 0 && (args[0] == "encrypt" || args[0] == "decrypt") {
				enc = args[0] == "encrypt"
			}
		}
	}()
	// kills
	wg.Add(1)
	go func() {
		defer wg.Done()
		for sleep(r.expDuration(mode.killMean)) {
			r.killOne()
		}
	}()

	time.Sleep(mode.window)
	close(stop)
	wg.Wait()
	r.killDetached()
	window := time.Since(started)

	// An interrupted encrypt or decrypt is finished or undone by --recover,
	// as the user would be told to run.
	if _, err := os.Stat(store.MarkerPath(r.db)); err == nil {
		r.count("interrupted conversions recovered", 1)
		p, _ := r.spawn("recover", passFile, "encrypt", "--recover")
		if code, out := r.wait(p); code != 0 {
			r.fail("encrypt --recover: %d %s", code, tail(out, 400))
		}
	}
	for _, f := range r.files {
		f.grow(r, 0, false) // finish pending lines
	}
	hookLines := r.countRecords()

	// catch-up: what the next hook or sweep would do, with nothing killed
	for _, f := range r.files {
		p, err := r.spawn("catchup", "", "ingest", "--transcript", f.path)
		if err != nil {
			t.Fatal(err)
		}
		if code, out := r.wait(p); code != 0 {
			r.fail("catch-up ingest of %s: exit %d: %s", f.path, code, tail(out, 600))
		}
	}
	r.catchUpEmbed()

	if !mode.convert {
		if s, err := store.Sniff(r.db); err != nil || s != wantState {
			r.fail("archive file state %v after the run, want %v (%v)", s, wantState, err)
		}
	}
	r.verify(true)
	r.verifyReplica()
	total := 0
	for _, f := range r.files {
		total += len(f.lines)
	}
	r.mu.Lock()
	keys := make([]string, 0, len(r.counts))
	for k := range r.counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&sb, " %s=%d", k, r.counts[k])
	}
	hooksRun := r.counts["hook runs"]
	r.mu.Unlock()
	t.Logf("%s mode, encrypted=%v: window %s, total %s; %d kills; %d fixture lines, %d archived by hooks before the catch-up;%s",
		mode.name, encrypted, window.Round(time.Millisecond), time.Since(started).Round(time.Millisecond), r.kills.Load(), total, hookLines, sb.String())
	if int(r.kills.Load()) < mode.minKills {
		r.fail("only %d kills landed, want at least %d", r.kills.Load(), mode.minKills)
	}
	if hooksRun < mode.hookWorkers*3 || hookLines == 0 {
		r.fail("too little load: %d hook runs, %d lines archived by hooks", hooksRun, hookLines)
	}
	r.report()
}

func (r *stressRun) report() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.fails {
		r.t.Error(f)
	}
	if len(r.fails) > 0 {
		r.t.Logf("seed %d; logs in %s (set SI_STRESS_KEEP=DIR to keep them)", r.seed, r.logs)
	}
}

func (r *stressRun) countRecords() int {
	st, err := store.OpenReadOnly(r.db)
	if err != nil {
		r.fail("open read-only before the catch-up: %v", err)
		return 0
	}
	defer st.Close()
	var n int
	if err := st.DB().QueryRow(`SELECT count(*) FROM records`).Scan(&n); err != nil {
		r.fail("count records: %v", err)
	}
	return n
}

// verify checks the archive after the run; with embedded, also that every
// chunk has its vector.
func (r *stressRun) verify(embedded bool) {
	ctx := context.Background()
	st, err := store.Open(r.db)
	if err != nil {
		r.fail("open the archive after the run: %v", err)
		return
	}
	defer st.Close()
	db := st.DB()
	var ic string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&ic); err != nil || ic != "ok" {
		r.fail("integrity_check: %q %v", ic, err)
	}
	fts, err := store.FTSTables(ctx, db)
	if err != nil {
		r.fail("list FTS tables: %v", err)
	}
	for _, tbl := range fts {
		if err := store.FTSCommand(ctx, db, tbl, "integrity-check"); err != nil {
			r.fail("FTS integrity-check %s: %v", tbl, err)
		}
	}
	total := 0
	for _, f := range r.files {
		total += len(f.lines)
		r.verifyFile(st, f)
	}
	var n, sup int
	db.QueryRow(`SELECT count(*), COALESCE(sum(superseded != 0), 0) FROM records`).Scan(&n, &sup)
	if n != total || sup != 0 {
		r.fail("records: %d rows (%d superseded), the fixtures have %d lines", n, sup, total)
	}
	if !embedded {
		return
	}
	var chunks, pending, vecs, orphans int
	db.QueryRow(`SELECT count(*) FROM chunks`).Scan(&chunks)
	db.QueryRow(`SELECT count(*) FROM chunks WHERE embedded_at IS NULL OR embedded_at = 'failed'`).Scan(&pending)
	db.QueryRow(`SELECT count(*) FROM chunk_vec`).Scan(&vecs)
	db.QueryRow(`SELECT count(*) FROM chunk_vec WHERE id NOT IN (SELECT id FROM chunks)`).Scan(&orphans)
	if chunks == 0 || pending != 0 || vecs != chunks || orphans != 0 {
		r.fail("vectors: %d chunks, %d not embedded, %d vectors, %d without a chunk", chunks, pending, vecs, orphans)
	}
	var ftsRows int
	db.QueryRow(`SELECT count(*) FROM chunk_fts WHERE chunk_fts MATCH ?`, `"migration"`).Scan(&ftsRows)
	if ftsRows == 0 {
		r.fail("chunk_fts finds nothing for a word on every line")
	}
}

// verifyFile checks that the archive holds exactly the lines of f, in order,
// at the right byte offsets.
func (r *stressRun) verifyFile(st *store.Store, f *fixtureFile) {
	rows, err := st.DB().Query(`SELECT r.line_no, r.byte_off, r.byte_len, r.raw, r.superseded FROM records r JOIN files f ON f.id = r.file_id WHERE f.path = ? ORDER BY r.line_no`, f.path)
	if err != nil {
		r.fail("read records of %s: %v", f.path, err)
		return
	}
	defer rows.Close()
	i := 0
	var off int64
	for rows.Next() {
		var lineNo, byteOff, byteLen int64
		var raw []byte
		var sup int
		if err := rows.Scan(&lineNo, &byteOff, &byteLen, &raw, &sup); err != nil {
			r.fail("scan %s: %v", f.path, err)
			return
		}
		if i >= len(f.lines) {
			r.fail("%s: record line %d beyond the %d lines written", f.path, lineNo, len(f.lines))
			return
		}
		want := f.lines[i]
		got, err := zst.Decompress(raw)
		if err != nil || string(got) != string(want) || lineNo != int64(i+1) || byteOff != off || byteLen != int64(len(want)+1) || sup != 0 {
			r.fail("%s line %d: stored line_no=%d off=%d/%d len=%d superseded=%d err=%v match=%v", f.path, i+1, lineNo, byteOff, off, byteLen, sup, err, string(got) == string(want))
			return
		}
		off += int64(len(want) + 1)
		i++
	}
	if err := rows.Err(); err != nil {
		r.fail("read records of %s: %v", f.path, err)
	}
	if i != len(f.lines) {
		r.fail("%s: %d records, %d lines written", f.path, i, len(f.lines))
	}
}

// verifyReplica checks the last published replica, when its manifest matches
// it: integrity_check, and every record is the fixture line it claims to be
// (a replica is a snapshot, so it may hold fewer lines).
func (r *stressRun) verifyReplica() {
	replica := filepath.Join(r.pub, replicaName)
	var m manifest
	b, err := os.ReadFile(filepath.Join(r.pub, manifestName))
	if err != nil || json.Unmarshal(b, &m) != nil {
		r.count("replica not checked", 1)
		return
	}
	if sum, err := fileSHA256(replica); err != nil || sum != m.SHA256 {
		r.count("replica not checked", 1)
		return
	}
	st, err := store.OpenReadOnly(replica)
	if err != nil {
		r.fail("open the published replica: %v", err)
		return
	}
	defer st.Close()
	var ic string
	if err := st.DB().QueryRow(`PRAGMA integrity_check`).Scan(&ic); err != nil || ic != "ok" {
		r.fail("replica integrity_check: %q %v", ic, err)
	}
	byPath := map[string]*fixtureFile{}
	for _, f := range r.files {
		byPath[f.path] = f
	}
	rows, err := st.DB().Query(`SELECT f.path, r.line_no, r.raw FROM records r JOIN files f ON f.id = r.file_id`)
	if err != nil {
		r.fail("read the replica: %v", err)
		return
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var path string
		var lineNo int
		var raw []byte
		if err := rows.Scan(&path, &lineNo, &raw); err != nil {
			r.fail("scan the replica: %v", err)
			return
		}
		f := byPath[path]
		got, err := zst.Decompress(raw)
		if f == nil || lineNo < 1 || lineNo > len(f.lines) || err != nil || string(got) != string(f.lines[lineNo-1]) {
			r.fail("replica record %s line %d is not the fixture line", path, lineNo)
			return
		}
		n++
	}
	r.count("replica records checked", n)
}

// killedExitGrace is how long a killed child may take to exit before wait
// stops waiting for it on Windows.
const killedExitGrace = 60 * time.Second

// waitKilledBounded is p.cmd.Wait with one exception. On the Windows ARM VM
// that runs the x64 build under emulation, a child that was killed can stay
// alive for good (one thread, almost no CPU, not even Stop-Process -Force
// removes it) and Wait never returns. Only the x64 build does this: the same
// tests built for ARM64 passed every run. Windows Defender is not the cause
// (excluding the test folder changed nothing), and killing a freshly started
// copy of the test binary at random times did not reproduce it, so the exact
// trigger is not established. The acknowledged data was complete in every run.
// So on Windows a killed child that has not exited killedExitGrace after its
// kill is abandoned (reported as killed). Anywhere else, or for a child nobody
// killed, it waits as before.
func waitKilledBounded(r *stressRun, p *stressProc) (err error, abandoned bool) {
	done := make(chan error, 1)
	go func() { done <- p.cmd.Wait() }()
	if runtime.GOOS != "windows" {
		return <-done, false
	}
	killed := func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return p.killed
	}
	return boundedWait(done, killed, killedExitGrace, time.Second)
}

// boundedWait returns what arrives on done, or (nil, true) once killed has
// reported true for longer than grace without anything arriving. It checks
// killed every tick.
func boundedWait(done <-chan error, killed func() bool, grace, tick time.Duration) (error, bool) {
	var killedAt time.Time
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case err := <-done:
			return err, false
		case <-t.C:
			if killed() && killedAt.IsZero() {
				killedAt = time.Now()
			}
			if !killedAt.IsZero() && time.Since(killedAt) > grace {
				return nil, true
			}
		}
	}
}
