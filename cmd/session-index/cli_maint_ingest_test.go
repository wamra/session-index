package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/store"
)

func TestIngestNeedsExactlyOneSource(t *testing.T) {
	for name, args := range map[string][]string{
		"neither": {"ingest"},
		"both":    {"ingest", "--stdin-hook", "--transcript", "x.jsonl"},
	} {
		t.Run(name, func(t *testing.T) {
			_, db := givenArchive(t, archiveAbsent)
			r := whenRunWithInput(t, "{}", args...)
			thenExit(t, r, 2)
			thenStderrHas(t, r, "ingest: exactly one of --transcript or --stdin-hook is required")
			thenNoArchive(t, db)
		})
	}
}

// A hook never fails the session it runs in: whatever goes wrong, the exit
// code is 0 and nothing is printed on standard output.
func TestIngestHookNeverFails(t *testing.T) {
	t.Run("standard input is not hook JSON", func(t *testing.T) {
		_, db := givenArchive(t, archiveAbsent)
		r := whenRunWithInput(t, "this is not JSON", "ingest", "--stdin-hook")
		thenExit(t, r, 0)
		thenStderrHas(t, r, "session-index: ")
		if r.out != "" {
			t.Fatalf("stdout %q", r.out)
		}
		thenNoArchive(t, db)
	})
	t.Run("standard input never arrives", func(t *testing.T) {
		_, db := givenArchive(t, archiveAbsent)
		pr, pw := io.Pipe()
		defer pw.Close()
		stdin = pr
		t.Cleanup(func() { stdin = os.Stdin })
		r := whenRun(t, "ingest", "--stdin-hook")
		thenExit(t, r, 0)
		thenStderrHas(t, r, "session-index: timed out waiting for hook stdin; skipping")
		thenNoArchive(t, db)
	})
	t.Run("the transcript is gone", func(t *testing.T) {
		root, _ := givenArchive(t, archivePopulated)
		missing := filepath.Join(root, "proj", "99999999-9999-9999-9999-999999999999.jsonl")
		hook := fmt.Sprintf(`{"session_id":"99999999-9999-9999-9999-999999999999","transcript_path":%q,"hook_event_name":"Stop"}`, missing)
		r := whenRunWithInput(t, hook, "ingest", "--stdin-hook")
		thenExit(t, r, 0)
		thenStderrHas(t, r, "session-index: ", filepath.Base(missing))
		if r.out != "" {
			t.Fatalf("stdout %q", r.out)
		}
		// Nothing of it was archived (the failed attempt itself may be noted).
		if n := countOf(t, `SELECT count(*) FROM records`); n != 2 {
			t.Fatalf("%d records, want the 2 of the seed session", n)
		}

		// The same file named on the command line is a failure the caller sees.
		r = whenRun(t, "ingest", "--transcript", missing)
		thenExit(t, r, 1)
		thenStdoutHas(t, r, "ingested 1 files: 0 new lines, 0 new chunks, 1 failed; 0 assets archived")
	})
}

// givenProfileFolders builds a profile folder as Claude Code lays it out: the
// seed session under projects/, a subagent transcript and a saved tool result
// in the session's folder, a memory file, and one file in each of the other
// folders the archive keeps (file-history, plans, paste-cache, tasks,
// uploads). It makes projects/ the transcript root and returns the profile
// folder and the session transcript.
func givenProfileFolders(t *testing.T) (profile, transcript string) {
	t.Helper()
	profile = t.TempDir()
	root := filepath.Join(profile, "projects")
	t.Setenv("SESSION_INDEX_ROOT", root)
	transcript = givenSeedTranscript(t, root)
	givenTranscript(t, filepath.Join(root, "proj", tsid), "subagents", "agent-a1",
		userLine(tsid, "s1", "2026-01-01T00:00:03Z", "Search the repository for every use of the pangolin scheduler"))
	for rel, body := range map[string]string{
		filepath.Join("projects", "proj", tsid, "tool-results", "toolu_1.txt"): "saved tool output",
		filepath.Join("projects", "proj", "memory", "MEMORY.md"):               "# Memory\n\nThe capybara deployment notes.",
		filepath.Join("file-history", tsid, "0123abcd@v1"):                     "package main // before the edit\n",
		filepath.Join("plans", "bright-otter.md"):                              "# Plan\n\nMigrate the axolotl service.",
		filepath.Join("paste-cache", "0a1b2c.txt"):                             "pasted text",
		filepath.Join("tasks", tsid, "1.json"):                                 `{"id":"1","subject":"check"}`,
		filepath.Join("uploads", tsid, "notes.txt"):                            "uploaded notes",
	} {
		p := filepath.Join(profile, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return profile, transcript
}

// thenAssetKinds fails unless the archive holds exactly the wanted number of
// stored assets of each kind.
func thenAssetKinds(t *testing.T, db string, want map[string]int) {
	t.Helper()
	st, err := store.OpenReadOnly(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rows, err := st.DB().Query(`SELECT kind, count(*) FROM assets WHERE raw IS NOT NULL GROUP BY kind`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]int{}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			t.Fatal(err)
		}
		got[k] = n
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("assets by kind %v, want %v", got, want)
	}
}

// Ingesting one session archives its transcript, its subagent transcripts and
// every file of the session in the profile folders, on the command line and
// from a hook alike; restore writes them back.
func TestIngestArchivesTheSessionFolders(t *testing.T) {
	kinds := map[string]int{"tool-result": 1, "memory": 1, "file-history": 1, "plans": 1, "paste-cache": 1, "tasks": 1, "uploads": 1}
	t.Run("--transcript", func(t *testing.T) {
		_, db := givenArchive(t, archiveAbsent)
		_, transcript := givenProfileFolders(t)
		r := whenRun(t, "ingest", "--transcript", transcript)
		thenExit(t, r, 0)
		thenStdoutHas(t, r, "ingested 2 files: 3 new lines, 3 new chunks, 0 failed; 7 assets archived")
		thenAssetKinds(t, db, kinds)

		// Nothing is new the second time.
		r = whenRun(t, "ingest", "--transcript", transcript)
		thenExit(t, r, 0)
		thenStdoutHas(t, r, "ingested 2 files: 0 new lines, 0 new chunks, 0 failed; 0 assets archived")

		out := t.TempDir()
		r = whenRun(t, "restore", tsid, "--to", out, "--with-profile-dirs")
		thenExit(t, r, 0)
		restored := map[string]string{}
		for _, p := range strings.Split(strings.TrimSpace(r.out), "\n") {
			restored[filepath.Base(p)] = string(fileBytes(t, p))
		}
		for name, body := range map[string]string{
			"toolu_1.txt": "saved tool output", "0123abcd@v1": "package main // before the edit\n",
			"1.json": `{"id":"1","subject":"check"}`, "notes.txt": "uploaded notes",
		} {
			if restored[name] != body {
				t.Fatalf("restored %s = %q, want %q (restore printed:\n%s)", name, restored[name], body, r.out)
			}
		}
		if _, ok := restored["agent-a1.jsonl"]; !ok || restored[tsid+".jsonl"] == "" {
			t.Fatalf("transcripts not restored:\n%s", r.out)
		}

		// The plans folder is a session of its own.
		out = t.TempDir()
		r = whenRun(t, "restore", "plans:default", "--to", out)
		thenExit(t, r, 0)
		lines := strings.Split(strings.TrimSpace(r.out), "\n")
		if len(lines) != 1 || filepath.Base(lines[0]) != "bright-otter.md" || string(fileBytes(t, lines[0])) != "# Plan\n\nMigrate the axolotl service." {
			t.Fatalf("restore plans:default printed %q", r.out)
		}
	})
	t.Run("--stdin-hook", func(t *testing.T) {
		_, db := givenArchive(t, archiveAbsent)
		_, transcript := givenProfileFolders(t)
		hook := fmt.Sprintf(`{"session_id":%q,"transcript_path":%q,"hook_event_name":"SessionEnd"}`, tsid, transcript)
		r := whenRunWithInput(t, hook, "ingest", "--stdin-hook")
		thenExit(t, r, 0)
		if r.out != "" {
			t.Fatalf("a hook printed %q", r.out)
		}
		// The same three transcript lines and seven files as on the command line.
		if n := countOf(t, `SELECT count(*) FROM records WHERE type IN ('user','assistant')`); n != 3 {
			t.Fatalf("%d transcript lines archived, want 3", n)
		}
		thenAssetKinds(t, db, kinds)
	})
}

// --embed starts the background embedder; when that fails the lines are
// archived all the same.
func TestIngestEmbedStartFailureIsNotFatal(t *testing.T) {
	root, db := givenArchive(t, archiveAbsent)
	old := spawnEmbed
	t.Cleanup(func() { spawnEmbed = old })
	spawnEmbed = func(*store.Store) error { return errors.New("no such binary") }
	r := whenRun(t, "ingest", "--transcript", filepath.Join(root, "proj", tsid+".jsonl"), "--embed")
	thenExit(t, r, 0)
	thenStderrHas(t, r, "session-index: start embed: no such binary")
	thenStdoutHas(t, r, "ingested 1 files: 2 new lines")
	thenArchiveCounts(t, db, archiveCounts{1, 2, 2, 2})
}

func TestSpawnEmbedFailures(t *testing.T) {
	_, db := givenArchive(t, archivePopulated)
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	old := selfPath
	t.Cleanup(func() { selfPath = old })

	selfPath = func() (string, error) { return "", errors.New("cannot find myself") }
	if err := spawnEmbed(st); err == nil || err.Error() != "cannot find myself" {
		t.Fatalf("spawnEmbed = %v, want the selfPath error", err)
	}
	selfPath = func() (string, error) { return filepath.Join(t.TempDir(), "no-such-binary"), nil }
	if err := spawnEmbed(st); err == nil {
		t.Fatal("a binary that does not exist was started")
	}
	// The attempt is logged next to the archive even though nothing ran.
	if _, err := os.Stat(filepath.Join(filepath.Dir(db), "embed.log")); err != nil {
		t.Fatal(err)
	}
	// embed.log cannot be opened: it is a folder.
	if err := os.Remove(filepath.Join(filepath.Dir(db), "embed.log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(filepath.Dir(db), "embed.log"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := spawnEmbed(st); err == nil {
		t.Fatal("spawnEmbed wrote its log into a folder")
	}
}

func TestSweepAndBackfillFlags(t *testing.T) {
	t.Run("--all-profiles excludes --root and --profile", func(t *testing.T) {
		for _, extra := range [][]string{{"--root", "x"}, {"--profile", "laptop"}} {
			_, db := givenArchive(t, archiveAbsent)
			r := whenRun(t, append([]string{"sweep", "--all-profiles"}, extra...)...)
			thenExit(t, r, 2)
			thenStderrHas(t, r, "sweep: --all-profiles cannot be combined with --root or --profile")
			thenNoArchive(t, db)
		}
	})
	t.Run("--all-profiles without a profiles folder", func(t *testing.T) {
		_, db := givenArchive(t, archiveAbsent)
		r := whenRun(t, "sweep", "--all-profiles")
		thenExit(t, r, 1)
		thenStderrHas(t, r, "sweep: --all-profiles needs ~/.claude to resolve into a profiles directory")
		thenNoArchive(t, db)
	})
	for _, cmd := range []string{"sweep", "backfill"} {
		t.Run(cmd+" --profile names the machine the files came from", func(t *testing.T) {
			_, db := givenArchive(t, archiveAbsent)
			r := whenRun(t, cmd, "--profile", "laptop")
			thenExit(t, r, 0)
			st, err := store.OpenReadOnly(db)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			var profiles string
			if err := st.DB().QueryRow(`SELECT group_concat(DISTINCT profile) FROM files`).Scan(&profiles); err != nil {
				t.Fatal(err)
			}
			if profiles != "laptop" {
				t.Fatalf("files.profile = %q, want laptop", profiles)
			}
		})
		t.Run(cmd+" --root that does not exist", func(t *testing.T) {
			_, db := givenArchive(t, archivePopulated)
			missing := filepath.Join(t.TempDir(), "no-such-root")
			r := whenRun(t, cmd, "--root", missing)
			thenExit(t, r, 1)
			thenStderrHas(t, r, cmd, "no-such-root")
			if r.out != "" {
				t.Fatalf("stdout %q", r.out)
			}
			thenArchiveCounts(t, db, archiveCounts{1, 2, 2, 2})
		})
	}
}

// backfill --embed archives, then embeds what is pending.
func TestBackfillEmbed(t *testing.T) {
	_, db := givenArchive(t, archiveAbsent)
	t.Setenv("SESSION_INDEX_OLLAMA", fakeOllama(t).URL)
	r := whenRun(t, "backfill", "--embed")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "archived 1 files: 2 new lines, 2 new chunks", "0 chunks pending embedding")
	st, err := store.OpenReadOnly(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var embedded int
	if err := st.DB().QueryRow(`SELECT count(*) FROM chunks WHERE embedded_at IS NOT NULL AND embedded_at <> 'failed'`).Scan(&embedded); err != nil {
		t.Fatal(err)
	}
	if embedded != 2 {
		t.Fatalf("%d chunks embedded, want 2", embedded)
	}
}

// backfill --embed archives everything and still exits 1 when the embedding
// provider refuses the key: the lines are kept, the chunks stay pending.
func TestBackfillEmbedReportsARefusedKey(t *testing.T) {
	_, db := givenArchive(t, archiveAbsent)
	srv := unauthorized(t)
	t.Setenv("SA_TEST_KEY", "")
	givenConfig(t, fmt.Sprintf(`{"embed":{"provider":"openai","base_url":%q,"model":"emb-model","dims":8,"api_key_env":"SA_TEST_KEY"}}`, srv.URL))
	r := whenRun(t, "backfill", "--embed")
	thenExit(t, r, 1)
	thenStdoutHas(t, r, "archived 1 files: 2 new lines, 2 new chunks", "2 chunks pending embedding")
	thenStderrHas(t, r, "authentication failed (HTTP 401) for openai at "+srv.URL+"; check SA_TEST_KEY (unset)")
	if got := countRows(t, db, `SELECT count(*) FROM chunks WHERE embedded_at IS NULL`); got != 2 {
		t.Fatalf("%d chunks pending, want 2: a chunk was parked or embedded", got)
	}
}

// Records archived before message flags existed get them on the next sweep,
// once.
func TestSweepEnrichesEarlierRecords(t *testing.T) {
	_, db := givenArchive(t, archivePopulated)
	givenRows(t, db, `UPDATE messages SET is_compact_summary=NULL, is_meta=NULL`, `DELETE FROM meta WHERE key='enriched_through_v1'`)
	r := whenRun(t, "sweep")
	thenExit(t, r, 0)
	thenStdoutHas(t, r, "enriched 2 earlier records (message flags, recaps)")
	st, err := store.OpenReadOnly(db)
	if err != nil {
		t.Fatal(err)
	}
	var unflagged int
	err = st.DB().QueryRow(`SELECT count(*) FROM messages WHERE is_compact_summary IS NULL OR is_meta IS NULL`).Scan(&unflagged)
	st.Close()
	if err != nil || unflagged != 0 {
		t.Fatalf("%d messages still without flags (%v)", unflagged, err)
	}
	r = whenRun(t, "sweep")
	thenExit(t, r, 0)
	thenStdoutLacks(t, r, "enriched")
}

func TestHookExit(t *testing.T) {
	if got := hookExit(true); got != 0 {
		t.Fatalf("a hook that could not open the archive exits %d, want 0", got)
	}
	if got := hookExit(false); got != 1 {
		t.Fatalf("a command that could not open the archive exits %d, want 1", got)
	}
}
