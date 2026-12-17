package main

import (
	"encoding/json"
	"strings"
	"testing"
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
	if ix.Kind != "sessions" || ix.ID != "archive" || ix.Counts["sessions"] != 1 || ix.Counts["records"] == 0 || ix.SizeBytes == 0 {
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
	if code != 0 || !strings.Contains(out, "archive:") || !strings.Contains(out, "Embedded") {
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
