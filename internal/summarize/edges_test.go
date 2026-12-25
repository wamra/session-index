package summarize

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/zst"
)

// assistantRaw is a stored assistant record whose one tool_use block has the
// given id, tool name and input.
func assistantRaw(id, tool, input string) []byte {
	return zst.Compress([]byte(fmt.Sprintf(
		`{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":%q,"input":%s}]}}`, id, tool, input)))
}

func TestFullChangeRebuildsTheEditPerTool(t *testing.T) {
	long := strings.Repeat("o", 3000)
	for _, tc := range []struct {
		name, tool, input string
		maxChars          int
		want              string
	}{
		{"edit", "Edit", `{"file_path":"/p/a.go","old_string":"foo()","new_string":"bar()"}`, 8000,
			"--- old ---\nfoo()\n--- new ---\nbar()"},
		{"edit, each side capped to half the budget", "Edit", `{"old_string":"` + long + `","new_string":"n"}`, 100,
			"--- old ---\n" + strings.Repeat("o", 50) + "\n--- new ---\nn"},
		{"multi edit", "MultiEdit", `{"edits":[{"old_string":"a","new_string":"b"},{"old_string":"c","new_string":"d"}]}`, 8000,
			"--- old ---\na\n--- new ---\nb\n--- old ---\nc\n--- new ---\nd\n"},
		{"multi edit, each side capped to 1000", "MultiEdit", `{"edits":[{"old_string":"` + long + `","new_string":"b"}]}`, 8000,
			"--- old ---\n" + strings.Repeat("o", 1000) + "\n--- new ---\nb\n"},
		{"write", "Write", `{"file_path":"/p/a.go","content":"package a\n"}`, 8000, "--- content ---\npackage a\n"},
		{"notebook edit", "NotebookEdit", `{"new_source":"print(1)"}`, 8000, "--- new source ---\nprint(1)"},
		{"bash", "Bash", `{"command":"sed -i s/a/b/ f"}`, 8000, "--- command ---\nsed -i s/a/b/ f"},
		{"a tool with no rebuild form", "Read", `{"file_path":"/p/a.go"}`, 8000, ""},
		{"input of another shape", "Edit", `{"old_string":5}`, 8000, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fullChange(assistantRaw("t1", tc.tool, tc.input), "t1", tc.tool, "/p/a.go", tc.maxChars); got != tc.want {
				t.Fatalf("got %q\nwant %q", got, tc.want)
			}
		})
	}
	raw := assistantRaw("t1", "Edit", `{"old_string":"a","new_string":"b"}`)
	if got := fullChange(raw, "t2", "Edit", "", 8000); got != "" {
		t.Errorf("another tool_use id: %q", got)
	}
	if got := fullChange(raw, "t1", "Write", "", 8000); got != "" {
		t.Errorf("another tool name: %q", got)
	}
	for name, bad := range map[string][]byte{
		"not compressed":     []byte("plain"),
		"not a JSON line":    zst.Compress([]byte("{oops")),
		"a line, no message": zst.Compress([]byte(`{"type":"summary","summary":"x"}`)),
	} {
		if got := fullChange(bad, "t1", "Edit", "", 8000); got != "" {
			t.Errorf("%s: %q", name, got)
		}
		if got := resultFor(bad, "t1"); got != "" {
			t.Errorf("resultFor, %s: %q", name, got)
		}
	}
}

func TestResultForFindsTheAnswerOfATool(t *testing.T) {
	raw := zst.Compress([]byte(`{"type":"user","uuid":"u1","message":{"role":"user","content":[` +
		`{"type":"tool_result","tool_use_id":"t1","content":"first"},{"type":"tool_result","tool_use_id":"t2","content":"second"}]}}`))
	for id, want := range map[string]string{"t1": "first", "t2": "second", "t3": ""} {
		if got := resultFor(raw, id); got != want {
			t.Errorf("resultFor(%s) = %q, want %q", id, got, want)
		}
	}
}

func TestCapRunesAndClip(t *testing.T) {
	if got := capRunes("héllo", 2); got != "hé" {
		t.Errorf("capRunes cut at 2 runes: %q", got)
	}
	if got := capRunes("héllo", 5); got != "héllo" {
		t.Errorf("capRunes at the limit: %q", got)
	}
	// 20 runes with a budget of 8: the first 6, a marker, the last 2.
	if got := ClipTo("abcdefghijklmnopqrst", 8); got != "abcdef\n[...]\nst" {
		t.Errorf("ClipTo = %q", got)
	}
	if got := ClipTo("short", 8); got != "short" {
		t.Errorf("a text within the budget is kept: %q", got)
	}
	long := strings.Repeat("é", provider.DefaultMaxInputChars+10)
	for name, got := range map[string]string{"Clip": Clip(long), "ClipTo with no budget": ClipTo(long, 0)} {
		if n := utf8.RuneCountInString(got); n != provider.DefaultMaxInputChars+len("\n[...]\n") {
			t.Errorf("%s keeps %d characters, want the default %d and the marker", name, n, provider.DefaultMaxInputChars)
		}
	}
}

func TestKindsFromConfig(t *testing.T) {
	got, err := KindsFromConfig([]string{"tool_output", "file_change", "asset"})
	if err != nil || !reflect.DeepEqual(got, []string{KindTool, KindChange, KindAsset}) {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := KindsFromConfig(nil); err != nil || got != nil {
		t.Fatalf("no names means every kind: %v %v", got, err)
	}
	if _, err := KindsFromConfig([]string{"asset", "tool"}); err == nil || err.Error() != `unknown summarize kind "tool"` {
		t.Fatalf("unknown name: %v", err)
	}
	if k, ok := KindFromConfig("change"); ok || k != "" {
		t.Fatalf("KindFromConfig takes config names only: %q %v", k, ok)
	}
}

func TestErrorTextsAndDown(t *testing.T) {
	if got := (&ErrDailyCap{Used: 7, Cap: 7}).Error(); got != "daily cap reached: 7 of 7 summaries today (UTC); remaining items stay pending" {
		t.Errorf("daily cap: %q", got)
	}
	if !Down(fmt.Errorf("x: %w", provider.ErrDown)) || Down(&ErrItem{Reason: "empty"}) || Down(nil) {
		t.Error("Down is true for provider.ErrDown alone")
	}
}

// A reply longer than 800 characters is cut to 800; the cut counts characters.
func TestGenerateCapsTheReply(t *testing.T) {
	long := replySummarizer(strings.Repeat("é", 900))
	got, err := generate(context.Background(), long, "s", "u", 0)
	if err != nil || utf8.RuneCountInString(got) != 800 || !utf8.ValidString(got) {
		t.Fatalf("%d characters, %v", utf8.RuneCountInString(got), err)
	}
	_, err = generate(context.Background(), replySummarizer(" \t\n"), "s", "u", 0)
	var ie *ErrItem
	if !errors.As(err, &ie) || ie.Reason != "empty" {
		t.Fatalf("an empty reply: %v", err)
	}
}

// replySummarizer answers every request with the same text.
type replySummarizer string

func (r replySummarizer) Summarize(context.Context, string, string, int) (string, error) {
	return string(r), nil
}
func (replySummarizer) Fingerprint() string          { return "reply:fixed" }
func (replySummarizer) Health(context.Context) error { return nil }

func TestPendingRejectsAnUnknownKind(t *testing.T) {
	st, _ := fixture(t)
	if _, err := Pending(context.Background(), st.DB(), "plan", 1); err == nil || err.Error() != `unknown summary kind "plan"` {
		t.Fatalf("error %v", err)
	}
}

// A pending change is sent with its tool, file, outcome, the rebuilt edit and
// the tool's answer.
func TestPendingChangeInput(t *testing.T) {
	st, _ := fixture(t)
	ts, err := Pending(context.Background(), st.DB(), KindChange, 5)
	if err != nil || len(ts) != 1 {
		t.Fatalf("%d %v", len(ts), err)
	}
	want := "Tool: Edit\nFile: /p/main.go\nOutcome: error\n\n--- old ---\nfoo()\n--- new ---\nbar()\n\nTool result:\nno match"
	if tg := ts[0]; tg.input != want || tg.system != ChangePrompt || tg.Tool != "Edit" || tg.FilePath != "/p/main.go" || tg.SessionID != sid {
		t.Fatalf("target %+v\ninput %q\nwant  %q", tg, tg.input, want)
	}
	// A change whose tool call succeeded says so.
	if _, err := st.DB().Exec(`UPDATE file_changes SET result_ok=1`); err != nil {
		t.Fatal(err)
	}
	ts, err = Pending(context.Background(), st.DB(), KindChange, 5)
	if err != nil || len(ts) != 1 || !strings.Contains(ts[0].input, "\nOutcome: ok\n") {
		t.Fatalf("%+v %v", ts, err)
	}
	// With no answer recorded there is no outcome line and no result.
	if _, err := st.DB().Exec(`UPDATE file_changes SET result_ok=NULL, result_record_id=NULL`); err != nil {
		t.Fatal(err)
	}
	ts, err = Pending(context.Background(), st.DB(), KindChange, 5)
	if err != nil || len(ts) != 1 || ts[0].input != "Tool: Edit\nFile: /p/main.go\n\n--- old ---\nfoo()\n--- new ---\nbar()" {
		t.Fatalf("%q %v", ts[0].input, err)
	}
}

// An item whose text cannot be read is parked as "missing" without a request,
// and a string of them does not trip the breaker.
func TestItemsWithoutInputAreParkedAsMissing(t *testing.T) {
	st := manyToolOutputs(t, BreakerThreshold+2)
	if _, err := st.DB().Exec(`UPDATE records SET raw = x'00'`); err != nil {
		t.Fatal(err)
	}
	sum := givenSummarizer(replySummary)
	r := whenRun(t, st, sum, KindTool)
	if r.err != nil || r.stats.Done != 0 || r.stats.Failed != BreakerThreshold+2 {
		t.Fatalf("%+v %v", r.stats, r.err)
	}
	if sum.calls.Load() != 0 {
		t.Fatalf("%d requests for items without text", sum.calls.Load())
	}
	if n := count(t, st, `SELECT count(*) FROM summaries WHERE status='failed' AND fail_reason='missing'`); n != BreakerThreshold+2 {
		t.Fatalf("%d rows parked as missing", n)
	}
	thenSent(t, st, 0)
}

// The breaker counts identical reasons in a row: another reason or a success
// starts the count again, and missing input and timeouts never count.
func TestBreakerCountsConsecutiveIdenticalReasons(t *testing.T) {
	b := &breaker{}
	for i := 1; i < BreakerThreshold; i++ {
		if b.failure("http 400") {
			t.Fatalf("tripped after %d failures", i)
		}
	}
	if b.failure("http 413") {
		t.Fatal("another reason starts a new count")
	}
	for i := 0; i < 3*BreakerThreshold; i++ {
		if b.failure("missing") || b.failure("timeout") {
			t.Fatal("missing input and timeouts never trip the breaker")
		}
	}
	b.success()
	for i := 1; i <= BreakerThreshold; i++ {
		if got, want := b.failure("http 413"), i == BreakerThreshold; got != want {
			t.Fatalf("failure %d after a success: tripped = %v", i, got)
		}
	}
}

// With the archive closed every entry point reports the database error.
func TestClosedArchiveIsAnError(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	db := st.DB()
	st.Close()
	ctx := context.Background()
	if _, err := Count(ctx, db); err == nil {
		t.Error("Count on a closed archive")
	}
	if _, err := RetryFailed(ctx, db, ""); err == nil {
		t.Error("RetryFailed on a closed archive")
	}
	for _, k := range []string{KindTool, KindChange, KindAsset} {
		if _, err := Pending(ctx, db, k, 1); err == nil {
			t.Errorf("Pending(%s) on a closed archive", k)
		}
	}
	sum := givenSummarizer(replySummary)
	if _, err := Run(ctx, st, sum, Opts{}); err == nil || sum.calls.Load() != 0 {
		t.Errorf("Run on a closed archive: %v after %d requests", err, sum.calls.Load())
	}
	if _, err := Run(ctx, st, sum, Opts{MaxPerDay: 5}); err == nil {
		t.Error("Run with a daily cap on a closed archive")
	}
}

// The lock file lives next to the archive: the lock is exclusive, and a
// folder that is gone is an error of its own, not "locked".
func TestTryLockErrors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "archive")
	st, err := store.Open(filepath.Join(dir, "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := TryLock(st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(st); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock: %v, want ErrLocked", err)
	}
	l.Release()
	if again, err := TryLock(st); err != nil {
		t.Fatalf("after release: %v", err)
	} else {
		again.Release()
	}
	st.Close()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(st); err == nil || errors.Is(err, ErrLocked) {
		t.Fatalf("without the folder: %v, want an error that is not ErrLocked", err)
	}
}
