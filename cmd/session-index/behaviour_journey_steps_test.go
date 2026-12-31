package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cucumber/godog"
)

// Steps of the journey scenarios: a transcript that changes between runs,
// damaged inputs, a model server that answers wrongly, interrupted and
// concurrent runs, older archives, what status asks for at each stage
// (features_behaviour/transcript_lifecycle.feature and the files next to it).
// They share the world of behaviour_world_test.go; journeyState holds what
// only these steps need and is new for every scenario.

type journeyState struct {
	mu        sync.Mutex
	embedMode string // how the fake server answers an embed request ("" = properly)
	embedOK   int    // with "fail after", how many embed requests are still answered
	chatMode  string // how the fake server answers a summarize request ("" = properly)
	chatOK    int    // with "fail after", how many summarize requests are still answered
	embedWait time.Duration

	partial  string            // the half-written line, without its newline
	kept     []byte            // the copy of the transcript kept by "I keep a copy"
	counts   map[string]int    // the counts noted by "I note the archive's counts"
	extra    map[string]string // more transcripts, by name
	seq      int
	keptInfo os.FileInfo // the mode and mtime of the transcript when it was kept

	// w is the world of the scenario these hooks belong to. The fake server
	// outlives its scenario, so a late request must never reach the globals
	// bw and jw, which by then belong to another scenario or are nil.
	w *behaveWorld
}

var jw *journeyState

// transcriptPath is the main transcript of the session of the world.
func transcriptPath() string { return filepath.Join(bw.root, "proj", tsid+".jsonl") }

// wordLine is a complete assistant line that mentions word.
func wordLine(sid, word string) string {
	jw.seq++
	return fmt.Sprintf(`{"type":"assistant","uuid":"j-%d","sessionId":%q,"timestamp":"2026-03-05T00:00:%02dZ","message":{"role":"assistant","content":[{"type":"text","text":"The %s sighting was logged in the survey notes today."}]}}`, jw.seq, sid, jw.seq%60, word)
}

func appendTo(path, s string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(s); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// touchLater moves the file's mtime forward, so a rewrite of the same size is
// never mistaken for an unchanged file by a coarse clock.
func touchLater(path string) error {
	later := time.Now().Add(2 * time.Second)
	return os.Chtimes(path, later, later)
}

func journeySteps(sc *godog.ScenarioContext) {
	sc.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
		jw = &journeyState{extra: map[string]string{}, w: bw}
		bw.oll.embed = jw.embedHook
		bw.oll.chat = jw.chatHook
		return ctx, nil
	})
	sc.After(func(ctx context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		jw = nil
		return ctx, nil
	})

	// --- the transcript changes ---
	sc.Step(`^the transcript is left as it is$`, func() error { return nil })
	sc.Step(`^the transcript gets a new line about "([^"]+)"$`, func(word string) error {
		return appendTo(transcriptPath(), wordLine(tsid, word)+"\n")
	})
	sc.Step(`^the transcript gets a half-written line about "([^"]+)"$`, func(word string) error {
		jw.partial = wordLine(tsid, word)
		return appendTo(transcriptPath(), jw.partial)
	})
	sc.Step(`^the half-written line is finished$`, func() error { return appendTo(transcriptPath(), "\n") })
	sc.Step(`^the transcript is rewritten with one line about "([^"]+)"$`, func(word string) error {
		return os.WriteFile(transcriptPath(), []byte(wordLine(tsid, word)+"\n"), 0o644)
	})
	sc.Step(`^the transcript has the word "([^"]+)" replaced by "([^"]+)"$`, func(a, b string) error {
		p := transcriptPath()
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(p, bytes.ReplaceAll(raw, []byte(a), []byte(b)), 0o644); err != nil {
			return err
		}
		return touchLater(p)
	})
	sc.Step(`^the transcript has its last line changed and gets a new line about "([^"]+)"$`, func(word string) error {
		p := transcriptPath()
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		// The last line is the long tool output; its end lies past the first 4 KiB.
		i := bytes.LastIndex(raw, []byte("build output line"))
		if i < 4096 {
			return fmt.Errorf("the fixture's last tool output ends at byte %d, not past 4 KiB", i)
		}
		copy(raw[i:], "BUILD OUTPUT LINE")
		raw = append(raw, []byte(wordLine(tsid, word)+"\n")...)
		if err := os.WriteFile(p, raw, 0o644); err != nil {
			return err
		}
		return touchLater(p)
	})
	sc.Step(`^the transcript is emptied$`, func() error {
		if err := os.WriteFile(transcriptPath(), nil, 0o644); err != nil {
			return err
		}
		return touchLater(transcriptPath())
	})
	sc.Step(`^the transcript and the session folder are deleted$`, func() error {
		if err := os.Remove(transcriptPath()); err != nil {
			return err
		}
		return os.RemoveAll(filepath.Join(bw.root, "proj", tsid))
	})
	sc.Step(`^the session folder holds its tool-result file again$`, func() error {
		b, err := os.ReadFile(filepath.Join(bw.root, "proj", tsid, "tool-results", "tu2.txt"))
		if err != nil {
			return err
		}
		if !bytes.Equal(b, []byte(strings.Repeat("build output line\n", 200))) {
			return fmt.Errorf("the restored tool-result file holds %d other bytes", len(b))
		}
		return nil
	})
	sc.Step(`^I keep a copy of the transcript$`, func() error {
		b, err := os.ReadFile(transcriptPath())
		jw.kept = b
		if err == nil {
			jw.keptInfo, err = os.Stat(transcriptPath())
		}
		return err
	})
	sc.Step(`^the transcript has the mode and the modification time it had$`, func() error {
		fi, err := os.Stat(transcriptPath())
		if err != nil {
			return err
		}
		if !fi.ModTime().Equal(jw.keptInfo.ModTime()) {
			return fmt.Errorf("modified %s, it was %s", fi.ModTime(), jw.keptInfo.ModTime())
		}
		// Windows keeps no Unix mode bits to restore.
		if runtime.GOOS != "windows" && fi.Mode().Perm() != jw.keptInfo.Mode().Perm() {
			return fmt.Errorf("mode %v, it was %v", fi.Mode().Perm(), jw.keptInfo.Mode().Perm())
		}
		return nil
	})
	sc.Step(`^the transcript is byte for byte the copy I kept$`, func() error {
		b, err := os.ReadFile(transcriptPath())
		if err != nil {
			return err
		}
		if !bytes.Equal(b, jw.kept) {
			return fmt.Errorf("the transcript has %d bytes that differ from the %d bytes kept", len(b), len(jw.kept))
		}
		return nil
	})

	// --- restore and search ---
	sc.Step(`^the session restores byte for byte as the complete lines of its transcript$`, func() error {
		want, err := os.ReadFile(transcriptPath())
		if err != nil {
			return err
		}
		if i := bytes.LastIndexByte(want, '\n'); i >= 0 {
			want = want[:i+1]
		} else {
			want = nil
		}
		dir, err := os.MkdirTemp("", "bddrestore")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		r := bw.run("restore", tsid, "--to", dir)
		if r.code != 0 {
			return fmt.Errorf("restore exited %d: %s", r.code, r.err)
		}
		got, err := os.ReadFile(filepath.Join(dir, "proj", tsid+".jsonl"))
		if err != nil {
			return fmt.Errorf("restore wrote no transcript: %v (it printed %q)", err, r.out)
		}
		if !bytes.Equal(got, want) {
			return fmt.Errorf("the restored transcript (%d bytes) differs from the complete lines of the file (%d bytes)", len(got), len(want))
		}
		return nil
	})
	sc.Step(`^I restore the session in place$`, func() error { bw.run("restore", tsid, "--in-place"); return nil })
	sc.Step(`^the session cannot be restored$`, func() error {
		dir, err := os.MkdirTemp("", "bddrestore")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		r := bw.run("restore", tsid, "--to", dir)
		if r.code != 1 || !strings.Contains(r.err, "has no live records") {
			return fmt.Errorf("restore exited %d (want 1, saying the file has no live records): %s %s", r.code, r.out, r.err)
		}
		return nil
	})
	sc.Step(`^a full-text search for "([^"]+)" finds (\d+) sessions?$`, func(q string, want int) error {
		n, err := searchHits(q, "fts")
		if err == nil && n != want {
			err = fmt.Errorf("%d sessions found for %q, want %d", n, q, want)
		}
		return err
	})

	// --- counts ---
	sc.Step(`^the archive holds (\d+) (live|superseded) lines? of the transcript$`, func(want int, which string) error {
		s := 0
		if which == "superseded" {
			s = 1
		}
		n, err := bw.count(`SELECT count(*) FROM records r JOIN files f ON f.id=r.file_id WHERE f.path LIKE ? AND r.superseded=?`, "%"+tsid+".jsonl", s)
		if err == nil && n != want {
			err = fmt.Errorf("%d %s lines, want %d", n, which, want)
		}
		return err
	})
	sc.Step(`^I note the archive's counts$`, func() error {
		c, err := journeyCounts()
		jw.counts = c
		return err
	})
	sc.Step(`^the archive's lines are the ones I noted$`, func() error {
		c, err := journeyCounts()
		if err != nil {
			return err
		}
		for _, k := range []string{"records", "messages", "chunks", "sessions"} {
			if c[k] != jw.counts[k] {
				return fmt.Errorf("%s is %d, it was %d", k, c[k], jw.counts[k])
			}
		}
		return nil
	})
	sc.Step(`^the archive's counts are the ones I noted$`, func() error {
		c, err := journeyCounts()
		if err != nil {
			return err
		}
		for k, v := range jw.counts {
			if c[k] != v {
				return fmt.Errorf("%s is %d, it was %d (now %v)", k, c[k], v, c)
			}
		}
		return nil
	})

	restoreSteps(sc)
	catchUpSteps(sc)
	damagedSteps(sc)
	modelServerSteps(sc)
	concurrencySteps(sc)
	upgradeSteps(sc)
	stageSteps(sc)
}

// searchHits runs a search and counts the sessions it found.
func searchHits(q, mode string) (int, error) {
	r := bw.run("search", q, "--mode", mode, "--json")
	if r.code != 0 {
		return 0, fmt.Errorf("search %q exited %d: %s", q, r.code, r.err)
	}
	var doc struct {
		Hits []json.RawMessage `json:"hits"`
	}
	if err := json.Unmarshal([]byte(r.out), &doc); err != nil {
		return 0, fmt.Errorf("search printed no JSON (%v): %s", err, r.out)
	}
	return len(doc.Hits), nil
}

var countedTables = []string{"records", "messages", "chunks", "sessions", "files", "assets", "file_changes", "tool_outputs", "summaries"}

func journeyCounts() (map[string]int, error) {
	c := map[string]int{}
	for _, t := range countedTables {
		n, err := bw.count(`SELECT count(*) FROM ` + t)
		if err != nil {
			return nil, err
		}
		c[t] = n
	}
	return c, nil
}

// embedHook answers an embed request the way the scenario says; false lets
// the fake server answer it properly.
func (j *journeyState) embedHook(rw http.ResponseWriter, r *http.Request, body []byte) bool {
	j.mu.Lock()
	mode, wait := j.embedMode, j.embedWait
	if mode == "fail after" {
		if j.embedOK > 0 {
			j.embedOK--
			mode = ""
		} else {
			mode = "down"
		}
	}
	j.mu.Unlock()
	if wait > 0 {
		select {
		case <-time.After(wait):
		case <-r.Context().Done():
			return true
		}
	}
	var req struct {
		Input []string `json:"input"`
	}
	json.Unmarshal(body, &req)
	return answerBadly(rw, mode, func(dims int, n int) any {
		vs := make([][]float32, n)
		for i := range vs {
			vs[i] = make([]float32, dims)
			vs[i][i%dims] = 1
		}
		return map[string]any{"embeddings": vs}
	}, len(req.Input))
}

// chatHook answers a summarize request the way the scenario says.
func (j *journeyState) chatHook(rw http.ResponseWriter, r *http.Request, body []byte) bool {
	if j.w.chatHook(rw, r, body) { // the delays and refusals of the other features
		return true
	}
	j.mu.Lock()
	mode := j.chatMode
	if mode == "fail after" {
		if j.chatOK > 0 {
			j.chatOK--
			mode = ""
		} else {
			mode = "down"
		}
	}
	j.mu.Unlock()
	switch mode {
	case "":
		// A changed file gets a summary of its own words, as fakeOllama does, so
		// a scenario can tell it from the summaries of the other items.
		if strings.Contains(string(body), "single file change") {
			fmt.Fprint(rw, `{"message":{"content":"Replaced foo with bar in main.go quasarflux handler."}}`)
			return true
		}
		return false
	case "empty":
		fmt.Fprint(rw, `{"message":{"content":""}}`)
		return true
	}
	return answerBadly(rw, mode, nil, 0)
}

// answerBadly writes the reply of a server in one of the named conditions.
// vectors builds a proper reply body with the given dimensions and count.
func answerBadly(rw http.ResponseWriter, mode string, vectors func(dims, n int) any, n int) bool {
	switch mode {
	case "":
		return false
	case "down":
		// The connection is dropped without an answer.
		if hj, ok := rw.(http.Hijacker); ok {
			if c, _, err := hj.Hijack(); err == nil {
				c.Close()
				return true
			}
		}
		rw.WriteHeader(http.StatusBadGateway)
	case "http 500":
		rw.WriteHeader(500)
		fmt.Fprint(rw, `{"error":"internal error"}`)
	case "http 503":
		rw.WriteHeader(503)
		fmt.Fprint(rw, `{"error":"busy"}`)
	case "http 408":
		rw.WriteHeader(408)
		fmt.Fprint(rw, `{"error":"request timeout"}`)
	case "http 429":
		rw.WriteHeader(429)
		fmt.Fprint(rw, `{"error":"too many requests"}`)
	case "http 404":
		rw.WriteHeader(404)
		fmt.Fprint(rw, `{"error":"model not found"}`)
	case "not JSON":
		fmt.Fprint(rw, `this is not json`)
	case "wrong length":
		json.NewEncoder(rw).Encode(vectors(384, n))
	default:
		rw.WriteHeader(500)
		fmt.Fprintf(rw, "unknown mode %q", mode)
	}
	return true
}

var _ = strings.Contains
