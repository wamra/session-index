package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/filelock"
)

// status prints the index-status/1 document: one archive index with its
// pipeline stages, counts and checks, and nothing that changes the archive.
func TestStatusJSON(t *testing.T) {
	seedRoot(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	code, out, e := runCLI(t, "status", "--json", "--detail")
	if code != 0 {
		t.Fatalf("status: %d %s", code, e)
	}
	var doc statusDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if doc.Schema != "index-status/1" || doc.Plugin != "session-index" || len(doc.Indexes) != 1 {
		t.Fatalf("envelope: %+v", doc)
	}
	ix := doc.Indexes[0]
	if ix.Kind != "sessions" || ix.ID != "sessions" || ix.Counts["sessions"] != 1 || ix.Counts["records"] == 0 || ix.SizeBytes == 0 {
		t.Fatalf("index: %+v", ix)
	}
	ids := []string{}
	for _, s := range ix.Stages {
		ids = append(ids, s.ID)
		if s.Done+s.Pending+s.Failed != s.Total && s.ID != "summarized" {
			t.Errorf("stage %s: done %d + pending %d + failed %d != total %d", s.ID, s.Done, s.Pending, s.Failed, s.Total)
		}
	}
	if strings.Join(ids, ",") != "files,records,chunks,embedded,summarized" {
		t.Fatalf("stages %v", ids)
	}
	for _, k := range []string{"records_by_day", "records_by_hour", "chunks_by_kind", "projects", "project_days"} {
		if _, ok := ix.Detail[k]; !ok {
			t.Errorf("detail lacks %s", k)
		}
	}
	// Without --detail the series are left out.
	_, out, _ = runCLI(t, "status", "--json")
	if strings.Contains(out, "records_by_day") {
		t.Fatal("detail printed without --detail")
	}
	// The text form names the archive and its stages.
	code, out, _ = runCLI(t, "status")
	if code != 0 || !strings.Contains(out, "sessions:") || !strings.Contains(out, "Embedded") {
		t.Fatalf("text: %d %q", code, out)
	}
}

func TestStatusWithoutArchive(t *testing.T) {
	t.Setenv("SESSION_INDEX_DB", t.TempDir()+"/none/archive.db")
	code, _, e := runCLI(t, "status", "--json")
	if code == 0 || e == "" {
		t.Fatalf("no archive must fail with a message: %d %q", code, e)
	}
}

// A background embed that fails is silent, so it leaves its outcome beside the
// archive and status repeats it next to the count of chunks still waiting; a
// run that works clears it.
func TestStatusNamesTheLastFailedEmbed(t *testing.T) {
	seedRoot(t)
	t.Setenv("SESSION_INDEX_OLLAMA", "http://127.0.0.1:1")
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	attention := func() string {
		t.Helper()
		_, out, _ := runCLI(t, "status", "--json")
		var doc statusDoc
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("not JSON: %v\n%s", err, out)
		}
		var b strings.Builder
		for _, a := range doc.Indexes[0].Attention {
			b.WriteString(a.Text + "\n")
		}
		return b.String()
	}
	if a := attention(); strings.Contains(a, "last embed run") {
		t.Fatalf("a failure is named before any embed ran:\n%s", a)
	}
	if code, _, _ := runCLI(t, "embed"); code != 1 {
		t.Fatalf("embed against a dead server: exit %d", code)
	}
	if a := attention(); !strings.Contains(a, "The last embed run") || !strings.Contains(a, "ollama unreachable at http://127.0.0.1:1") {
		t.Fatalf("the failed embed is not named:\n%s", a)
	}
	t.Setenv("SESSION_INDEX_OLLAMA", fakeOllama(t).URL)
	if code, _, e := runCLI(t, "embed"); code != 0 {
		t.Fatalf("embed %d %s", code, e)
	}
	if a := attention(); strings.Contains(a, "last embed run") {
		t.Fatalf("a failure is still named after a good run:\n%s", a)
	}
}

// running lists the jobs whose run lock another process holds, and is an
// empty array when none is.
func TestStatusRunning(t *testing.T) {
	seedRoot(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	running := func() []statusRunning {
		t.Helper()
		code, out, e := runCLI(t, "status", "--json")
		if code != 0 {
			t.Fatalf("status: %d %s", code, e)
		}
		var raw struct {
			Indexes []map[string]json.RawMessage `json:"indexes"`
		}
		if err := json.Unmarshal([]byte(out), &raw); err != nil {
			t.Fatal(err)
		}
		r, ok := raw.Indexes[0]["running"]
		if !ok || string(r) == "null" {
			t.Fatalf("running missing or null in %s", out)
		}
		var rs []statusRunning
		if err := json.Unmarshal(r, &rs); err != nil {
			t.Fatal(err)
		}
		return rs
	}
	if rs := running(); len(rs) != 0 {
		t.Fatalf("idle archive reports %v", rs)
	}
	dir := filepath.Dir(dbPath())
	for _, name := range []string{"embed.lock", "summarize.lock"} {
		lk, err := filelock.Try(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer lk.Release()
	}
	rs := running()
	jobs := []string{}
	for _, r := range rs {
		jobs = append(jobs, r.Job)
	}
	if strings.Join(jobs, ",") != "embed,summarize" {
		t.Fatalf("running %v, want embed and summarize", jobs)
	}
	// The probe leaves the locks to their holders and creates no lock file.
	if _, err := os.Stat(filepath.Join(dir, "publish.lock")); err == nil {
		t.Fatal("status created publish.lock")
	}
}
