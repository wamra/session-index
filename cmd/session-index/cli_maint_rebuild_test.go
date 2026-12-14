package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/embed"
	"github.com/wamra/session-index/internal/store"
	"github.com/wamra/session-index/internal/summarize"
)

// The commands that rewrite derived data do not run next to an embedder or a
// summarizer: they say which one is running, change nothing, and work once
// it is gone.
func TestMaintenanceCommandsYieldToRunningJobs(t *testing.T) {
	for _, c := range []struct {
		cmd, job, stderr string
	}{
		{"repair", "embed", "repair: embed running, retry"},
		{"vacuum", "embed", "vacuum: embed running, retry"},
		{"rebuild-derived", "embed", "rebuild-derived: embed running, retry"},
		{"rebuild-extras", "embed", "rebuild-extras: embed running, retry"},
		{"rebuild-extras", "summarize", "rebuild-extras: summarize running, retry"},
	} {
		t.Run(c.cmd+" while "+c.job+" runs", func(t *testing.T) {
			_, db := givenArchive(t, archivePopulated)
			st, err := store.Open(db)
			if err != nil {
				t.Fatal(err)
			}
			var release func()
			if c.job == "embed" {
				lk, err := embed.TryLock(st)
				if err != nil {
					t.Fatal(err)
				}
				release = lk.Release
			} else {
				lk, err := summarize.TryLock(st)
				if err != nil {
					t.Fatal(err)
				}
				release = lk.Release
			}
			r := whenRun(t, c.cmd)
			release()
			st.Close()
			thenExit(t, r, 1)
			thenStderrHas(t, r, c.stderr)
			if r.out != "" {
				t.Fatalf("stdout %q", r.out)
			}
			thenArchiveCounts(t, db, archiveCounts{1, 2, 2, 2})

			thenExit(t, whenRun(t, c.cmd), 0)
			thenArchiveCounts(t, db, archiveCounts{1, 2, 2, 2})
		})
	}
}

// vacuum gives the space of deleted rows back and says how much; only the
// own archive is ever vacuumed.
func TestVacuumReclaimsSpace(t *testing.T) {
	_, db := givenArchive(t, archivePopulated)
	const blob = 2 << 20
	givenRows(t, db, fmt.Sprintf(`INSERT INTO meta(key, value) VALUES('ballast', hex(zeroblob(%d)))`, blob/2))
	givenRows(t, db, `DELETE FROM meta WHERE key='ballast'`)

	r := whenRun(t, "vacuum", "--db", filepath.Join(t.TempDir(), "peer.sqlite"))
	thenExit(t, r, 2)
	thenStderrHas(t, r, "vacuum: --db is not allowed: only the own archive is ever vacuumed")

	r = whenRun(t, "vacuum")
	thenExit(t, r, 0)
	var before, after string
	var reclaimed int64
	line := strings.NewReplacer(" KiB", "KiB", " MiB", "MiB", " B ", "B ").Replace(strings.TrimSpace(r.out))
	if _, err := fmt.Sscanf(line, "vacuum: %s -> %s reclaimed %d bytes", &before, &after, &reclaimed); err != nil {
		t.Fatalf("vacuum printed %q: %v", r.out, err)
	}
	if reclaimed < blob {
		t.Fatalf("reclaimed %d bytes, want at least the %d deleted (%q)", reclaimed, blob, r.out)
	}
	fi, err := os.Stat(db)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() >= blob {
		t.Fatalf("the archive is still %d bytes after vacuum", fi.Size())
	}
	if _, err := os.Stat(db + "-wal"); err == nil {
		if wal, _ := os.Stat(db + "-wal"); wal.Size() != 0 {
			t.Fatalf("-wal is %d bytes after vacuum", wal.Size())
		}
	}
	thenArchiveCounts(t, db, archiveCounts{1, 2, 2, 2})
}

// rebuild-derived refuses before it empties anything when the configured
// embedder cannot refill the tables.
func TestRebuildDerivedChecksTheEmbedderFirst(t *testing.T) {
	t.Run("an invalid config file", func(t *testing.T) {
		_, db := givenArchive(t, archivePopulated)
		givenConfig(t, `{"embed": {"provider": "no-such-provider"}}`)
		before := derivedCounts(t, db)
		r := whenRun(t, "rebuild-derived")
		thenExit(t, r, 1)
		thenStderrHas(t, r, "config "+configPath(), "no-such-provider")
		if got := derivedCounts(t, db); got != before {
			t.Fatalf("derived rows %v -> %v", before, got)
		}
	})
	t.Run("a model of unknown size whose provider does not answer", func(t *testing.T) {
		_, db := givenArchive(t, archivePopulated)
		srv := unauthorized(t)
		cfg := givenConfig(t, fmt.Sprintf(`{"embed": {"provider": "openai", "base_url": %q, "model": "emb-model"}}`, srv.URL))
		before := derivedCounts(t, db)
		r := whenRun(t, "rebuild-derived")
		thenExit(t, r, 1)
		thenStderrHas(t, r, "rebuild-derived: cannot detect embedding dimensions (", "); set embed.dims in "+cfg)
		if got := derivedCounts(t, db); got != before {
			t.Fatalf("derived rows %v -> %v", before, got)
		}
	})
	t.Run("a model of unknown size is asked once for its size", func(t *testing.T) {
		_, db := givenArchive(t, archivePopulated)
		srv := fakeOpenAI(t, 16, nil)
		givenConfig(t, fmt.Sprintf(`{"embed": {"provider": "openai", "base_url": %q, "model": "emb-model"}}`, srv.URL))
		r := whenRun(t, "rebuild-derived")
		thenExit(t, r, 0)
		thenStdoutHas(t, r, "re-derived 2 records into 2 chunks (vectors: 16 dims, embedder openai|emb-model|16")
		st, err := store.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if d, err := store.EffectiveVecDims(st.DB()); err != nil || d != 16 {
			t.Fatalf("the archive stores %d-dim vectors (%v), want 16", d, err)
		}
	})
}

func TestRestoreArguments(t *testing.T) {
	for _, c := range []struct {
		name   string
		args   []string // "OUT" is replaced by a new folder
		code   int
		stderr string
	}{
		{"no session", []string{"restore", "--to", "OUT"}, 2, "restore: exactly one SESSION_ID is required"},
		{"two sessions", []string{"restore", tsid, "other", "--to", "OUT"}, 2, "restore: exactly one SESSION_ID is required"},
		{"unknown flag", []string{"restore", tsid, "--no-such-flag"}, 2, "restore: exactly one SESSION_ID is required"},
		{"no target", []string{"restore", tsid}, 2, "restore: exactly one of --to DIR or --in-place is required"},
		{"two targets", []string{"restore", tsid, "--to", "OUT", "--in-place"}, 2, "restore: exactly one of --to DIR or --in-place is required"},
		{"a session that is not archived", []string{"restore", "0000dead", "--to", "OUT"}, 1, "0000dead"},
		{"a profile folder that is not archived", []string{"restore", "plans:nobody", "--to", "OUT"}, 1, "restore: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			givenArchive(t, archivePopulated)
			out := filepath.Join(t.TempDir(), "out")
			args := append([]string{}, c.args...)
			for i, a := range args {
				if a == "OUT" {
					args[i] = out
				}
			}
			r := whenRun(t, args...)
			thenExit(t, r, c.code)
			thenStderrHas(t, r, c.stderr)
			if r.out != "" {
				t.Fatalf("stdout %q", r.out)
			}
			if entries, _ := os.ReadDir(out); len(entries) != 0 {
				t.Fatalf("%d entries were written to %s", len(entries), out)
			}
		})
	}
	t.Run("no archive", func(t *testing.T) {
		_, db := givenArchive(t, archiveAbsent)
		r := whenRun(t, "restore", tsid, "--to", filepath.Join(t.TempDir(), "out"))
		thenExit(t, r, 1)
		thenStderrHas(t, r, "open archive: no archive at "+db)
		thenNoArchive(t, db)
	})
}

// restore writes a session's transcript byte for byte, to a folder or back
// to where it was; a prefix of the id is enough.
func TestRestoreWritesTheTranscript(t *testing.T) {
	root, _ := givenArchive(t, archivePopulated)
	original := filepath.Join(root, "proj", tsid+".jsonl")
	want := fileBytes(t, original)

	out := filepath.Join(t.TempDir(), "out")
	r := whenRun(t, "restore", tsid[:8], "--to", out)
	thenExit(t, r, 0)
	placed := filepath.Join(out, "proj", tsid+".jsonl")
	if strings.TrimSpace(r.out) != placed {
		t.Fatalf("restore printed %q, want %q", r.out, placed)
	}
	if got := fileBytes(t, placed); string(got) != string(want) {
		t.Fatalf("restored transcript differs:\n%s", got)
	}

	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	r = whenRun(t, "restore", tsid, "--in-place")
	thenExit(t, r, 0)
	if got := fileBytes(t, original); string(got) != string(want) {
		t.Fatalf("transcript restored in place differs:\n%s", got)
	}
}

// stats on an archive it cannot read in full reports the failing query and
// exits 1; it never prints a partial table as if it were complete.
func TestStatsErrors(t *testing.T) {
	t.Run("unknown flag", func(t *testing.T) {
		givenArchive(t, archivePopulated)
		r := whenRun(t, "stats", "--no-such-flag")
		thenExit(t, r, 2)
		thenStderrHas(t, r, "flag provided but not defined: -no-such-flag")
	})
	t.Run("the records table has no timestamps", func(t *testing.T) {
		_, db := givenArchive(t, archivePopulated)
		givenRows(t, db, `ALTER TABLE records RENAME COLUMN ts TO ts_gone`)
		r := whenRun(t, "stats")
		thenExit(t, r, 1)
		thenStderrHas(t, r, "stats: ", "no such column: ts")
		thenStdoutLacks(t, r, "oldest record ts", "sessions by kind")
	})
}
