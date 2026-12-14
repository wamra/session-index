package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Reusable steps for tests of the command line. A test reads as
// given (an archive in a known state), when (a command runs), then (exit
// code, standard output, standard error). Every step works in temp folders:
// the home folder, the archive, the transcript root, the config file and the
// key folder are all private to the test.

// Archive states of givenArchive.
const (
	archiveAbsent    = "absent"    // no archive file: nothing was ever ingested
	archiveEmpty     = "empty"     // an archive that a sweep of an empty root created
	archivePopulated = "populated" // an archive holding the session of seedRoot
)

// cliResult is what one run of the command line produced.
type cliResult struct {
	code     int
	out, err string
}

// givenArchive isolates the environment (see seedRoot) and brings the archive
// to the given state. It returns the transcript root and the archive path.
func givenArchive(t *testing.T, state string) (root, db string) {
	t.Helper()
	root, db = seedRoot(t)
	t.Setenv("SESSION_INDEX_KEY_DIR", filepath.Join(t.TempDir(), "keys"))
	t.Setenv("SESSION_INDEX_PEERS", filepath.Join(t.TempDir(), "none.sqlite"))
	switch state {
	case archiveAbsent:
	case archiveEmpty:
		if err := os.RemoveAll(filepath.Join(root, "proj")); err != nil {
			t.Fatal(err)
		}
		thenExit(t, whenRun(t, "sweep"), 0)
	case archivePopulated:
		thenExit(t, whenRun(t, "sweep"), 0)
	default:
		t.Fatalf("givenArchive: unknown state %q", state)
	}
	return root, db
}

// givenTranscript writes a transcript of the given lines for session sid in
// project folder proj under root and returns its path.
func givenTranscript(t *testing.T, root, proj, sid string, lines ...string) string {
	t.Helper()
	p := filepath.Join(root, proj, sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// userLine and assistantLine are one transcript line each, with plain text.
func userLine(sid, uuid, ts, text string) string {
	return fmt.Sprintf(`{"type":"user","uuid":%q,"sessionId":%q,"timestamp":%q,"cwd":"/w","message":{"role":"user","content":%q}}`, uuid, sid, ts, text)
}

func assistantLine(sid, uuid, ts, text string) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":%q,"sessionId":%q,"timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`, uuid, sid, ts, text)
}

// givenConfig writes body as the config file of the test's home folder
// (seedRoot or givenArchive must have run) and returns its path.
func givenConfig(t *testing.T, body string) string {
	t.Helper()
	p := configPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// whenRun runs the command line with args.
func whenRun(t *testing.T, args ...string) cliResult {
	t.Helper()
	code, out, e := runCLI(t, args...)
	return cliResult{code, out, e}
}

// whenRunWithInput runs the command line with input on standard input.
func whenRunWithInput(t *testing.T, input string, args ...string) cliResult {
	t.Helper()
	stdin = strings.NewReader(input)
	t.Cleanup(func() { stdin = os.Stdin })
	return whenRun(t, args...)
}

// thenExit fails unless the run ended with the wanted exit code.
func thenExit(t *testing.T, r cliResult, want int) {
	t.Helper()
	if r.code != want {
		t.Fatalf("exit code %d, want %d\nstdout: %s\nstderr: %s", r.code, want, r.out, r.err)
	}
}

// thenStdoutHas and thenStderrHas fail unless the stream holds every wanted text.
func thenStdoutHas(t *testing.T, r cliResult, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(r.out, w) {
			t.Fatalf("stdout lacks %q:\n%s\nstderr: %s", w, r.out, r.err)
		}
	}
}

func thenStderrHas(t *testing.T, r cliResult, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(r.err, w) {
			t.Fatalf("stderr lacks %q:\n%s", w, r.err)
		}
	}
}

// thenStdoutLacks fails if standard output holds any of the texts.
func thenStdoutLacks(t *testing.T, r cliResult, texts ...string) {
	t.Helper()
	for _, x := range texts {
		if strings.Contains(r.out, x) {
			t.Fatalf("stdout must not hold %q:\n%s", x, r.out)
		}
	}
}

// thenNoArchive fails if the archive file exists: a command that only reads
// must not create one.
func thenNoArchive(t *testing.T, db string) {
	t.Helper()
	if _, err := os.Stat(db); err == nil {
		t.Fatalf("%s exists; a read must not create the archive", db)
	}
}

// workSID is the session givenWorkSession archives.
const workSID = "33333333-3333-3333-3333-333333333333"

// givenWorkSession adds to root, in project folder "work", a session that
// edited /src/main.go (the edit succeeded) and made two API requests of one
// million input and one million output tokens each: msg_opus by the main
// thread on claude-opus-5-5 and msg_haiku by an Explore agent on
// claude-haiku-4-5. The session is titled "Okapi parser rename" and has six
// lines. It does not sweep.
func givenWorkSession(t *testing.T, root string) {
	t.Helper()
	req := func(uuid, msg, model, agent string) string {
		return fmt.Sprintf(`{"type":"assistant","uuid":%q,"sessionId":%q,"timestamp":"2026-01-02T10:00:00Z","attributionAgent":%q,"message":{"role":"assistant","id":%q,"model":%q,"usage":{"input_tokens":1000000,"output_tokens":1000000},"content":[{"type":"text","text":"working on the okapi parser"}]}}`,
			uuid, workSID, agent, msg, model)
	}
	givenTranscript(t, root, "work", workSID,
		userLine(workSID, "w1", "2026-01-02T09:59:00Z", "Rename the okapi parser entry point"),
		fmt.Sprintf(`{"type":"assistant","uuid":"w2","sessionId":%q,"timestamp":"2026-01-02T09:59:30Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Edit","input":{"file_path":"/src/main.go","old_string":"foo()","new_string":"barbaz()"}}]}}`, workSID),
		fmt.Sprintf(`{"type":"user","uuid":"w3","sessionId":%q,"timestamp":"2026-01-02T09:59:40Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"ok"}]}}`, workSID),
		req("w4", "msg_opus", "claude-opus-5-5", ""),
		req("w5", "msg_haiku", "claude-haiku-4-5", "Explore"),
		fmt.Sprintf(`{"type":"ai-title","aiTitle":"Okapi parser rename","sessionId":%q}`, workSID),
	)
}

// exitIs, stdoutHas and stderrHas are the checks of thenExit, thenStdoutHas
// and thenStderrHas as errors, for steps that cannot stop a test themselves
// (Gherkin steps).
func (r cliResult) exitIs(want int) error {
	if r.code != want {
		return fmt.Errorf("exit code %d, want %d\nstdout: %s\nstderr: %s", r.code, want, r.out, r.err)
	}
	return nil
}

func (r cliResult) stdoutHas(want string) error {
	if !strings.Contains(r.out, want) {
		return fmt.Errorf("stdout lacks %q:\n%s\nstderr: %s", want, r.out, r.err)
	}
	return nil
}

func (r cliResult) stderrHas(want string) error {
	if !strings.Contains(r.err, want) {
		return fmt.Errorf("stderr lacks %q:\n%s", want, r.err)
	}
	return nil
}
