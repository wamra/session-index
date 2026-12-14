package ingest

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/wamra/session-index/internal/matrixtest"
	"github.com/wamra/session-index/internal/store"
)

// savedPointer is what Claude Code writes in place of a tool output it saved
// to a file. The path is the one another machine recorded: the archived file
// is found by its trailing <slug>/<sid>/tool-results/<file>.
const savedPointer = "Output too large (2.1MB). Full output saved to: /home/u/.claude/projects/proj/" + sid + "/tool-results/big.txt"

const (
	memoryBody = "The settlement calendar skips bank holidays of both currencies."
	planBody   = "First reproduce the stale quote, then move the invalidation into the writer."
	toolSum    = "The command listed forty stale quotes."
	changeSum  = "Writes the greeting file."
	assetSum   = "A long listing of stale quotes by desk."
)

// givenFullArchive sweeps a profile that has one session using every derived
// table: prose, a compaction summary, a recap, a file write with its result,
// a tool output saved to a file, a memory file and a plan. It then adds what
// the summarizer would have: a summary of the tool output, of the saved file
// and, with changeSummary, of the file write, each with its chunk.
func givenFullArchive(t *testing.T, changeSummary bool) *store.Store {
	t.Helper()
	st, _ := setup(t)
	profDir, root := givenProfileTree(t)
	write3 := specLine("assistant-tool-use", 3)
	result := fmt.Sprintf(`{"type":"user","uuid":"u4","sessionId":"%s","timestamp":"2026-01-01T00:01:30Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_3","content":%q}]}}`, sid, savedPointer) + "\n"
	givenTranscript(t, mainPath(root),
		userLine(1, proseA), specLine("assistant-text", 2).line, write3.line, result,
		flagLine(5, proseB, `"isCompactSummary":true,`), recapLine(6, recapBody))
	mt := time.Unix(1700000000, 0)
	writeMode(t, filepath.Join(root, "proj", "memory", "notes.md"), memoryBody, 0o600, mt)
	writeMode(t, filepath.Join(root, "proj", sid, "tool-results", "big.txt"), "forty lines of stale quotes", 0o600, mt)
	writeMode(t, filepath.Join(profDir, "plans", "plan-a.md"), "# Plan A\n\n"+planBody, 0o600, mt)
	if sum := whenSwept(t, st, root, "p1"); sum.Files != 1 || sum.AssetsArchived != 3 || sum.Failed != 0 || sum.AssetsFailed != 0 {
		t.Fatalf("fixture sweep: %+v", sum)
	}

	ctx := context.Background()
	db := st.DB()
	var resultRec, changeRec, changeID, assetID int64
	var changeTS string
	if err := db.QueryRow(`SELECT record_id FROM tool_outputs WHERE asset_id IS NOT NULL`).Scan(&resultRec); err != nil {
		t.Fatalf("the saved tool output is not linked to its file: %v", err)
	}
	if err := db.QueryRow(`SELECT id, record_id, ts FROM file_changes`).Scan(&changeID, &changeRec, &changeTS); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT id FROM assets WHERE kind='tool-result'`).Scan(&assetID); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	chunk := func(rec int64, kind, ts string, seq int, text string) {
		t.Helper()
		if _, err := AddChunk(ctx, db, rec, sid, kind, "", ts, seq, text); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO summaries(record_id, idx, text, model, created_at) VALUES(?,0,?,'m','2026-01-02T00:00:00Z')`, resultRec, toolSum)
	chunk(resultRec, "summary", "2026-01-01T00:01:30Z", 1000, toolSum)
	exec(`INSERT INTO summaries(asset_id, text, model, created_at) VALUES(?,?,'m','2026-01-02T00:00:00Z')`, assetID, assetSum)
	anchor, err := AssetRecord(ctx, db, assetID, sid)
	if err != nil {
		t.Fatal(err)
	}
	chunk(anchor, "summary", mt.UTC().Format(time.RFC3339), 1000, assetSum)
	if changeSummary {
		exec(`INSERT INTO summaries(change_id, text, model, created_at) VALUES(?,?,'m','2026-01-02T00:00:00Z')`, changeID, changeSum)
		chunk(changeRec, "filechange", changeTS, 1000, ChangeChunkText("/work/x/out.txt", "Write", changeTS, changeSum))
	}
	return st
}

// archiveState describes every derived row without its ids, so the state
// before and after a pass that deletes and recreates rows can be compared.
func archiveState(t *testing.T, st *store.Store) string {
	t.Helper()
	var b strings.Builder
	section := func(name, q string) {
		rows := rowsOf(t, st, q)
		sort.Strings(rows)
		fmt.Fprintf(&b, "%s (%d)\n", name, len(rows))
		for _, r := range rows {
			b.WriteString("  " + r + "\n")
		}
	}
	section("messages", `SELECT r.uuid, m.role, m.is_compact_summary, m.is_meta, m.tool_names, m.text_len FROM messages m JOIN records r ON r.id=m.record_id`)
	section("chunks", `SELECT kind, COALESCE(role,''), seq, session_id, text FROM chunks`)
	section("chunk_fts", `SELECT count(*) FROM chunk_fts`)
	section("tool_fts", `SELECT count(*) FROM tool_fts`)
	section("file_changes", `SELECT tool, file_path, op, added_chars, result_ok, result_record_id IS NOT NULL FROM file_changes`)
	section("file_fts", `SELECT count(*) FROM file_fts`)
	section("tool_outputs", `SELECT idx, tool_use_id, saved_path IS NOT NULL, asset_id IS NOT NULL FROM tool_outputs`)
	section("summaries", `SELECT text, record_id IS NOT NULL, asset_id IS NOT NULL, change_id IS NOT NULL FROM summaries`)
	section("sessions", `SELECT session_id, kind, COALESCE(project,''), COALESCE(title,''), message_count, COALESCE(profile,'') FROM sessions`)
	// The archived files themselves, by content (their paths differ from
	// one temp folder to the next), and the archive's notes: watermarks and
	// flags by value; the embedder fingerprint, which a pass may rewrite for
	// the embedder it ran with, and the time of the index rebuild only as set.
	section("assets", `SELECT COALESCE(kind,''), COALESCE(session_id,''), size, sha256, hex(raw), deleted_at IS NOT NULL, failed_at IS NOT NULL FROM assets`)
	section("meta", `SELECT key, CASE WHEN key IN ('embedder_fingerprint','fts_nul_rebuilt') THEN 'set' ELSE value END FROM meta`)
	// Superseded records are never deleted, so only the live ones count.
	section("live records", `SELECT count(*) FROM records WHERE superseded=0`)
	return b.String()
}

// withoutEnrichMark returns state without the watermark line of Enrich, and
// that watermark ("" when there is none). An archive that was only ever
// swept has no such note; Enrich leaves it at the highest record id.
func withoutEnrichMark(state string) (rest, mark string) {
	var keep []string
	for _, l := range strings.Split(state, "\n") {
		if strings.HasPrefix(l, "  "+enrichKey+"|") {
			mark = strings.TrimPrefix(l, "  "+enrichKey+"|")
			continue
		}
		keep = append(keep, strings.Replace(l, "meta (7)", "meta (6)", 1))
	}
	return strings.Join(keep, "\n"), mark
}

// maintenanceOp is one pass over an existing archive: the state it starts
// from and the call.
type maintenanceOp struct {
	// given brings the full archive to the state the pass has work in.
	given func(t *testing.T, st *store.Store)
	run   func(ctx context.Context, st *store.Store) error
	// atomic: the pass is one transaction, so a failure changes nothing.
	// RebuildExtras is not: it commits the deletion and then calls
	// BackfillExtras, which a later run repeats.
	atomic bool
	// changeSummary says whether the archive holds the summary of the file
	// change before and after the pass: RebuildExtras deletes such summaries
	// by design, and the archive BackfillExtras starts from never had any.
	changeSummary struct{ before, after bool }
	// stops lists the write faults that must fail the pass: the writes its
	// documentation says it makes. Any other fault is on a write the pass
	// does not make in this archive, so the pass must succeed.
	stops []string
	// spared lists the tables the pass neither reads nor writes: it must
	// succeed without them. A pass that lacks any other table must fail.
	spared []string
}

func mustExec(t *testing.T, st *store.Store, qs ...string) {
	t.Helper()
	for _, q := range qs {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

var maintenanceOps = map[string]maintenanceOp{
	// Rederive empties messages, chunks, sessions, file_changes and
	// tool_outputs, unlinks and relinks the change summaries and rebuilds
	// every derived row, with the asset chunks and the pointers of saved
	// tool outputs.
	"rederive": {
		given: func(*testing.T, *store.Store) {},
		run: func(ctx context.Context, st *store.Store) error {
			_, err := Rederive(ctx, st, "fingerprint-1")
			return err
		},
		atomic: true, changeSummary: struct{ before, after bool }{true, true},
		stops: []string{"insert:messages", "insert:chunks", "insert:sessions", "insert:file_changes", "insert:tool_outputs", "insert:meta",
			"delete:chunks", "delete:file_changes", "update:summaries", "update:tool_outputs", "update:sessions"},
	},
	// RebuildExtras deletes file_changes, tool_outputs, the change summaries
	// and their chunks, re-derives the asset chunks, and re-runs
	// BackfillExtras, which inserts both tables again, links the saved
	// outputs and sets its flag.
	"rebuild-extras": {
		given: func(*testing.T, *store.Store) {},
		run: func(ctx context.Context, st *store.Store) error {
			_, err := RebuildExtras(ctx, st)
			return err
		},
		changeSummary: struct{ before, after bool }{true, false},
		stops: []string{"insert:chunks", "insert:sessions", "insert:file_changes", "insert:tool_outputs", "insert:meta",
			"delete:chunks", "delete:file_changes", "delete:summaries", "update:tool_outputs", "update:sessions"},
	},
	// Repair deletes the derived rows of superseded records and recomputes
	// their sessions. The archive holds a superseded record that still owns
	// a message, a chunk, a file change with its summary, and a tool row.
	"repair": {
		given: func(t *testing.T, st *store.Store) {
			mustExec(t, st,
				`INSERT INTO records(file_id,line_no,byte_off,byte_len,uuid,type,session_id,superseded,raw)
					SELECT file_id,-9000,0,1,'ghost','user',session_id,1,raw FROM records WHERE uuid='u1'`,
				`INSERT INTO messages(record_id,role,text,text_len) SELECT id,'user','ghost',5 FROM records WHERE uuid='ghost'`,
				`INSERT INTO chunks(record_id,session_id,kind,role,seq,text) SELECT id,session_id,'main','user',0,'a ghost chunk of a superseded record' FROM records WHERE uuid='ghost'`,
				`INSERT INTO chunk_fts(rowid,text) SELECT id,text FROM chunks WHERE text LIKE 'a ghost chunk%'`,
				`INSERT INTO file_changes(record_id,session_id,tool,file_path,op) SELECT id,session_id,'Write','/work/x/ghost.txt','write' FROM records WHERE uuid='ghost'`,
				`INSERT INTO summaries(change_id,text,model) SELECT id,'ghost change','m' FROM file_changes WHERE file_path='/work/x/ghost.txt'`,
				`INSERT INTO tool_fts(text,record_id) SELECT 'ghost tool text', id FROM records WHERE uuid='ghost'`)
		},
		run: func(ctx context.Context, st *store.Store) error {
			_, err := Repair(ctx, st)
			return err
		},
		atomic: true, changeSummary: struct{ before, after bool }{true, true},
		stops:  []string{"delete:chunks", "delete:file_changes", "delete:summaries", "update:sessions", "insert:meta"},
		spared: []string{"files"}, // "records and files are never touched"
	},
	// Enrich sets the message flags and writes the recap chunks an older
	// binary left out, then moves its watermark.
	"enrich": {
		given: func(t *testing.T, st *store.Store) { asOlderBinary(t, st, 0) },
		run: func(ctx context.Context, st *store.Store) error {
			_, err := Enrich(ctx, st)
			return err
		},
		atomic: true, changeSummary: struct{ before, after bool }{true, true},
		stops: []string{"update:messages", "insert:chunks", "insert:meta"},
		// It works on lines and their messages and chunks only.
		spared: []string{"sessions", "summaries", "assets"},
	},
	// BackfillExtras derives file_changes and tool_outputs for an archive
	// from before those tables, links the saved outputs and sets its flag.
	"backfill-extras": {
		given: func(t *testing.T, st *store.Store) {
			mustExec(t, st, `DELETE FROM file_fts`, `DELETE FROM file_changes`, `DELETE FROM tool_outputs`,
				`DELETE FROM meta WHERE key='`+extrasFlag+`'`)
		},
		run: func(ctx context.Context, st *store.Store) error {
			_, err := BackfillExtras(ctx, st)
			return err
		},
		atomic: true,
		stops:  []string{"insert:file_changes", "insert:tool_outputs", "insert:meta", "update:tool_outputs"},
		// "Chunks, vectors and summaries are not touched", nor are sessions.
		spared: []string{"sessions", "summaries"},
	},
}

// Every maintenance pass rebuilds rows from what the archive already holds.
// A pass that a failing write or a cancellation stops must leave the archive
// as it was (or, for RebuildExtras, resumable), and the next run must reach
// the same state as a run nothing interrupted; a fault on a write the pass
// does not make must not disturb it. Full: which pass makes which write is
// the interaction under test.
func TestMaintenanceFaultMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("takes several seconds")
	}
	faults := []string{"none", "cancelled",
		"insert:messages", "insert:chunks", "insert:sessions", "insert:file_changes", "insert:tool_outputs", "insert:meta",
		"delete:chunks", "delete:file_changes", "delete:summaries",
		"update:messages", "update:summaries", "update:tool_outputs", "update:sessions",
		"missing:messages", "missing:chunks", "missing:sessions", "missing:file_changes", "missing:tool_outputs",
		"missing:summaries", "missing:assets", "missing:records", "missing:files"}
	m := matrixtest.Matrix{
		Name: "maintenance-fault",
		Dims: []matrixtest.Dim{
			{Name: "pass", Levels: []string{"rederive", "rebuild-extras", "repair", "enrich", "backfill-extras"}},
			{Name: "fault", Levels: faults},
		},
		Strategy: matrixtest.Full,
	}
	// The state every pass must end in comes from ingest alone, not from the
	// pass: the fixture as swept, with or without the change summary.
	want := map[bool]string{}
	for _, with := range []bool{true, false} {
		want[with] = archiveState(t, givenFullArchive(t, with))
	}
	if want[true] == want[false] {
		t.Fatal("the change summary does not show in the archive state")
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		op := maintenanceOps[c.Get("pass")]
		fault := c.Get("fault")
		st := givenFullArchive(t, op.changeSummary.before)
		op.given(t, st)
		before := archiveState(t, st)
		final := want[op.changeSummary.after]

		event, table, _ := strings.Cut(fault, ":")
		mustFail := event == "cancelled" || event == "missing"
		for _, s := range op.stops {
			mustFail = mustFail || s == fault
		}
		for _, s := range op.spared {
			if event == "missing" && s == table {
				mustFail = false
			}
		}
		ctx := context.Background()
		lift := func() {}
		switch {
		case fault == "cancelled":
			cctx, cancel := context.WithCancel(ctx)
			cancel()
			ctx = cctx
		case event == "missing":
			lift = givenMissingTable(t, st, table)
		case fault != "none":
			lift = givenFailingWrite(t, st, strings.ToUpper(event), table)
		}
		// thenFinal: the archive is as a plain sweep leaves it, and only
		// Enrich has left its watermark, at the last record.
		thenFinal := func(after string) {
			t.Helper()
			got, mark := withoutEnrichMark(archiveState(t, st))
			if got != final {
				t.Fatalf("state after %s:\n%s\nwant:\n%s", after, got, final)
			}
			wantMark := ""
			if c.Is("pass", "enrich") {
				wantMark = rowsOf(t, st, `SELECT max(id) FROM records`)[0]
			}
			if mark != wantMark {
				t.Fatalf("enrich watermark %q after %s, want %q", mark, after, wantMark)
			}
		}
		err := op.run(ctx, st)
		lift()
		if !mustFail {
			if err != nil {
				t.Fatalf("the fault is not on anything the pass uses, yet it failed: %v", err)
			}
			thenFinal("the pass")
			return
		}
		if err == nil {
			t.Fatal("the pass succeeded although the fault is on something it uses")
		}
		switch event {
		case "cancelled":
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("error %v, want the cancellation", err)
			}
		case "missing":
			if !strings.Contains(err.Error(), "no such table: ") || !strings.Contains(err.Error(), table) {
				t.Fatalf("error %v does not name the missing table", err)
			}
		default:
			if !strings.Contains(err.Error(), "injected fault on "+table) {
				t.Fatalf("error %v does not name the failed write", err)
			}
		}
		if op.atomic || fault == "cancelled" {
			if got := archiveState(t, st); got != before {
				t.Fatalf("the failed pass changed the archive:\n%s\nwas:\n%s", got, before)
			}
		}
		if err := op.run(context.Background(), st); err != nil {
			t.Fatalf("the run after the fault: %v", err)
		}
		thenFinal("the run that followed the fault")
	})
}

// The figures each pass reports for the full archive.
func TestMaintenanceReports(t *testing.T) {
	ctx := context.Background()
	t.Run("rederive", func(t *testing.T) {
		st := givenFullArchive(t, true)
		// Six transcript lines and the three anchor records of the assets
		// that own chunks (memory file, plan, saved tool output).
		n, err := Rederive(ctx, st, "fingerprint-1")
		if err != nil || n != 9 {
			t.Fatalf("n=%d err=%v", n, err)
		}
		thenRows(t, st, []string{"fingerprint-1"}, `SELECT value FROM meta WHERE key='embedder_fingerprint'`)
		thenRows(t, st, []string{"1"}, `SELECT value FROM meta WHERE key=?`, extrasFlag)
	})
	t.Run("rebuild-extras", func(t *testing.T) {
		st := givenFullArchive(t, true)
		rep, err := RebuildExtras(ctx, st)
		want := ExtrasReport{FileChangesBefore: 1, FileChangesAfter: 1, ToolOutputsBefore: 1, ToolOutputsAfter: 1,
			SummariesKept: 1, SummariesDeleted: 1, ChunksDeleted: 1}
		if err != nil || rep != want {
			t.Fatalf("%+v %v, want %+v", rep, err, want)
		}
	})
	t.Run("rebuild-extras drops the summary of an output that is gone", func(t *testing.T) {
		st := givenFullArchive(t, false)
		// A summary of a second output of the same record, which the line
		// does not have.
		mustExec(t, st,
			`INSERT INTO summaries(record_id, idx, text, model) SELECT record_id, 7, 'summary of a vanished output', 'm' FROM tool_outputs`,
			`INSERT INTO chunks(record_id,session_id,kind,seq,text) SELECT record_id,'`+sid+`','summary',1007,'summary of a vanished output' FROM tool_outputs`,
			`INSERT INTO chunk_fts(rowid,text) SELECT id,text FROM chunks WHERE seq=1007`)
		rep, err := RebuildExtras(ctx, st)
		want := ExtrasReport{FileChangesBefore: 1, FileChangesAfter: 1, ToolOutputsBefore: 1, ToolOutputsAfter: 1,
			SummariesKept: 1, SummariesDeleted: 1, ChunksDeleted: 1}
		if err != nil || rep != want {
			t.Fatalf("%+v %v, want %+v", rep, err, want)
		}
		thenCount(t, st, 0, `SELECT count(*) FROM chunks WHERE seq=1007`)
		thenCount(t, st, 0, `SELECT count(*) FROM summaries WHERE idx=7`)
	})
	t.Run("repair", func(t *testing.T) {
		st := givenFullArchive(t, true)
		maintenanceOps["repair"].given(t, st)
		rep, err := Repair(ctx, st)
		want := RepairReport{Messages: 1, Chunks: 1, ToolFTS: 1, FileChanges: 1, Summaries: 1, Sessions: 1}
		if err != nil || rep != want {
			t.Fatalf("%+v %v, want %+v", rep, err, want)
		}
	})
	t.Run("backfill-extras", func(t *testing.T) {
		st := givenFullArchive(t, false)
		maintenanceOps["backfill-extras"].given(t, st)
		// The five lines that carry a message are inspected; the recap
		// line has none.
		n, err := BackfillExtras(ctx, st)
		if err != nil || n != 5 {
			t.Fatalf("n=%d err=%v", n, err)
		}
		if n, err := BackfillExtras(ctx, st); err != nil || n != 0 {
			t.Fatalf("second run: n=%d err=%v", n, err)
		}
	})
}

// A pass on an archive whose connection is closed reports the error.
func TestMaintenanceOnClosedArchive(t *testing.T) {
	for name, op := range maintenanceOps {
		t.Run(name, func(t *testing.T) {
			st, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
			if err != nil {
				t.Fatal(err)
			}
			st.Close()
			if err := op.run(context.Background(), st); err == nil || !strings.Contains(err.Error(), "closed") {
				t.Fatalf("error %v, want one that says the database is closed", err)
			}
		})
	}
}
