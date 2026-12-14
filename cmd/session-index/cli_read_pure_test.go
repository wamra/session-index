package main

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/ingest"
	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/provider"
	"github.com/wamra/session-index/internal/search"
)

// parseSince accepts 7d, 24h or YYYY-MM-DD (its doc comment and the --since
// help text); anything else is an error that quotes the value.
func TestParseSince(t *testing.T) {
	now := time.Date(2026, 3, 10, 15, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		want time.Time
	}{
		{"", time.Time{}},
		{"7d", now.Add(-7 * 24 * time.Hour)},
		{"24h", now.Add(-24 * time.Hour)},
		{"0d", now},
		{"1h", now.Add(-time.Hour)},
		{"2026-01-05", time.Date(2026, 1, 5, 0, 0, 0, 0, time.Local)},
	} {
		got, err := parseSince(tc.in, now)
		if err != nil || !got.Equal(tc.want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", tc.in, got, err, tc.want)
		}
	}
	for _, in := range []string{"yesterday", "-3d", "d", "h", "7w", "1.5h", "2026-13-01", "2026-1-5", "05/01/2026"} {
		got, err := parseSince(in, now)
		if err == nil || !got.IsZero() || !strings.Contains(err.Error(), fmt.Sprintf("invalid --since %q", in)) {
			t.Errorf("parseSince(%q) = %v, %v; want an error naming the value", in, got, err)
		}
	}
}

func TestHumanTokensAndUSD(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1.0K", 1500: "1.5K", 1_000_000: "1.0M", 12_340_000: "12.3M", 1_000_000_000: "1.00B", 2_500_000_000: "2.50B"} {
		if got := humanTokens(n); got != want {
			t.Errorf("humanTokens(%d) = %q, want %q", n, got, want)
		}
	}
	// Cents below a hundred dollars, whole dollars from there.
	for v, want := range map[float64]string{0: "$0.00", 0.004: "$0.00", 6: "$6.00", 99.99: "$99.99", 100: "$100", 1234.56: "$1235"} {
		if got := humanUSD(v); got != want {
			t.Errorf("humanUSD(%v) = %q, want %q", v, got, want)
		}
	}
}

// shortProject trims the home-directory prefix of an encoded project name and
// keeps the tail of a long one.
func TestShortProject(t *testing.T) {
	long := strings.Repeat("a", 30) + strings.Repeat("é", 30)
	for in, want := range map[string]string{
		"-Users-sam-dev-tool":   "dev-tool",
		"-home-sam-dev-tool":    "dev-tool",
		"-Users-sam":            "~",
		"-home-sam":             "~",
		"plain":                 "plain",
		"-opt-work":             "-opt-work",
		"-Users-sam-" + long:    "…" + strings.Repeat("a", 13) + strings.Repeat("é", 30),
		strings.Repeat("b", 44): strings.Repeat("b", 44),
	} {
		if got := shortProject(in); got != want {
			t.Errorf("shortProject(%q) = %q, want %q", in, got, want)
		}
	}
}

// The endpoint of a provider is its base URL, or for bedrock the AWS region
// and profile.
func TestEndpointDescriptions(t *testing.T) {
	for _, tc := range []struct {
		p, base, region, profile string
		of, field                string
	}{
		{"ollama", "http://h:1", "eu-west-1", "ignored", "http://h:1", "base_url=http://h:1"},
		{"openai", "", "", "", "", "base_url="},
		{provider.Bedrock, "http://ignored", "us-east-1", "", "AWS region us-east-1", "region=us-east-1"},
		{provider.Bedrock, "", "us-east-1", "work", "AWS region us-east-1, profile work", "region=us-east-1 profile=work"},
		{provider.Bedrock, "", "", "", "AWS default region", "region="},
		{provider.Bedrock, "", "", "work", "AWS default region, profile work", "region= profile=work"},
	} {
		if got := endpointOf(tc.p, tc.base, tc.region, tc.profile); got != tc.of {
			t.Errorf("endpointOf(%+v) = %q, want %q", tc, got, tc.of)
		}
		if got := endpointField(tc.p, tc.base, tc.region, tc.profile); got != tc.field {
			t.Errorf("endpointField(%+v) = %q, want %q", tc, got, tc.field)
		}
	}
	ec := provider.EmbedConfig{Provider: provider.Bedrock, Region: "us-west-2", Profile: "p"}
	if got := embedEndpoint(ec); got != "AWS region us-west-2, profile p" {
		t.Errorf("embedEndpoint = %q", got)
	}
	sc := provider.SummarizeConfig{Provider: "ollama", BaseURL: "http://sum:2"}
	if got := sumEndpoint(sc); got != "http://sum:2" {
		t.Errorf("sumEndpoint = %q", got)
	}
}

// A rejected credential names the variable to check and whether it is set.
func TestAuthLine(t *testing.T) {
	t.Setenv("CLI_TEST_KEY_SET", "x")
	t.Setenv("CLI_TEST_KEY_UNSET", "")
	err := fmt.Errorf("wrapped: %w", provider.ErrAuth)
	for _, tc := range []struct {
		name, base, env string
		want            string
	}{
		{"openai", "http://h:1", "CLI_TEST_KEY_SET", "authentication failed for openai at http://h:1; check CLI_TEST_KEY_SET (set)"},
		{"openai", "http://h:1", "CLI_TEST_KEY_UNSET", "authentication failed for openai at http://h:1; check CLI_TEST_KEY_UNSET (unset)"},
		{"openai", "", "", "authentication failed for openai; check api_key_env (not configured)"},
	} {
		if got := authLine(err, tc.name, tc.base, tc.env); got != tc.want {
			t.Errorf("authLine(%s, %q, %q) = %q, want %q", tc.name, tc.base, tc.env, got, tc.want)
		}
	}
	got := authLine(errors.New("ExpiredToken: the token expired"), provider.Bedrock, "", "")
	if !strings.Contains(got, "for bedrock: ExpiredToken: the token expired; check the AWS credentials") {
		t.Errorf("bedrock: %q", got)
	}
}

// Hits that are not plain text the person wrote carry a marker.
func TestHitMarkers(t *testing.T) {
	for role, want := range map[string]string{ingest.RecapRole: "[recap] ", "user": "", "assistant": "", "": ""} {
		if got := roleMarker(role); got != want {
			t.Errorf("roleMarker(%q) = %q, want %q", role, got, want)
		}
	}
	for tag, want := range map[string]string{search.TagCompactSummary: "[compaction summary] ", search.TagMeta: "[injected] ", "": "", "other": ""} {
		if got := tagMarker(tag); got != want {
			t.Errorf("tagMarker(%q) = %q, want %q", tag, got, want)
		}
	}
	for kind, want := range map[string]string{"summary": "[summary] ", "memory": "[memory] ", "plan": "[plan] ", "filechange": "[file] ", "main": "", "": ""} {
		if got := kindMarker(kind); got != want {
			t.Errorf("kindMarker(%q) = %q, want %q", kind, got, want)
		}
	}
}

func TestSnippetCollapsesSpaceAndCutsByRune(t *testing.T) {
	for _, tc := range []struct {
		in   string
		n    int
		want string
	}{
		{"  a\n\tb   c ", 10, "a b c"},
		{"héllo wörld", 7, "héllo w"},
		{"short", 5, "short"},
		{"", 3, ""},
	} {
		if got := snippet(tc.in, tc.n); got != tc.want {
			t.Errorf("snippet(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
		}
	}
}

// An explicit archive path is labelled with its profile folder when it has
// the archive layout, else with the file stem.
func TestPeerName(t *testing.T) {
	for p, want := range map[string]string{
		filepath.Join("profiles", "laptop", paths.ArchiveRel):       "laptop",
		filepath.Join("profiles", "desk", paths.LegacyArchiveRel):   "desk",
		filepath.Join("some", "where", "copy.sqlite"):               "copy",
		filepath.Join("some", "where", "noext"):                     "noext",
		filepath.Join("x", "session-archive", "replica.archive.db"): "replica.archive",
	} {
		if got := peerName(p); got != want {
			t.Errorf("peerName(%q) = %q, want %q", p, got, want)
		}
	}
}

func TestRepeatFlagCollectsEveryValue(t *testing.T) {
	var r repeatFlag
	for _, v := range []string{"a.db", "b.db"} {
		if err := r.Set(v); err != nil {
			t.Fatal(err)
		}
	}
	if len(r) != 2 || r[0] != "a.db" || r[1] != "b.db" || r.String() != "a.db,b.db" {
		t.Fatalf("%v %q", []string(r), r.String())
	}
}

// A file change is "?" until its tool result is known, then "ok" or "err".
func TestFileChangeStatus(t *testing.T) {
	zero, one := 0, 1
	for _, tc := range []struct {
		ok   *int
		want string
	}{{nil, "?"}, {&zero, "err"}, {&one, "ok"}} {
		if got := (fileChangeRow{ResultOK: tc.ok}).status(); got != tc.want {
			t.Errorf("status(%v) = %q, want %q", tc.ok, got, tc.want)
		}
	}
}

// An environment value wins over the default; the name the tool had before
// its rename (SESSION_ARCHIVE_*) is still read.
func TestEnvOrAndEnvDuration(t *testing.T) {
	t.Setenv("SESSION_INDEX_CLI_TEST", "")
	t.Setenv("SESSION_ARCHIVE_CLI_TEST", "")
	if got := envOr("SESSION_INDEX_CLI_TEST", "fallback"); got != "fallback" {
		t.Errorf("unset: %q", got)
	}
	if got := envDuration("SESSION_INDEX_CLI_TEST"); got != 0 {
		t.Errorf("unset duration: %v", got)
	}
	t.Setenv("SESSION_ARCHIVE_CLI_TEST", "45s")
	if got := envOr("SESSION_INDEX_CLI_TEST", "fallback"); got != "45s" {
		t.Errorf("legacy name: %q", got)
	}
	if got := envDuration("SESSION_INDEX_CLI_TEST"); got != 45*time.Second {
		t.Errorf("legacy duration: %v", got)
	}
	t.Setenv("SESSION_INDEX_CLI_TEST", "not a duration")
	if got := envOr("SESSION_INDEX_CLI_TEST", "fallback"); got != "not a duration" {
		t.Errorf("current name wins: %q", got)
	}
	if got := envDuration("SESSION_INDEX_CLI_TEST"); got != 0 {
		t.Errorf("invalid duration: %v", got)
	}
}

// With no command the usage text goes to standard error and the exit code is
// 2; asking for help prints the same text and exits 0; an unknown command is
// named and exits 2. The usage text lists every command, sorted.
func TestRunHelpAndUnknownCommand(t *testing.T) {
	setHome(t, t.TempDir())
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	wantUsage := "usage: session-index <command> [flags]\n"
	for _, n := range names {
		wantUsage += "  " + commands[n].help + "\n"
	}
	if !sort.StringsAreSorted(names) || len(names) < 20 || !strings.Contains(wantUsage, "  search [--] QUERY") || !strings.Contains(wantUsage, "  version\n") {
		t.Fatalf("command table looks wrong: %v", names)
	}
	for _, tc := range []struct {
		args []string
		code int
		err  string
	}{
		{nil, 2, wantUsage},
		{[]string{"-h"}, 0, wantUsage},
		{[]string{"--help"}, 0, wantUsage},
		{[]string{"help"}, 0, wantUsage},
		{[]string{"frobnicate"}, 2, "session-index: unknown command \"frobnicate\"\n" + wantUsage},
	} {
		r := whenRun(t, tc.args...)
		if r.code != tc.code || r.out != "" || r.err != tc.err {
			t.Errorf("run(%q) = %d, stdout %q, stderr:\n%s\nwant %d and:\n%s", tc.args, r.code, r.out, r.err, tc.code, tc.err)
		}
	}
}

// The version command prints the release version set at build time, and
// "dev" (or the module version) for a build without one.
func TestVersionCommand(t *testing.T) {
	setHome(t, t.TempDir())
	old := version
	t.Cleanup(func() { version = old })

	version = "v9.8.7"
	r := whenRun(t, "version")
	if r.code != 0 || r.out != "session-index v9.8.7\n" || r.err != "" {
		t.Fatalf("release build: %+v", r)
	}
	version = ""
	if got := versionString(); got == "" || got == "(devel)" {
		t.Fatalf("a build without a release version reports %q", got)
	}
	var out bytes.Buffer
	if code := cmdVersion(nil, &out, nil); code != 0 || out.String() != "session-index "+versionString()+"\n" {
		t.Fatalf("cmdVersion: %d %q", code, out.String())
	}
}

// Flags may come before or after the positional arguments, and everything
// after a bare "--" is positional.
func TestParseInterspersed(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		pos     string
		k       int
		wantErr bool
	}{
		{[]string{"a", "--k", "3", "b"}, "a b", 3, false},
		{[]string{"--k", "4", "a"}, "a", 4, false},
		{[]string{"a", "--", "--k", "5"}, "a --k 5", 10, false},
		{[]string{"--", "-rf"}, "-rf", 10, false},
		{nil, "", 10, false},
		{[]string{"a", "--nope"}, "", 10, true},
		{[]string{"--k", "x"}, "", 10, true},
	} {
		var errw bytes.Buffer
		fs := newFlags("t", &errw)
		k := fs.Int("k", 10, "")
		pos, err := parseInterspersed(fs, tc.args)
		if (err != nil) != tc.wantErr || (!tc.wantErr && (strings.Join(pos, " ") != tc.pos || *k != tc.k)) {
			t.Errorf("parseInterspersed(%q) = %q, k=%d, %v; want %q, k=%d, error=%v", tc.args, pos, *k, err, tc.pos, tc.k, tc.wantErr)
		}
		if tc.wantErr && errw.Len() == 0 {
			t.Errorf("parseInterspersed(%q): the flag error must be written to the error stream", tc.args)
		}
	}
}
