package catchup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOutcomeRoundTrip(t *testing.T) {
	o := Outcome{Time: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC), Result: "ran", Detail: "embedded 12\tchunks\nnext", Duration: 90 * time.Second, Embedded: 12, Summarized: 3, Errors: ""}
	line := o.Line()
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") {
		t.Fatalf("one line expected: %q", line)
	}
	if n := strings.Count(strings.TrimSuffix(line, "\n"), "\t"); n != 6 {
		t.Fatalf("7 fields expected, tabs=%d: %q", n, line)
	}
	got, err := ParseLine(line)
	if err != nil {
		t.Fatal(err)
	}
	if got.Result != "ran" || got.Embedded != 12 || got.Summarized != 3 || got.Duration != 90*time.Second || !got.Time.Equal(o.Time) {
		t.Fatalf("%+v", got)
	}
	if strings.ContainsAny(got.Detail, "\t\n") {
		t.Fatalf("detail not flattened: %q", got.Detail)
	}
}

func TestWriteLastOverwrites(t *testing.T) {
	dir := t.TempDir()
	WriteLast(dir, Outcome{Time: time.Now(), Result: "skipped", Detail: "on battery power"})
	WriteLast(dir, Outcome{Time: time.Now(), Result: "ran", Detail: "nothing to do"})
	b, _ := os.ReadFile(filepath.Join(dir, "catchup.last"))
	if strings.Count(string(b), "\n") != 1 {
		t.Fatalf("one line: %q", b)
	}
	o, ok := ReadLast(dir)
	if !ok || o.Result != "ran" {
		t.Fatalf("%+v %v", o, ok)
	}
	if _, ok := ReadLast(t.TempDir()); ok {
		t.Fatal("missing file")
	}
}

func TestAppendLogCaps(t *testing.T) {
	dir := t.TempDir()
	line := strings.Repeat("x", 99) + "\n"
	for i := 0; i < 11000; i++ { // ~1.1 MB
		if err := AppendLog(dir, line); err != nil {
			t.Fatal(err)
		}
	}
	fi, _ := os.Stat(filepath.Join(dir, "catchup.log"))
	if fi.Size() > LogCap {
		t.Fatalf("size %d above the cap", fi.Size())
	}
	if fi.Size() < LogKeep/2 {
		t.Fatalf("size %d: truncated too much", fi.Size())
	}
	b, _ := os.ReadFile(filepath.Join(dir, "catchup.log"))
	if !strings.HasPrefix(string(b), strings.Repeat("x", 99)+"\n") {
		t.Fatal("must start on a line boundary")
	}
}
