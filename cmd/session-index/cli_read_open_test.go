package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/keys"
	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
)

// scriptedSummarizer answers request i with replies[i] (the last one again
// after that), or fails with err.
type scriptedSummarizer struct {
	replies []string
	err     error
	asked   int
}

func (s *scriptedSummarizer) Summarize(context.Context, string, string, int) (string, error) {
	s.asked++
	if s.err != nil {
		return "", s.err
	}
	return s.replies[min(s.asked, len(s.replies))-1], nil
}
func (s *scriptedSummarizer) Fingerprint() string          { return "scripted:model" }
func (s *scriptedSummarizer) Health(context.Context) error { return nil }

// summarizeCount is how many summarizer requests the daily cap has counted
// in the archive of the test.
func summarizeCount(t *testing.T) int {
	t.Helper()
	st, err := store.OpenReadOnly(dbPath())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	return countedSummaries(t, st.DB())
}

// countedSummaries reads the summarizer counter of db. The counter is kept
// per UTC day and the archive of a test is minutes old at most, so the count
// of this day and of the day before are added: a run that crosses midnight
// between the command and the check reads the same number.
func countedSummaries(t *testing.T, db *sql.DB) int {
	t.Helper()
	now := time.Now()
	total := 0
	for _, day := range []time.Time{now, now.Add(-24 * time.Hour)} {
		n, err := store.UsageToday(context.Background(), db, store.UsageSummarize, day)
		if err != nil {
			t.Fatal(err)
		}
		total += n
	}
	return total
}

// `open` asks the summarizer about the newest main sessions, newest first,
// prints each answer under a line naming the session, and counts every
// request against the daily cap.
func TestCLIOpenListsTheNewestSessions(t *testing.T) {
	givenWorkArchive(t)
	t.Setenv("SESSION_INDEX_OLLAMA", fakeOllama(t).URL)
	const answer = "  Build output listing zorblax lines.\n"
	work := "2026-01-02  33333333  work  Okapi parser rename\n" + answer + "\n"
	seed := "2026-01-01  22222222  proj  \n" + answer + "\n"
	const footer = "Written by a model from archived text: check an item with `session-index show ID` before acting on it.\n"

	asked := 0
	for _, tc := range []struct {
		args []string
		want string
		n    int
	}{
		{nil, work + seed + footer, 2},
		{[]string{"--sessions", "1"}, work + footer, 1},
		{[]string{"--project", "PROJ"}, seed + footer, 1},
		{[]string{"--session", "2222"}, seed + footer, 1},
		{[]string{"--brief"}, work + footer, 1}, // a brief continues one session: the newest
		{[]string{"--brief", "--session", tsid, "--model", "another-model"}, seed + footer, 1},
	} {
		r := whenRun(t, append([]string{"open"}, tc.args...)...)
		thenExit(t, r, 0)
		if r.out != tc.want {
			t.Errorf("open %v printed:\n%s\nwant:\n%s", tc.args, r.out, tc.want)
		}
		asked += tc.n
		if got := summarizeCount(t); got != asked {
			t.Errorf("open %v: %d requests counted today, want %d", tc.args, got, asked)
		}
	}

	r := whenRun(t, "open", "--project", "elsewhere")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "open: no archived main session matches")
	if r.out != "" || summarizeCount(t) != asked {
		t.Fatalf("nothing may be printed or counted when no session matches: %q", r.out)
	}
	for _, n := range []string{"0", "11", "-1"} {
		r = whenRun(t, "open", "--sessions", n)
		thenExit(t, r, 2)
		thenStderrHas(t, r, "open: --sessions must be 1 to 10")
	}
}

// What stops `open` before it asks anything.
func TestCLIOpenRefusals(t *testing.T) {
	root, db := givenArchive(t, archiveAbsent)
	r := whenRun(t, "open")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "open archive: no archive at "+db)
	thenNoArchive(t, db)

	givenTranscript(t, root, "proj", "22222222-3333-3333-3333-333333333333", userLine("22222222-3333-3333-3333-333333333333", "z1", "2026-01-03T00:00:00Z", "a session sharing the first block"))
	thenExit(t, whenRun(t, "sweep"), 0)
	r = whenRun(t, "open", "--session", "22222222")
	thenExit(t, r, 1)
	thenStderrHas(t, r, `session id prefix "22222222" is ambiguous`)

	cfg := givenConfig(t, `{"summarize": {"enabled": false}}`)
	r = whenRun(t, "open")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "open: needs the summarizer, and summarize.enabled is false in the config")
	givenConfig(t, `{"summarize": {"provider": "no-such-provider"}}`)
	r = whenRun(t, "open")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "open: config "+cfg)
	if n := summarizeCount(t); n != 0 {
		t.Fatalf("%d requests counted, want 0", n)
	}
}

// A model that fails for a session is reported for that session; the run
// goes on, exits 1 and does not print the closing line.
func TestCLIOpenReportsAFailingModel(t *testing.T) {
	givenWorkArchive(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/chat" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"model cannot answer"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("SESSION_INDEX_OLLAMA", srv.URL)
	r := whenRun(t, "open")
	thenExit(t, r, 1)
	thenStderrHas(t, r, "open: session 33333333: ", "open: session 22222222: ")
	thenStdoutHas(t, r, "2026-01-02  33333333  work  Okapi parser rename\n\n", "2026-01-01  22222222  proj  \n\n")
	thenStdoutLacks(t, r, "Written by a model")
}

// openRun: a session without message text is named and not sent to the
// model; an empty answer is said to be empty; blank lines of an answer are
// dropped; a counter that fails stops the run before the model is asked.
func TestOpenRunAnswersAndCounter(t *testing.T) {
	givenWorkArchive(t)
	st, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	sessions := []openSession{
		{id: "00000000-0000-0000-0000-000000000000", project: "ghost", title: "Nothing archived", ended: "2026-03-03T10:00:00Z"},
		{id: workSID, project: "work", title: "Okapi parser rename", ended: "2026-01-02T10:00:00Z"},
		{id: tsid, project: "proj", ended: "2026"},
	}
	sum := &scriptedSummarizer{replies: []string{"  \n", "Goal: ship\r\n\r\n  State: done  \n"}}
	counted := 0
	bump := func(context.Context) error { counted++; return nil }
	var out, errw bytes.Buffer
	if code := openRun(ctx, st, bump, sum, provider.SummarizeConfig{}, sessions, true, &out, &errw); code != 0 || errw.Len() != 0 {
		t.Fatalf("openRun %d %s", code, errw.String())
	}
	want := "2026-03-03  00000000  ghost  Nothing archived\n  (no message text archived)\n\n" +
		"2026-01-02  33333333  work  Okapi parser rename\n  (the model gave no answer)\n\n" +
		"2026  22222222  proj  \n  Goal: ship\n    State: done\n\n" +
		"Written by a model from archived text: check an item with `session-index show ID` before acting on it.\n"
	if out.String() != want {
		t.Fatalf("printed:\n%s\nwant:\n%s", out.String(), want)
	}
	if sum.asked != 2 || counted != 2 {
		t.Fatalf("the model was asked %d times and %d requests were counted, want 2 and 2", sum.asked, counted)
	}

	sum = &scriptedSummarizer{replies: []string{"x"}}
	out.Reset()
	code := openRun(ctx, st, func(context.Context) error { return errors.New("counter is broken") }, sum, provider.SummarizeConfig{}, sessions[1:], false, &out, &errw)
	if code != 1 || !strings.Contains(errw.String(), "open: counter is broken") || sum.asked != 0 {
		t.Fatalf("a failing counter: code %d, asked %d, stderr %q", code, sum.asked, errw.String())
	}

	// Without a counter of its own the request is counted on the archive handle.
	sum = &scriptedSummarizer{replies: []string{"x"}}
	if code := openRun(ctx, st, nil, sum, provider.SummarizeConfig{}, sessions[1:2], false, &out, &errw); code != 0 {
		t.Fatalf("openRun %d", code)
	}
	if n := countedSummaries(t, st.DB()); n != 1 {
		t.Fatalf("%d requests counted, want 1", n)
	}
	if err := addSummarizeUsage(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countedSummaries(t, st.DB()); n != 2 {
		t.Fatalf("%d requests counted after addSummarizeUsage, want 2", n)
	}
}

// sessionTail returns the last messages oldest first, keeps the start and
// the end of a long message, and stops at the character budget, always
// keeping the newest message.
func TestSessionTailBudgetAndLongMessages(t *testing.T) {
	root, _ := givenArchive(t, archiveAbsent)
	const sid = "77777777-7777-7777-7777-777777777777"
	long := "START" + strings.Repeat("é", openMsgChars) + "END"
	givenTranscript(t, root, "proj", sid,
		userLine(sid, "t1", "2026-02-01T00:00:01Z", "first question"),
		assistantLine(sid, "t2", "2026-02-01T00:00:02Z", long),
		userLine(sid, "t3", "2026-02-01T00:00:03Z", "  last question  "),
	)
	thenExit(t, whenRun(t, "sweep"), 0)
	st, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	all, err := sessionTail(ctx, st.DB(), sid, openTailChars)
	if err != nil {
		t.Fatal(err)
	}
	half := openMsgChars / 2
	wantLong := "START" + strings.Repeat("é", half-5) + "\n[...]\n" + strings.Repeat("é", half-3) + "END"
	if want := "[user] first question\n\n[assistant] " + wantLong + "\n\n[user] last question"; all != want {
		t.Fatalf("tail:\n%q\nwant:\n%q", all, want)
	}
	// A budget smaller than any message still returns the newest one.
	if got, _ := sessionTail(ctx, st.DB(), sid, 5); got != "[user] last question" {
		t.Fatalf("tiny budget: %q", got)
	}
	// A budget for the last two messages leaves the first out.
	if got, _ := sessionTail(ctx, st.DB(), sid, len("[user] last question")+len("[assistant] "+wantLong)); got != "[assistant] "+wantLong+"\n\n[user] last question" {
		t.Fatalf("budget for two: %q", got)
	}
	if got, err := sessionTail(ctx, st.DB(), "no-such-session", openTailChars); got != "" || err != nil {
		t.Fatalf("unknown session: %q %v", got, err)
	}
}

// paths.key_dir of the config file is where unlocked keys are kept, unless
// SESSION_INDEX_KEY_DIR names another folder.
func TestKeyDirComesFromTheConfigFile(t *testing.T) {
	givenArchive(t, archiveAbsent)
	t.Cleanup(func() { keys.SetDir("") })
	t.Setenv("SESSION_INDEX_KEY_DIR", "")
	custom := filepath.Join(t.TempDir(), "my keys")
	givenConfig(t, `{"paths": {"key_dir": `+jsonString(custom)+`}}`)
	thenExit(t, whenRun(t, "version"), 0)
	if d, err := keys.Dir(); err != nil || d != custom {
		t.Fatalf("key folder %q (%v), want %q", d, err, custom)
	}
	givenConfig(t, `{}`)
	thenExit(t, whenRun(t, "version"), 0)
	if d, err := keys.Dir(); err != nil || d != filepath.Join(homeDir(), ".config", "session-index", "keys") {
		t.Fatalf("default key folder: %q (%v)", d, err)
	}
}
