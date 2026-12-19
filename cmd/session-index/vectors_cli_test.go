package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCLIVectorsArgumentsAndEmptyArchive(t *testing.T) {
	seedRoot(t)
	if code, _, e := runCLI(t, "sweep"); code != 0 {
		t.Fatalf("sweep %d %s", code, e)
	}
	for _, args := range [][]string{{"--limit", "0"}, {"--limit", "200001"}, {"--dims", "0"}, {"--dims", "33"}, {"extra"}} {
		code, out, _ := runCLI(t, append([]string{"vectors", "--json"}, args...)...)
		if code != 2 || out != "" {
			t.Errorf("vectors %v: code %d out %q, want 2 and no output", args, code, out)
		}
	}
	code, out, e := runCLI(t, "vectors", "--json")
	if code != 0 {
		t.Fatalf("vectors: %d %s", code, e)
	}
	var d struct {
		Schema string           `json:"schema"`
		Total  int              `json:"total"`
		Count  int              `json:"count"`
		Method string           `json:"method"`
		Points []map[string]any `json:"points"`
		Groups []string         `json:"groups"`
	}
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if d.Schema != "vectors/1" || d.Method != "pca" || d.Count != 0 || d.Points == nil || d.Groups == nil || !strings.Contains(out, `"points":[]`) {
		t.Fatalf("empty archive: %+v\n%s", d, out)
	}
}
