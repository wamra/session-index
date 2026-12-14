package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
)

// readExpect is what one run of a reading command must produce.
type readExpect struct {
	code   int
	stderr string                                 // text standard error must hold ("" = not checked)
	stdout func(t *testing.T, out string, j bool) // checks standard output; j: the run asked for JSON
}

// noOutput: a refused or failed read prints nothing on standard output.
func noOutput(t *testing.T, out string, _ bool) {
	t.Helper()
	if out != "" {
		t.Fatalf("standard output must be empty, got:\n%s", out)
	}
}

// decodeJSON reads out as one JSON document into v.
func decodeJSON(t *testing.T, out string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(out), v); err != nil {
		t.Fatalf("standard output is not JSON (%v):\n%s", err, out)
	}
}

// readCommandArgs is the valid command line of each reading command.
var readCommandArgs = map[string][]string{
	"search":       {"search", "zebrafish", "--mode", "fts"},
	"show":         {"show", tsid},
	"files":        {"files", "main.go"},
	"stats":        {"stats"},
	"usage":        {"usage", "--own", "--by", "model"},
	"usage-prices": {"usage", "prices"},
}

// readOracle is the documented outcome of a reading command. README, "Reads
// are read-only": with no own archive a read says so and exits 1, and never
// creates one. The help text of main.go names the flags; an unknown flag is a
// usage error (exit 2) whatever the archive holds. `usage prices` prints the
// price table and does not read the archive. The populated archive holds the
// session of seedRoot (two lines about zebrafish) and the one of
// givenWorkSession (six lines, one edit of /src/main.go, one Opus 5.5 and
// one Haiku 4.5 request of 1M input + 1M output tokens: $4+$20 and $1+$5 at
// the list prices of internal/usage/pricing.go).
func readOracle(c matrixtest.Combo) readExpect {
	cmd, archive := c.Get("command"), c.Get("archive")
	if c.Is("flags", "unknown") {
		return readExpect{code: 2, stdout: noOutput}
	}
	if cmd == "usage-prices" {
		return readExpect{code: 0, stdout: func(t *testing.T, out string, j bool) {
			t.Helper()
			if !j {
				for _, want := range []string{"MODEL", "claude-haiku-4-5", "built-in", "US dollars per million tokens"} {
					if !strings.Contains(out, want) {
						t.Fatalf("price table lacks %q:\n%s", want, out)
					}
				}
				return
			}
			var got struct {
				Unit   string
				Models []struct {
					Model, Source string
					Input, Output float64
				}
			}
			decodeJSON(t, out, &got)
			found := false
			for _, m := range got.Models {
				if m.Model == "claude-haiku-4-5" {
					found = m.Input == 1 && m.Output == 5 && m.Source == "built-in"
				}
			}
			if !found || got.Unit != "USD per million tokens" {
				t.Fatalf("claude-haiku-4-5 must be listed at 1 in / 5 out, built-in:\n%s", out)
			}
		}}
	}
	if archive == archiveAbsent {
		// search first notes that it has no own archive and turns to the
		// peers; the one configured peer does not exist either.
		note := "no archive at"
		if cmd == "search" {
			note = "no own archive at"
		}
		return readExpect{code: 1, stderr: note, stdout: noOutput}
	}
	populated := archive == archivePopulated
	switch cmd {
	case "search":
		return readExpect{code: 0, stdout: func(t *testing.T, out string, j bool) {
			t.Helper()
			if j {
				var got struct {
					Route string
					Hits  []struct {
						SessionID string `json:"session_id"`
						Chunk     string
					}
				}
				decodeJSON(t, out, &got)
				if got.Route != "fts" || got.Hits == nil {
					t.Fatalf("want route fts and a hits list:\n%s", out)
				}
				if !populated && len(got.Hits) != 0 {
					t.Fatalf("an empty archive has no hits:\n%s", out)
				}
				if populated && (len(got.Hits) != 1 || got.Hits[0].SessionID != tsid || !strings.Contains(got.Hits[0].Chunk, "zebrafish")) {
					t.Fatalf("want the one zebrafish session:\n%s", out)
				}
				return
			}
			lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
			if lines[len(lines)-1] != "route: fts" {
				t.Fatalf("the last line must name the route:\n%s", out)
			}
			if !populated && len(lines) != 1 {
				t.Fatalf("an empty archive has no hits:\n%s", out)
			}
			if populated && (len(lines) != 2 || !strings.Contains(lines[0], tsid[:8]) || !strings.Contains(lines[0], "zebrafish")) {
				t.Fatalf("want one hit line for the zebrafish session:\n%s", out)
			}
		}}
	case "show":
		if !populated {
			return readExpect{code: 1, stderr: "no messages for session " + tsid, stdout: noOutput}
		}
		return readExpect{code: 0, stdout: func(t *testing.T, out string, _ bool) {
			t.Helper()
			u, a := strings.Index(out, "u1 [user]\nPlease investigate the zebrafish migration problem in detail\n"), strings.Index(out, "a1 [assistant]\nThe zebrafish migration fails")
			if u < 0 || a < u {
				t.Fatalf("want the user message, then the assistant message:\n%s", out)
			}
		}}
	case "files":
		return readExpect{code: 0, stdout: func(t *testing.T, out string, j bool) {
			t.Helper()
			if j {
				var got struct {
					Changes []struct {
						SessionID string `json:"session_id"`
						Tool      string
						FilePath  string `json:"file_path"`
						ResultOK  *int   `json:"result_ok"`
					}
				}
				decodeJSON(t, out, &got)
				if got.Changes == nil {
					t.Fatalf("changes must be a list, never null:\n%s", out)
				}
				if !populated && len(got.Changes) != 0 {
					t.Fatalf("an empty archive has no changes:\n%s", out)
				}
				if populated {
					if len(got.Changes) != 1 {
						t.Fatalf("want one change:\n%s", out)
					}
					ch := got.Changes[0]
					if ch.SessionID != workSID || ch.Tool != "Edit" || ch.FilePath != "/src/main.go" || ch.ResultOK == nil || *ch.ResultOK != 1 {
						t.Fatalf("want the successful Edit of /src/main.go:\n%s", out)
					}
				}
				return
			}
			if !populated {
				noOutput(t, out, j)
				return
			}
			lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
			if len(lines) != 1 || !strings.Contains(lines[0], workSID[:8]) || !strings.Contains(lines[0], "Edit") ||
				!strings.Contains(lines[0], " ok ") || !strings.HasSuffix(lines[0], "/src/main.go") {
				t.Fatalf("want one line for the successful Edit of /src/main.go:\n%s", out)
			}
		}}
	case "stats":
		records, sessions := "0", "0"
		if populated {
			records, sessions = "8", "2"
		}
		return readExpect{code: 0, stdout: func(t *testing.T, out string, _ bool) {
			t.Helper()
			for table, n := range map[string]string{"records": records, "sessions": sessions} {
				if !regexp.MustCompile(`(?m)^` + table + `\s+` + n + `$`).MatchString(out) {
					t.Fatalf("want %s %s:\n%s", table, n, out)
				}
			}
		}}
	case "usage":
		return readExpect{code: 0, stdout: func(t *testing.T, out string, j bool) {
			t.Helper()
			if j {
				var got struct {
					Groups []struct {
						Key  string
						Cost float64 `json:"cost_usd"`
					}
					Total struct {
						Requests, Sessions int
						Cost               float64 `json:"cost_usd"`
					}
				}
				decodeJSON(t, out, &got)
				if got.Groups == nil {
					t.Fatalf("groups must be a list, never null:\n%s", out)
				}
				if !populated && (len(got.Groups) != 0 || got.Total.Requests != 0 || got.Total.Cost != 0) {
					t.Fatalf("an empty archive has no usage:\n%s", out)
				}
				if populated && (len(got.Groups) != 2 || got.Groups[0].Key != "claude-opus-5-5" || got.Groups[0].Cost != 24 ||
					got.Groups[1].Key != "claude-haiku-4-5" || got.Groups[1].Cost != 6 ||
					got.Total.Requests != 2 || got.Total.Sessions != 1 || got.Total.Cost != 30) {
					t.Fatalf("want Opus $24 then Haiku $6, 2 requests of 1 session, $30:\n%s", out)
				}
				return
			}
			if !populated {
				if !strings.Contains(out, "\n0 sessions;") || strings.Contains(out, "claude-") {
					t.Fatalf("an empty archive has no usage:\n%s", out)
				}
				if !regexp.MustCompile(`(?m)^\s*total\s+0\s`).MatchString(out) {
					t.Fatalf("want a total row of 0 requests:\n%s", out)
				}
				return
			}
			for _, re := range []string{`(?m)^\s*claude-opus-5-5\s+1\s.*\$24\.00\s*$`, `(?m)^\s*claude-haiku-4-5\s+1\s.*\$6\.00\s*$`, `(?m)^\s*total\s+2\s.*\$30\.00\s*$`, `(?m)^1 sessions;`} {
				if !regexp.MustCompile(re).MatchString(out) {
					t.Fatalf("report lacks a line matching %s:\n%s", re, out)
				}
			}
			if strings.Index(out, "claude-opus-5-5") > strings.Index(out, "claude-haiku-4-5") {
				t.Fatalf("groups must be ordered by cost, highest first:\n%s", out)
			}
		}}
	}
	panic("readOracle: no expectation for " + c.String())
}

// Every reading command, in both output formats, against every archive state,
// with and without a flag the command does not have.
func TestCLIReadCommandMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("takes several seconds")
	}
	m := matrixtest.Matrix{
		Name: "cli-read-commands",
		Dims: []matrixtest.Dim{
			{Name: "command", Levels: []string{"search", "show", "files", "stats", "usage", "usage-prices"}},
			{Name: "format", Levels: []string{"text", "json"}},
			{Name: "archive", Levels: []string{archiveAbsent, archiveEmpty, archivePopulated}},
			{Name: "flags", Levels: []string{"valid", "unknown"}},
		},
		// Full: the conditions interact (an unknown flag wins over the archive
		// state, usage-prices ignores the archive, show fails on an empty one).
		Strategy: matrixtest.Full,
		Exclude: []matrixtest.Exclusion{
			{Reason: "show and stats have no --json flag (see their help lines in main.go)", Match: func(c matrixtest.Combo) bool {
				return c.Is("format", "json") && (c.Is("command", "show") || c.Is("command", "stats"))
			}},
		},
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		root, db := givenArchive(t, archiveAbsent)
		switch c.Get("archive") {
		case archiveEmpty:
			if err := os.RemoveAll(root); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatal(err)
			}
			thenExit(t, whenRun(t, "sweep"), 0)
		case archivePopulated:
			givenWorkSession(t, root)
			thenExit(t, whenRun(t, "sweep"), 0)
		}
		args := append([]string{}, readCommandArgs[c.Get("command")]...)
		asJSON := c.Is("format", "json")
		if asJSON {
			args = append(args, "--json")
		}
		if c.Is("flags", "unknown") {
			args = append(args, "--no-such-flag")
		}
		before, statErr := os.Stat(db)

		r := whenRun(t, args...)

		want := readOracle(c)
		thenExit(t, r, want.code)
		if want.stderr != "" {
			thenStderrHas(t, r, want.stderr)
		}
		want.stdout(t, r.out, asJSON)
		// README: a read never creates or writes the archive.
		if c.Is("archive", archiveAbsent) {
			thenNoArchive(t, db)
		} else if statErr == nil {
			after, err := os.Stat(db)
			if err != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
				t.Fatalf("the read changed the archive file: %v, %v -> %v", err, before, after)
			}
		}
	})
}
