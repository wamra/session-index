package main

import (
	"fmt"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
	"github.com/wamra/session-index/internal/store"
)

// maintOutcome is the expected result of one maintenance command.
type maintOutcome struct {
	code   int
	stdout []string // texts standard output must hold
	absent []string // texts standard output must not hold
	stderr string   // a text standard error must hold ("" = not checked)
	// after is what the archive holds afterwards; nil means there must be no
	// archive file, and locked means it must still be an encrypted file.
	after  *archiveCounts
	locked bool
}

// maintOracle states the documented result of each command: the help line of
// the command, the doc comment of its function ("empties the derived tables
// and re-derives them from records.raw", "removes derived rows whose record
// is missing", "rebuilds the own archive file", "with full also sample-verifies
// stored records") and the README (every writing command creates the archive;
// nothing opens a locked one). The seed session has two lines, each of which
// becomes one record, one message and one chunk in one file.
func maintOracle(c matrixtest.Combo) maintOutcome {
	cmd, arch := c.Get("command"), c.Get("archive")
	held := map[string]*archiveCounts{
		archiveAbsent:    nil,
		archiveEmpty:     {},
		archivePopulated: {1, 2, 2, 2},
	}[arch]
	if c.Is("flags", "unknown") {
		// A flag error is reported before the archive is opened: exit 2 and
		// the archive is as it was, whatever its state.
		return maintOutcome{code: 2, stderr: "flag provided but not defined: -no-such-flag", after: held, locked: arch == protLocked}
	}
	if arch == protLocked {
		o := maintOutcome{code: 1, stderr: "session-index unlock", locked: true}
		if cmd == "doctor" || cmd == "doctor-full" {
			o.stdout = []string{"LOCKED on this machine"}
		}
		return o
	}
	n := 0 // records the archive held before the command
	if held != nil {
		n = held.records
	}
	full := archiveCounts{1, 2, 2, 2}
	switch cmd {
	case "sweep", "ingest", "backfill":
		// The transcript on disk has two lines; those not yet archived are new.
		news := fmt.Sprintf("%d new lines, %d new chunks", 2-n, 2-n)
		o := maintOutcome{code: 0, after: &full}
		switch cmd {
		case "sweep":
			o.stdout = []string{"swept 1 files: " + news + ", 0 skipped, 0 failed"}
		case "ingest":
			o.stdout = []string{"ingested 1 files: " + news + ", 0 failed; 0 assets archived"}
		case "backfill":
			o.stdout = []string{"archived 1 files: " + news + ", 0 skipped, 0 failed", "2 chunks pending embedding"}
		}
		return o
	}
	// The other commands archive nothing: an absent archive is created empty.
	after := archiveCounts{}
	if held != nil {
		after = *held
	}
	o := maintOutcome{code: 0, after: &after}
	switch cmd {
	case "repair":
		o.stdout = []string{"repair: deleted 0 orphan messages, 0 chunks, 0 chunk_vec rows, 0 tool_fts rows; recomputed 0 sessions; rebuilt chunk_fts and tool_fts"}
	case "vacuum":
		o.stdout = []string{"vacuum: ", "reclaimed "}
	case "rebuild-derived":
		o.stdout = []string{fmt.Sprintf("re-derived %d records into %d chunks (vectors: 768 dims", n, n)}
	case "rebuild-extras":
		o.stdout = []string{"rebuild-extras: file_changes 0 -> 0, tool_outputs 0 -> 0; summaries kept 0, deleted 0; chunks deleted 0"}
	case "doctor", "doctor-full":
		o.stdout = []string{"encryption: off (plaintext archive)", "quick_check: ok", "chunk_fts integrity-check: ok", "foreign_key_check: 0 violations",
			fmt.Sprintf("records: %d  chunks: %d  pending: %d  failed: 0", n, n, n), "embed health: ok", "hooks: provided by the plugin"}
		if n == 0 {
			o.stdout = append(o.stdout, "last ingest: never")
		} else {
			o.absent = append(o.absent, "last ingest: never")
		}
		samples := []string{"integrity_check: ok", fmt.Sprintf("sample verification: %d records decompressed, 0 byte_len mismatches", n),
			"tool_outputs coverage: 0 rows = 0 tool_result blocks"}
		if cmd == "doctor-full" {
			o.stdout = append(o.stdout, samples...)
		} else {
			o.absent = append(o.absent, "\nintegrity_check:", "sample verification:", "tool_outputs coverage:")
		}
	default:
		panic("no oracle for " + c.String())
	}
	return o
}

func TestMaintenanceCommandMatrix(t *testing.T) {
	// Full: what a command prints and leaves behind depends on the command and
	// the archive state together, and a flag error must win in every state.
	m := matrixtest.Matrix{
		Name: "maintenance commands",
		Dims: []matrixtest.Dim{
			{Name: "command", Levels: []string{"sweep", "ingest", "backfill", "repair", "vacuum", "rebuild-derived", "rebuild-extras", "doctor", "doctor-full"}},
			{Name: "archive", Levels: []string{archiveAbsent, archiveEmpty, archivePopulated, protLocked}},
			{Name: "flags", Levels: []string{"valid", "unknown"}},
		},
		Strategy: matrixtest.Full,
	}
	tmpl := givenEncryptedTemplate(t)
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		var root, db string
		if c.Is("archive", protLocked) {
			db = givenProtection(t, protLocked, tmpl)
			root = defaultRoot()
		} else {
			root, db = givenArchive(t, c.Get("archive"))
		}
		transcript := givenSeedTranscript(t, root) // the empty state removed it
		givenHealthyInstall(t)
		args := map[string][]string{
			"ingest":      {"ingest", "--transcript", transcript},
			"doctor-full": {"doctor", "--full"},
		}[c.Get("command")]
		if args == nil {
			args = []string{c.Get("command")}
		}
		if c.Is("flags", "unknown") {
			args = append(args, "--no-such-flag")
		}
		want := maintOracle(c)

		r := whenRun(t, args...)

		thenExit(t, r, want.code)
		thenStdoutHas(t, r, want.stdout...)
		thenStdoutLacks(t, r, want.absent...)
		if want.stderr != "" {
			thenStderrHas(t, r, want.stderr)
		}
		switch {
		case want.locked:
			if s := fileState(t, db); s != store.FileOpaque {
				t.Fatalf("the locked archive is now %v", s)
			}
		case want.after == nil:
			thenNoArchive(t, db)
		default:
			thenArchiveCounts(t, db, *want.after)
		}
	})
}
