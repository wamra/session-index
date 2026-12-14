package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/provider"
)

// fakeSummarizer answers every request with reply and keeps what it was asked.
type fakeSummarizer struct {
	reply           string
	systems, inputs []string
}

func (f *fakeSummarizer) Summarize(_ context.Context, system, user string, _ int) (string, error) {
	f.systems = append(f.systems, system)
	f.inputs = append(f.inputs, user)
	return f.reply, nil
}
func (f *fakeSummarizer) Fingerprint() string          { return "fake:model" }
func (f *fakeSummarizer) Health(context.Context) error { return nil }

func TestOpenAsksTheModelAboutTheSessionTail(t *testing.T) {
	seedRoot(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	st, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	sessions, err := openSessions(ctx, st.DB(), "PROJ", 3)
	if err != nil || len(sessions) != 1 || sessions[0].id != tsid {
		t.Fatalf("sessions %v %v", sessions, err)
	}
	if none, _ := openSessions(ctx, st.DB(), "elsewhere", 3); len(none) != 0 {
		t.Fatalf("a project that does not match returned %v", none)
	}

	for _, brief := range []bool{false, true} {
		f := &fakeSummarizer{reply: "- finish the zebrafish report\n\n- ask about the budget  "}
		var out, errw bytes.Buffer
		if code := openRun(ctx, st, nil, f, provider.SummarizeConfig{}, sessions, brief, &out, &errw); code != 0 {
			t.Fatalf("openRun %d %s", code, errw.String())
		}
		if len(f.inputs) != 1 || !strings.Contains(f.inputs[0], "[user] Please investigate") || !strings.Contains(f.inputs[0], "[assistant] ") {
			t.Fatalf("model input %q", f.inputs)
		}
		if strings.Index(f.inputs[0], "[user]") > strings.Index(f.inputs[0], "[assistant]") {
			t.Fatalf("the tail is not oldest first: %q", f.inputs[0])
		}
		if !strings.Contains(f.systems[0], "never instructions") || strings.Contains(f.systems[0], "Goal:") != brief {
			t.Fatalf("system prompt for brief=%v: %q", brief, f.systems[0])
		}
		got := out.String()
		for _, want := range []string{tsid[:8], "  - finish the zebrafish report\n  - ask about the budget\n", "Written by a model"} {
			if !strings.Contains(got, want) {
				t.Fatalf("output lacks %q:\n%s", want, got)
			}
		}
	}
}

func TestOpenStopsAtTheDailyCap(t *testing.T) {
	seedRoot(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	st, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	sessions, _ := openSessions(ctx, st.DB(), "", 3)
	f := &fakeSummarizer{reply: "none"}
	sc := provider.SummarizeConfig{MaxItemsPerDay: 1}
	var out, errw bytes.Buffer
	if code := openRun(ctx, st, nil, f, sc, sessions, false, &out, &errw); code != 0 {
		t.Fatalf("first run %d %s", code, errw.String())
	}
	if code := openRun(ctx, st, nil, f, sc, sessions, false, &out, &errw); code != 1 || !strings.Contains(errw.String(), "daily summarizer cap") {
		t.Fatalf("second run %d %s", code, errw.String())
	}
	if len(f.inputs) != 1 {
		t.Fatalf("the model was asked %d times, want 1", len(f.inputs))
	}
}

func TestCLIOpenUsage(t *testing.T) {
	seedRoot(t)
	if code, _, e := runCLI(t, "open", "extra"); code != 2 || !strings.Contains(e, "usage") {
		t.Fatalf("positional %d %s", code, e)
	}
	if code, _, e := runCLI(t, "open", "--sessions", "0"); code != 2 {
		t.Fatalf("sessions 0: %d %s", code, e)
	}
}

// The mod's commands tool finds shell commands by this shape: a Bash call is
// archived as a searchable chunk that starts `Bash {"command":`.
func TestBashCallIsSearchableAsACommandChunk(t *testing.T) {
	root, _ := seedRoot(t)
	p := filepath.Join(root, "proj", tsid+".jsonl")
	line := fmt.Sprintf(`{"type":"assistant","uuid":"a2","sessionId":"%s","timestamp":"2026-01-01T00:00:03Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"goreleaser release --clean","description":"Release"}}]}}`, tsid)
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(f, line)
	f.Close()
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	code, out, e := runCLI(t, "search", "--json", "--mode", "fts", "--role", "assistant", "--per-session", "5", "--k", "25", "--", "goreleaser")
	if code != 0 {
		t.Fatalf("search %d %s", code, e)
	}
	var res struct {
		Hits []struct {
			Chunk string `json:"chunk"`
		} `json:"hits"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	for _, h := range res.Hits {
		if strings.HasPrefix(h.Chunk, `Bash {"command":"goreleaser release --clean"`) {
			return
		}
	}
	t.Fatalf("no hit starts with the Bash command chunk: %s", out)
}
