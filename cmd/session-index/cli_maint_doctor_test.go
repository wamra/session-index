package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/paths"
	"github.com/wamra/session-index/internal/zst"
)

// sqlBlob is b as a SQL blob literal.
func sqlBlob(b []byte) string { return "X'" + hex.EncodeToString(b) + "'" }

// Each row damages a healthy archive in one way; doctor must name exactly
// that finding, and fail only for the ones its doc comment calls a problem
// (unresolved pointers and failed assets are listed but are not failures).
func TestDoctorFindings(t *testing.T) {
	const firstRecord = `(SELECT min(id) FROM records)`
	hello := []byte("hello")
	sum := sha256.Sum256(hello)
	goodAsset := fmt.Sprintf(`INSERT INTO assets(path, kind, size, sha256, raw) VALUES('/p/good.txt','memory',5,'%s',%s)`, hex.EncodeToString(sum[:]), sqlBlob(zst.Compress(hello)))
	for _, c := range []struct {
		name  string
		full  bool
		stmts []string
		code  int
		want  []string
	}{
		{"nothing damaged", true, nil, 0, []string{
			"foreign_key_check: 0 violations", "tool-result pointers: 0, resolved to an archived asset: 0, unresolved: 0",
			"sample verification: 2 records decompressed, 0 byte_len mismatches", "sample verification: 0 assets decompressed, 0 sha256/size mismatches",
			"tool_outputs coverage: 0 rows = 0 tool_result blocks in live records"}},
		{"a row whose parent is missing", false,
			[]string{`INSERT INTO tool_outputs(record_id, idx) VALUES(9999, 0)`}, 1,
			[]string{"foreign_key_check: 1 VIOLATIONS", "  tool_outputs rowid 1 -> missing records"}},
		{"an asset that could not be archived", false,
			[]string{`INSERT INTO assets(path, kind, failed_at, fail_reason) VALUES('/p/gone.txt','tool-result','2026-01-05T00:00:00Z','file vanished')`}, 0,
			[]string{"assets: 0 (0 B)", "failed assets: 1 (retried with backoff on the next sweep)", "  failed asset /p/gone.txt: file vanished (2026-01-05T00:00:00Z)"}},
		{"a tool result saved to a file that was never archived", false,
			[]string{`INSERT INTO tool_outputs(record_id, idx, saved_path) VALUES(` + firstRecord + `, 0, '/p/tool-results/out.txt')`,
				`INSERT INTO tool_outputs(record_id, idx, saved_path) VALUES(` + firstRecord + `, 1, '/p/tool-results/out.txt')`}, 0,
			[]string{"tool-result pointers: 2, resolved to an archived asset: 0, unresolved: 2",
				"  unresolved (file not archived; expected only if deleted before archiving): /p/tool-results/out.txt (x2)"}},
		{"a summary of nothing", false,
			[]string{`INSERT INTO summaries(text) VALUES('orphan')`}, 1,
			[]string{"summaries without a target: 1 (run repair)"}},
		{"a summary chunk whose summary is gone", false,
			[]string{`INSERT INTO chunks(record_id, session_id, kind, text) VALUES(` + firstRecord + `, 's', 'summary', 'x')`}, 1,
			[]string{"summary chunks without a source summary: 1 (run repair)"}},
		{"a file-change chunk whose summary is gone", false,
			[]string{`INSERT INTO chunks(record_id, session_id, kind, text) VALUES(` + firstRecord + `, 's', 'filechange', 'x')`}, 1,
			[]string{"filechange chunks without a source change summary: 1 (run repair)"}},
		{"a record whose stored length is wrong", true,
			[]string{`UPDATE records SET byte_len = byte_len + 5 WHERE id = ` + firstRecord}, 1,
			[]string{"sample verification: 2 records decompressed, 1 byte_len mismatches"}},
		{"records that do not decompress", true,
			[]string{`UPDATE records SET raw = X'00010203'`}, 1,
			[]string{"sample verification: 2 records decompressed, 2 byte_len mismatches"}},
		{"an asset whose content does not match its hash", true,
			[]string{goodAsset, `INSERT INTO assets(path, kind, size, sha256, raw) VALUES('/p/bad.txt','memory',5,'00',` + sqlBlob(zst.Compress(hello)) + `)`}, 1,
			[]string{"assets: 2 (10 B)", "sample verification: 2 assets decompressed, 1 sha256/size mismatches"}},
		{"a good asset alone", true, []string{goodAsset}, 0,
			[]string{"assets: 1 (5 B)", "sample verification: 1 assets decompressed, 0 sha256/size mismatches"}},
		{"a tool output no record accounts for", true,
			[]string{`INSERT INTO tool_outputs(record_id, idx, inline_bytes) VALUES(` + firstRecord + `, 0, 3)`}, 1,
			[]string{"tool_outputs coverage: MISMATCH 1 rows vs 0 tool_result blocks (run rebuild-derived)"}},
		{"a last-seen time that is not a time", false,
			[]string{`UPDATE files SET last_seen = 'some day'`}, 0,
			[]string{"last ingest: some day\n"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, db := givenArchive(t, archivePopulated)
			givenHealthyInstall(t)
			givenRows(t, db, c.stmts...)
			args := []string{"doctor"}
			if c.full {
				args = append(args, "--full")
			}
			r := whenRun(t, args...)
			thenExit(t, r, c.code)
			thenStdoutHas(t, r, c.want...)
		})
	}
}

// doctor reports a provider setup it cannot use as FAILED lines, not an abort.
func TestDoctorProviderFindings(t *testing.T) {
	t.Run("an invalid config file", func(t *testing.T) {
		givenArchive(t, archivePopulated)
		givenHealthyInstall(t)
		givenConfig(t, `{"embed": {"provider": "no-such-provider"}}`)
		r := whenRun(t, "doctor")
		thenExit(t, r, 1)
		thenStdoutHas(t, r, "quick_check: ok", "config: "+configPath(), "config: FAILED: ", "no-such-provider")
		thenStdoutLacks(t, r, "embed health:")
	})
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("the summary provider rejects the key, summaries enabled=%v", enabled), func(t *testing.T) {
			givenArchive(t, archivePopulated)
			givenHealthyInstall(t)
			srv := unauthorized(t)
			t.Setenv("SA_TEST_KEY", "x")
			givenConfig(t, fmt.Sprintf(`{"summarize": {"provider": "openai", "base_url": %q, "model": "sum-model", "api_key_env": "SA_TEST_KEY", "enabled": %v, "kinds": ["tool_output", "asset"], "max_input_chars": 1200}}`, srv.URL, enabled))
			r := whenRun(t, "doctor")
			// Summaries that are switched off cannot fail the check.
			want := 1
			if !enabled {
				want = 0
			}
			thenExit(t, r, want)
			thenStdoutHas(t, r,
				fmt.Sprintf("summarize: provider=openai base_url=%s model=sum-model enabled=%v", srv.URL, enabled),
				"summarize api key env: SA_TEST_KEY",
				"summarize kinds: tool_output, asset; max_input_chars: 1200",
				"summarize health: FAILED: authentication failed (HTTP 401) for openai at "+srv.URL+"; check SA_TEST_KEY (set)",
				"embed health: ok")
		})
	}
}

// Warnings about where the archive is.
func TestDoctorAndStatsLocationWarnings(t *testing.T) {
	t.Run("both archive file names exist", func(t *testing.T) {
		_, db := givenArchive(t, archivePopulated)
		givenHealthyInstall(t)
		other := filepath.Join(filepath.Dir(db), paths.ArchiveName)
		if filepath.Base(db) == paths.ArchiveName {
			other = filepath.Join(filepath.Dir(db), paths.LegacyArchiveName)
		}
		if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		want := "WARNING: " + other + " also exists but is not used; the archive in use is " + filepath.Base(db)
		for _, cmd := range []string{"stats", "doctor"} {
			r := whenRun(t, cmd)
			thenExit(t, r, 0)
			thenStdoutHas(t, r, want)
		}
	})
	t.Run("the archive is in a synced folder", func(t *testing.T) {
		givenArchive(t, archiveAbsent)
		givenHealthyInstall(t)
		db := filepath.Join(t.TempDir(), "Dropbox", "claude", "archive.sqlite")
		t.Setenv("SESSION_INDEX_DB", db)
		// sweep warns once and leaves a marker; doctor repeats it every time.
		r := whenRun(t, "sweep")
		thenExit(t, r, 0)
		thenStderrHas(t, r, "warning: the archive database "+db+" appears to be under a cloud-synced folder", "This is shown once")
		if _, err := os.Stat(filepath.Join(filepath.Dir(db), cloudWarnMarker)); err != nil {
			t.Fatal(err)
		}
		r = whenRun(t, "sweep")
		thenExit(t, r, 0)
		if strings.Contains(r.err, "cloud-synced") {
			t.Fatalf("the warning was repeated: %s", r.err)
		}
		for i := 0; i < 2; i++ {
			r = whenRun(t, "doctor")
			thenExit(t, r, 0)
			thenStdoutHas(t, r, "WARNING: database appears to be under a cloud-synced folder")
		}
	})
}

// With the plugin enabled, doctor shows the version of the binary the plugin
// runs next to its own.
func TestDoctorPluginBinary(t *testing.T) {
	setup := func(t *testing.T, script string) (dir string) {
		givenArchive(t, archivePopulated)
		givenHealthyInstall(t)
		dir = filepath.Join(t.TempDir(), "plugin")
		if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if script != "" {
			if err := os.WriteFile(filepath.Join(dir, "bin", "session-index"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		reg := filepath.Join(filepath.Dir(settingsPathDefault()), "plugins", "installed_plugins.json")
		if err := os.MkdirAll(filepath.Dir(reg), 0o755); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"plugins": {"session-index@wammy-plugins": [{"installPath": %q}]}}`, dir)
		if err := os.WriteFile(reg, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Run("no install path recorded", func(t *testing.T) {
		givenArchive(t, archivePopulated)
		givenHealthyInstall(t)
		r := whenRun(t, "doctor")
		thenExit(t, r, 0)
		thenStdoutHas(t, r, "plugin binary: install path not recorded in installed_plugins.json")
	})
	t.Run("the recorded binary is missing", func(t *testing.T) {
		dir := setup(t, "")
		r := whenRun(t, "doctor")
		thenExit(t, r, 0) // informational
		thenStdoutHas(t, r, "WARNING: plugin binary: cannot run "+filepath.Join(dir, "bin", "session-index"))
	})
	if runtime.GOOS == "windows" {
		t.Skip("the fake plugin binary is a shell script")
	}
	t.Run("another version", func(t *testing.T) {
		dir := setup(t, "echo session-index 9.9.9\n")
		r := whenRun(t, "doctor")
		thenExit(t, r, 0)
		thenStdoutHas(t, r, "plugin binary: 9.9.9 ("+dir+"; this binary is "+versionString()+")")
	})
	t.Run("the same version", func(t *testing.T) {
		dir := setup(t, "echo session-index "+versionString()+"\n")
		r := whenRun(t, "doctor")
		thenExit(t, r, 0)
		thenStdoutHas(t, r, "plugin binary: "+versionString()+" ("+dir+"; same as this binary)")
	})
}
