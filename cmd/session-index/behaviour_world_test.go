package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
	"github.com/wamra/session-index/internal/filelock"
	"github.com/wamra/session-index/internal/metrics"
	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
)

// The world of the behaviour scenarios (features_behaviour/*.feature). One
// world exists at a time: the suite runs one scenario after another, and the
// world sets up a private home, archive, transcript root, config file and
// model server for each. The steps reuse the helpers of the other command-line
// tests, which take the suite's *testing.T; a step that fails returns an error
// so that godog reports it against its scenario.

// behaveWorld is the state of the scenario that is running.
type behaveWorld struct {
	t    *testing.T
	oll  *warmOllama // the fake model server (Ollama)
	root string      // the transcripts root
	last cliResult   // what the latest "I run" produced

	mu        sync.Mutex
	chatCode  int           // when not 0, every summarize request is answered with this HTTP status
	chatDelay time.Duration // how long a summarize request takes
	cancelled int           // summarize requests the client gave up on

	noted       int64  // the id remembered by "I note the id"
	spawned     int    // how often the detached embed was started
	spawnedFile string // what the fake program of the real spawn wrote
	spawnSays   string // what the fake program prints
	transcript  string // the path of the transcript of "a transcript to ingest"
	release     []func()
	savedSpawn  func(*store.Store) error
	savedSelf   func() (string, error)
	savedIn     io.Reader
}

var bw *behaveWorld

// newBehaveWorld isolates the environment for one scenario.
func newBehaveWorld(t *testing.T) *behaveWorld {
	t.Helper()
	w := &behaveWorld{t: t}
	w.root = seedAssetsFixture(t) // home, archive, root, a session with three items; Ollama is "down"
	t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(t.TempDir(), "keys"))
	t.Setenv("SESSION_INDEX_PEERS", filepath.Join(t.TempDir(), "none.sqlite"))
	useConfig(t, "")
	usePreset(t, "custom")
	provider.ResetPrepared()
	w.oll = newWarmOllama(t)
	w.oll.chat = w.chatHook
	t.Setenv("SESSION_INDEX_OLLAMA", w.oll.URL)
	w.savedSpawn, w.savedSelf, w.savedIn = spawnEmbed, selfPath, stdin
	spawnEmbed = func(*store.Store) error { w.spawned++; return nil }
	return w
}

// close puts back what the world replaced and lets go of what it holds.
func (w *behaveWorld) close() {
	for i := len(w.release) - 1; i >= 0; i-- {
		w.release[i]()
	}
	spawnEmbed, selfPath, stdin = w.savedSpawn, w.savedSelf, w.savedIn
	provider.ResetPrepared()
}

// chatHook answers the summarize requests the way the scenario says.
func (w *behaveWorld) chatHook(rw http.ResponseWriter, r *http.Request, _ []byte) bool {
	w.mu.Lock()
	code, delay := w.chatCode, w.chatDelay
	w.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			w.mu.Lock()
			w.cancelled++
			w.mu.Unlock()
			return true
		}
	}
	if code != 0 {
		rw.WriteHeader(code)
		fmt.Fprint(rw, `{"error":"refused"}`)
		return true
	}
	return false
}

// run runs the command line and keeps the result.
func (w *behaveWorld) run(args ...string) cliResult {
	code, out, e := run2(args)
	w.last = cliResult{code, out, e}
	return w.last
}

// count runs a count query against the archive.
func (w *behaveWorld) count(q string, args ...any) (int, error) {
	st, err := store.OpenReadOnly(dbPath())
	if err != nil {
		return 0, err
	}
	defer st.Close()
	var n int
	err = st.DB().QueryRow(q, args...).Scan(&n)
	return n, err
}

// exec runs a statement against the archive as its writer.
func (w *behaveWorld) exec(q string, args ...any) error {
	st, err := store.Open(dbPath())
	if err != nil {
		return err
	}
	defer st.Close()
	_, err = st.DB().Exec(q, args...)
	return err
}

// readDB opens the archive without migrating it.
func (w *behaveWorld) readDB() (*sql.DB, func(), error) {
	st, err := store.OpenReadOnly(dbPath())
	if err != nil {
		return nil, nil, err
	}
	return st.DB(), func() { st.Close() }, nil
}

// statusDoc runs `status --json` and returns the first index of the document.
func (w *behaveWorld) statusIndex() (map[string]any, error) {
	r := w.run("status", "--json")
	if r.code != 0 {
		return nil, fmt.Errorf("status --json exited %d: %s", r.code, r.err)
	}
	var doc struct {
		Indexes []map[string]any `json:"indexes"`
	}
	if err := json.Unmarshal([]byte(r.out), &doc); err != nil || len(doc.Indexes) == 0 {
		return nil, fmt.Errorf("status --json is not a status document (%v): %s", err, r.out)
	}
	return doc.Indexes[0], nil
}

// metricsSummary reads the metrics log beside the archive.
func (w *behaveWorld) metricsSummary() (metrics.Summary, error) {
	return metrics.Read(filepath.Dir(dbPath()))
}

// notWindows is the skip (godog.ErrSkip, not a failure) of a step that needs
// a shell script as a program.
func notWindows() error {
	if runtime.GOOS == "windows" {
		fmt.Fprintln(os.Stderr, "SKIP: a shell script cannot be the detached program on Windows")
		return godog.ErrSkip
	}
	return nil
}

// writeBinary adds a binary tool-result file to the session.
func (w *behaveWorld) writeBinary(name string) error {
	dir := filepath.Join(w.root, "proj", tsid, "tool-results")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), make([]byte, 64)...)
	return os.WriteFile(filepath.Join(dir, name), data, 0o644)
}

// editLines returns the transcript lines of n changed files in a new session.
func editLines(sid string, n int) []string {
	var lines []string
	lines = append(lines, userLine(sid, "x-u0", "2026-04-01T00:00:00Z", "Please change many files"))
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("tx%d", i)
		lines = append(lines,
			fmt.Sprintf(`{"type":"assistant","uuid":"x-a%d","sessionId":%q,"timestamp":"2026-04-01T00:%02d:01Z","message":{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":"Edit","input":{"file_path":"/src/f%d.go","old_string":"old%d()","new_string":"new%d()"}}]}}`, i, sid, i, id, i, i, i),
			fmt.Sprintf(`{"type":"user","uuid":"x-u%d","sessionId":%q,"timestamp":"2026-04-01T00:%02d:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":"ok"}]}}`, i+1, sid, i, id))
	}
	return lines
}

// waitFor polls cond for up to five seconds.
func waitFor(cond func() bool) bool {
	for i := 0; i < 100; i++ {
		if cond() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return cond()
}

var _ = context.Background
var _ = strings.Contains

// spawnedFile is where the fake program of the real spawn wrote what it saw:
// its arguments on the first line, the budget variable on the second.
func (w *behaveWorld) spawnedLines() []string {
	b, err := os.ReadFile(w.spawnedFile)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

func (w *behaveWorld) spawnedArgs() string {
	if l := w.spawnedLines(); len(l) > 0 {
		return l[0]
	}
	return ""
}

func (w *behaveWorld) spawnedBudget() string {
	if l := w.spawnedLines(); len(l) > 1 {
		return l[1]
	}
	return ""
}

// holdFileLock takes the lock file at path, as another run would, and returns
// the function that lets it go.
func holdFileLock(path string) (func(), error) {
	l, err := filelock.Try(path)
	if err != nil {
		return nil, err
	}
	return l.Release, nil
}

// execAll runs the statements one after another on one writer connection.
func (w *behaveWorld) execAll(stmts ...string) error {
	st, err := store.Open(dbPath())
	if err != nil {
		return err
	}
	defer st.Close()
	for _, q := range stmts {
		if _, err := st.DB().Exec(q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return st.Checkpoint()
}
