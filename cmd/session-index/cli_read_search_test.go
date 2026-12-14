package main

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/store"
)

// givenWorkArchive is an archive holding the sessions of seedRoot and
// givenWorkSession.
func givenWorkArchive(t *testing.T) (root, db string) {
	t.Helper()
	root, db = givenArchive(t, archiveAbsent)
	givenWorkSession(t, root)
	thenExit(t, whenRun(t, "sweep"), 0)
	return root, db
}

// What search refuses before it reads anything, and what it reports when the
// embedder cannot be used.
func TestCLISearchRefusals(t *testing.T) {
	_, db := givenWorkArchive(t)

	r := whenRun(t, "search")
	thenExit(t, r, 2)
	thenStderrHas(t, r, "search: QUERY is required")
	r = whenRun(t, "search", "--mode", "fts")
	thenExit(t, r, 2)
	thenStderrHas(t, r, "search: QUERY is required")
	r = whenRun(t, "search", "zebrafish", "--since", "lately")
	thenExit(t, r, 2)
	thenStderrHas(t, r, `invalid --since "lately" (want 7d, 24h or YYYY-MM-DD)`)
	thenExit(t, whenRun(t, "search", "zebrafish", "--k", "many"), 2)

	// The vector leg needs the embedder, which is not running: the message
	// names it and the mode that works without it.
	r = whenRun(t, "search", "zebrafish", "--mode", "vector")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "unreachable at http://127.0.0.1:1 (try --mode fts)")
	if r.out != "" {
		t.Fatalf("a failed search printed %q", r.out)
	}

	// A config that does not validate stops the search.
	cfg := givenConfig(t, `{"search": {"default_k": -1}}`)
	r = whenRun(t, "search", "zebrafish", "--mode", "fts")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "search: config "+cfg)
	if err := os.Remove(cfg); err != nil {
		t.Fatal(err)
	}

	// Filters narrow the hits: by time, project, role and profile.
	for _, tc := range []struct {
		args []string
		hits int
	}{
		{[]string{"--since", "2025-12-30"}, 1},
		{[]string{"--since", "2026-06-01"}, 0},
		{[]string{"--project", "proj"}, 1},
		{[]string{"--project", "work"}, 0},
		{[]string{"--role", "user"}, 1},
		{[]string{"--profile", "default"}, 1},
		{[]string{"--profile", "elsewhere"}, 0},
		{[]string{"--per-session", "5", "--oldest"}, 2},
	} {
		r := whenRun(t, append([]string{"search", "zebrafish", "--mode", "fts", "--json"}, tc.args...)...)
		thenExit(t, r, 0)
		var got struct {
			Hits []struct {
				SessionID string `json:"session_id"`
				TS        string
			}
		}
		decodeJSON(t, r.out, &got)
		if len(got.Hits) != tc.hits {
			t.Errorf("search %v: %d hits, want %d:\n%s", tc.args, len(got.Hits), tc.hits, r.out)
		}
		for i, h := range got.Hits {
			if h.SessionID != tsid || (i > 0 && h.TS < got.Hits[i-1].TS) {
				t.Errorf("search %v: hit %d is %+v", tc.args, i, h)
			}
		}
	}
	_ = db
}

// show prints the messages of one session, oldest first; --n keeps the first
// N, --around centres the window on a record, and a prefix names the session
// when only one session starts with it.
func TestCLIShowWindowsAndSessionLookup(t *testing.T) {
	root, _ := givenArchive(t, archiveAbsent)
	const sid = "66666666-6666-6666-6666-666666666666"
	var lines []string
	for i := 1; i <= 6; i++ {
		ts := fmt.Sprintf("2026-02-01T00:00:%02dZ", i)
		if i%2 == 1 {
			lines = append(lines, userLine(sid, fmt.Sprintf("m%d", i), ts, fmt.Sprintf("question number %d", i)))
		} else {
			lines = append(lines, assistantLine(sid, fmt.Sprintf("m%d", i), ts, fmt.Sprintf("answer number %d", i)))
		}
	}
	// A tool call between m4 and m5: a record that has no message text.
	tool := fmt.Sprintf(`{"type":"assistant","uuid":"tool1","sessionId":%q,"timestamp":"2026-02-01T00:00:04.500Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu9","name":"Bash","input":{"command":"ls"}}]}}`, sid)
	lines = append(lines[:4], append([]string{tool}, lines[4:]...)...)
	givenTranscript(t, root, "proj", sid, lines...)
	givenTranscript(t, root, "proj", "66666666-7777-7777-7777-777777777777", userLine("66666666-7777-7777-7777-777777777777", "x1", "2026-02-02T00:00:00Z", "another session with the same first block"))
	thenExit(t, whenRun(t, "sweep"), 0)

	shown := func(r cliResult) string {
		t.Helper()
		thenExit(t, r, 0)
		var ids []string
		for _, l := range strings.Split(r.out, "\n") {
			if f := strings.Fields(l); len(f) == 3 && (f[2] == "[user]" || f[2] == "[assistant]") {
				ids = append(ids, f[1])
			}
		}
		return strings.Join(ids, " ")
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "m1 m2 m3 m4 m5 m6"},
		{[]string{"--n", "0"}, "m1 m2 m3 m4 m5 m6"},
		{[]string{"--n", "2"}, "m1 m2"},
		{[]string{"--n", "50"}, "m1 m2 m3 m4 m5 m6"},
		{[]string{"--around", "m4", "--n", "2"}, "m3 m4"},
		{[]string{"--around", "m1", "--n", "4"}, "m1 m2 m3 m4"},
		{[]string{"--around", "m6", "--n", "4"}, "m3 m4 m5 m6"},
		{[]string{"--around", "m3", "--n", "20"}, "m1 m2 m3 m4 m5 m6"},
		{[]string{"--around", "m3", "--n", "0"}, "m1 m2 m3 m4 m5 m6"},
		// a record without message text: the window centres on the message after it
		{[]string{"--around", "tool1", "--n", "2"}, "m4 m5"},
	} {
		if got := shown(whenRun(t, append([]string{"show", sid}, tc.args...)...)); got != tc.want {
			t.Errorf("show %v printed %q, want %q", tc.args, got, tc.want)
		}
	}
	r := whenRun(t, "show", sid, "--n", "1")
	thenStdoutHas(t, r, "2026-02-01T00:00:01Z m1 [user]\nquestion number 1\n\n")

	r = whenRun(t, "show", sid, "--around", "no-such-uuid")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "show: uuid no-such-uuid has no user/assistant text in session "+sid)

	// A unique prefix is enough; a shared one is refused; an unknown id is not found.
	if got := shown(whenRun(t, "show", "66666666-6", "--n", "1")); got != "m1" {
		t.Errorf("unique prefix printed %q", got)
	}
	r = whenRun(t, "show", "66666666")
	thenExit(t, r, 1)
	thenStderrHas(t, r, `session id prefix "66666666" is ambiguous`)
	r = whenRun(t, "show", "99999999")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "show: no messages for session 99999999")
	// "_" and "%" in an id are plain characters, not wildcards.
	r = whenRun(t, "show", "6666666_")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "show: no messages for session 6666666_")

	for _, args := range [][]string{{"show"}, {"show", sid, "extra"}, {"show", sid, "--n", "x"}} {
		r = whenRun(t, args...)
		thenExit(t, r, 2)
		thenStderrHas(t, r, "show: exactly one SESSION_ID is required")
	}
}

// show --changes lists a session's file changes grouped by file; show --find
// lists the records whose tool text holds a text; files finds changes by path.
func TestCLIShowChangesFindAndFiles(t *testing.T) {
	givenWorkArchive(t)

	r := whenRun(t, "show", workSID, "--changes")
	thenExit(t, r, 0)
	lines := strings.Split(strings.TrimRight(r.out, "\n"), "\n")
	// "foo()" (5 characters) became "barbaz()" (8).
	if len(lines) != 2 || lines[0] != "/src/main.go" || !strings.HasPrefix(lines[1], "  2026-01-02T09:59:30Z Edit") || !strings.HasSuffix(lines[1], " ok  +8/-5") {
		t.Fatalf("want the file, then its one successful Edit of +8/-5:\n%s", r.out)
	}
	r = whenRun(t, "show", tsid, "--changes")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "show: no file changes for session "+tsid)

	r = whenRun(t, "show", workSID, "--find", "barbaz")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, " w2 [assistant]\n", "barbaz()")
	r = whenRun(t, "show", workSID, "--find", "no-such-token")
	thenExit(t, r, 1)
	thenStderrHas(t, r, `show: "no-such-token" not found in the tool text of session `+workSID)

	// files: the path match is exact in case, a short text works without the
	// index, --profile and --limit narrow the list.
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{"main.go"}, 1},
		{[]string{"MAIN.GO"}, 0},
		{[]string{"go"}, 1},
		{[]string{"GO"}, 0},
		{[]string{"/src/"}, 1},
		{[]string{"other.go"}, 0},
		{[]string{"main.go", "--profile", "default"}, 1},
		{[]string{"main.go", "--profile", "elsewhere"}, 0},
		{[]string{"main.go", "--limit", "0"}, 1},
	} {
		r := whenRun(t, append([]string{"files", "--json"}, tc.args...)...)
		thenExit(t, r, 0)
		var got struct {
			Changes []struct {
				FilePath string `json:"file_path"`
				Added    int    `json:"added_chars"`
				Removed  int    `json:"removed_chars"`
			}
		}
		decodeJSON(t, r.out, &got)
		if len(got.Changes) != tc.want || (tc.want == 1 && (got.Changes[0].FilePath != "/src/main.go" || got.Changes[0].Added != 8 || got.Changes[0].Removed != 5)) {
			t.Errorf("files %v: want %d change(s) of /src/main.go +8/-5:\n%s", tc.args, tc.want, r.out)
		}
	}
	for _, args := range [][]string{{"files"}, {"files", ""}, {"files", "a", "b"}, {"files", "a", "--limit", "x"}} {
		r = whenRun(t, args...)
		thenExit(t, r, 2)
		thenStderrHas(t, r, "files: exactly one SUBSTRING is required")
	}
}

// A change whose tool result never arrived is listed with "?", a failed one
// with "err", and a change with a summary shows it.
func TestCLIFilesShowsResultStateAndSummary(t *testing.T) {
	_, db := givenWorkArchive(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	var id, rec int64
	if err := st.DB().QueryRow(`SELECT id, record_id FROM file_changes`).Scan(&id, &rec); err != nil {
		t.Fatal(err)
	}
	set := func(ok sql.NullInt64, summary string) {
		t.Helper()
		if _, err := st.DB().Exec(`UPDATE file_changes SET result_ok=? WHERE id=?`, ok, id); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().Exec(`DELETE FROM summaries WHERE change_id=?`, id); err != nil {
			t.Fatal(err)
		}
		if summary != "" {
			if _, err := st.DB().Exec(`INSERT INTO summaries(record_id, change_id, idx, text, model) VALUES(?,?,0,?,'test')`, rec, id, summary); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer st.Close()
	for _, tc := range []struct {
		ok      sql.NullInt64
		summary string
		state   string
	}{
		{sql.NullInt64{}, "", " ?   "},
		{sql.NullInt64{Int64: 0, Valid: true}, "", " err "},
		{sql.NullInt64{Int64: 1, Valid: true}, "Renamed   foo\nto barbaz", " ok  "},
	} {
		set(tc.ok, tc.summary)
		for _, args := range [][]string{{"files", "main.go"}, {"show", workSID, "--changes"}} {
			r := whenRun(t, args...)
			thenExit(t, r, 0)
			thenStdoutHas(t, r, tc.state)
			if tc.summary != "" {
				thenStdoutHas(t, r, " — Renamed foo to barbaz\n")
			} else {
				thenStdoutLacks(t, r, " — ")
			}
		}
	}
}

// A read of an archive that an older version wrote names what is missing and
// the command that upgrades it, and changes nothing.
func TestCLIReadRefusesAnArchiveThatLacksATable(t *testing.T) {
	_, db := givenWorkArchive(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE usage`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	old := readRetryWindow
	readRetryWindow = 0
	t.Cleanup(func() { readRetryWindow = old })
	for _, args := range [][]string{{"stats"}, {"show", tsid}, {"files", "main.go"}, {"usage", "--own"}, {"search", "zebrafish", "--mode", "fts"}} {
		start := time.Now()
		r := whenRun(t, args...)
		thenExit(t, r, 1)
		thenStderrHas(t, r, "the archive "+db+" lacks ", "usage", args[0]+" only reads it, so run a writing command once to upgrade it (session-index sweep)")
		if r.out != "" || time.Since(start) > 5*time.Second {
			t.Fatalf("%v: stdout %q after %v", args, r.out, time.Since(start))
		}
	}
}
