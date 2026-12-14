package ingest

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/matrixtest"
)

// lineSpec is one transcript line and the rows the archive must hold for it
// while it is live. The figures come from the documented derivation: every
// physical line is a record; a user or assistant line with a message is a
// messages row; prose of 20 characters or more is a chunk with the role of
// its message; a tool_use or a tool_result is a tool_fts row; a tool_use that
// writes a file is a file_changes row; a tool_result is a tool_outputs row;
// an assistant line with message.usage from a model is a usage row; a recap
// line is a chunk of role "recap" and no message.
type lineSpec struct {
	line    string // with its newline
	recType string // records.type
	message string // "role|is_compact_summary|is_meta|tool_names", "" for no messages row
	chunk   string // "role|text", "" for no chunk
	toolFTS int
	change  string // "tool|file_path|op|added_chars", "" for none
	outputs int
	usage   int
	title   string // "title|custom_title" of the session, for a line that sets one
}

const (
	proseA = "The pricing cache is invalidated on every quote update."
	proseB = "A follow-up question about the settlement calendar, long enough to index."
	proseC = "An earlier opening line that a rewrite of the file put first."
)

// specLine returns the line of the given kind. n makes its uuid unique.
func specLine(kind string, n int) lineSpec {
	switch kind {
	case "user-text":
		return lineSpec{line: userLine(n, proseA), recType: "user", message: "user|0|0|", chunk: "user|" + proseA}
	case "assistant-text":
		return lineSpec{line: fmt.Sprintf(`{"type":"assistant","uuid":"a%d","sessionId":"%s","timestamp":"2026-01-01T00:01:00Z","message":{"role":"assistant","id":"msg_%d","model":"claude-opus-5-5","usage":{"input_tokens":10,"output_tokens":20},"content":[{"type":"text","text":%q}]}}`, n, sid, n, proseA) + "\n",
			recType: "assistant", message: "assistant|0|0|", chunk: "assistant|" + proseA, usage: 1}
	case "assistant-tool-use":
		return lineSpec{line: fmt.Sprintf(`{"type":"assistant","uuid":"a%d","sessionId":"%s","timestamp":"2026-01-01T00:01:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_%d","name":"Write","input":{"file_path":"/work/x/out.txt","content":"hello"}}]}}`, n, sid, n) + "\n",
			recType: "assistant", message: "assistant|0|0|Write", toolFTS: 1, change: "Write|/work/x/out.txt|write|5"}
	case "tool-result":
		return lineSpec{line: fmt.Sprintf(`{"type":"user","uuid":"u%d","sessionId":"%s","timestamp":"2026-01-01T00:01:30Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_%d","content":"the command printed forty lines"}]}}`, n, sid, n) + "\n",
			recType: "user", message: "user|0|0|", toolFTS: 1, outputs: 1}
	case "compact-summary":
		return lineSpec{line: flagLine(n, proseA, `"isCompactSummary":true,`), recType: "user", message: "user|1|0|", chunk: "user|" + proseA}
	case "injected":
		return lineSpec{line: flagLine(n, proseA, `"isMeta":true,`), recType: "user", message: "user|0|1|", chunk: "user|" + proseA}
	case "recap":
		return lineSpec{line: recapLine(n, recapBody), recType: "system", chunk: RecapRole + "|" + recapBody}
	case "custom-title":
		return lineSpec{line: fmt.Sprintf(`{"type":"custom-title","customTitle":"Pricing review","sessionId":"%s"}`, sid) + "\n",
			recType: "custom-title", title: "<nil>|Pricing review"}
	case "ai-title":
		return lineSpec{line: fmt.Sprintf(`{"type":"ai-title","aiTitle":"Stale quotes","sessionId":"%s"}`, sid) + "\n",
			recType: "ai-title", title: "Stale quotes|<nil>"}
	case "tool-result-empty":
		// A result with no text and no tool_use id: nothing to index, but
		// the output is still counted.
		return lineSpec{line: fmt.Sprintf(`{"type":"user","uuid":"u%d","sessionId":"%s","timestamp":"2026-01-01T00:01:30Z","message":{"role":"user","content":[{"type":"tool_result","content":""}]}}`, n, sid) + "\n",
			recType: "user", message: "user|0|0|", outputs: 1}
	case "user-without-role":
		// The role of a message that names none is the type of its line.
		return lineSpec{line: fmt.Sprintf(`{"type":"user","uuid":"u%d","sessionId":"%s","timestamp":"2026-01-01T00:00:01Z","message":{"content":%q}}`, n, sid, proseA) + "\n",
			recType: "user", message: "user|0|0|", chunk: "user|" + proseA}
	case "progress-with-message":
		// Only user and assistant lines are messages; the tool call of any
		// other line is still searchable.
		return lineSpec{line: fmt.Sprintf(`{"type":"progress","uuid":"p%d","sessionId":"%s","message":{"role":"assistant","content":[{"type":"text","text":%q},{"type":"tool_use","id":"toolu_p%d","name":"Bash","input":{"command":"ls"}}]}}`, n, sid, proseA, n) + "\n",
			recType: "progress", toolFTS: 1}
	case "blank":
		return lineSpec{line: "\n", recType: "<blank>"}
	case "malformed":
		return lineSpec{line: `{"type":"user","uuid":"broken` + "\n", recType: "<unparseable>"}
	}
	panic("no line kind " + kind)
}

func chunksOf(specs ...lineSpec) int {
	n := 0
	for _, s := range specs {
		if s.chunk != "" {
			n++
		}
	}
	return n
}

// The stored rows of one transcript line depend on what the line is, on
// where the file sits (the session shape) and on which ingest pass sees it.
// Pairwise: 168 combinations, and the three conditions act independently
// (the line decides the derived rows, the shape their kind, the pass which
// records are live), so every pair of levels is enough.
func TestIngestLineMatrix(t *testing.T) {
	if testing.Short() {
		t.Skip("every combination opens an archive of its own: several seconds on a busy machine")
	}
	m := matrixtest.Matrix{
		Name: "ingest-line",
		Dims: []matrixtest.Dim{
			{Name: "line", Levels: []string{"user-text", "assistant-text", "assistant-tool-use", "tool-result", "compact-summary", "injected", "recap", "custom-title", "ai-title",
				"tool-result-empty", "user-without-role", "progress-with-message", "blank", "malformed"}},
			{Name: "shape", Levels: []string{shapeMain, shapeSubagent, shapeWorkflow}},
			{Name: "pass", Levels: []string{"first", "again-unchanged", "after-append", "after-rewrite"}},
		},
		Strategy: matrixtest.Pairwise,
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		st, root := setup(t)
		shape := c.Get("shape")
		path, agentID := transcriptPath(root, shape)
		k := specLine(c.Get("line"), 1)

		// Oracle: the lines that are live after the pass, the records the
		// pass superseded, and what the last File call reports.
		live := []lineSpec{k}
		superseded := 0
		var want Result
		givenTranscript(t, path, k.line)
		first := whenIngested(t, st, root, path)
		if wantFirst := (Result{NewLines: 1, NewChunks: chunksOf(k)}); first != wantFirst {
			t.Fatalf("first ingest reported %+v, want %+v", first, wantFirst)
		}
		got := first
		switch c.Get("pass") {
		case "first":
			want = first
		case "again-unchanged":
			got = whenIngested(t, st, root, path)
		case "after-append":
			follow := lineSpec{line: userLine(8, proseB), recType: "user", message: "user|0|0|", chunk: "user|" + proseB}
			givenAppended(t, path, follow.line)
			got = whenIngested(t, st, root, path)
			live = append(live, follow)
			want = Result{NewLines: 1, NewChunks: 1}
		case "after-rewrite":
			opening := lineSpec{line: userLine(9, proseC), recType: "user", message: "user|0|0|", chunk: "user|" + proseC}
			givenTranscript(t, path, opening.line, k.line)
			got = whenIngested(t, st, root, path)
			live = []lineSpec{opening, k}
			superseded = 1
			want = Result{NewLines: 2, NewChunks: 1 + chunksOf(k), Reset: true}
		}
		if got != want {
			t.Fatalf("the pass reported %+v, want %+v", got, want)
		}

		var types, messages, chunks, changes []string
		toolFTS, outputs, usageRows := 0, 0, 0
		title := "<nil>|<nil>"
		for i := 0; i < superseded; i++ {
			types = append(types, k.recType+"|1")
		}
		for _, s := range live {
			types = append(types, s.recType+"|0")
			if s.message != "" {
				messages = append(messages, s.message)
			}
			if s.chunk != "" {
				chunks = append(chunks, shape+"|"+s.chunk)
			}
			if s.change != "" {
				changes = append(changes, s.change)
			}
			toolFTS += s.toolFTS
			outputs += s.outputs
			usageRows += s.usage
			if s.title != "" {
				title = s.title
			}
		}

		thenLossless(t, st, path)
		thenRows(t, st, types, `SELECT type, superseded FROM records ORDER BY id`)
		// A superseded record is kept, with its line number freed.
		thenCount(t, st, superseded, `SELECT count(*) FROM records WHERE superseded=1 AND line_no=-id`)
		thenRows(t, st, messages, `SELECT m.role, m.is_compact_summary, m.is_meta, m.tool_names FROM messages m JOIN records r ON r.id=m.record_id ORDER BY r.line_no`)
		thenCount(t, st, 0, `SELECT count(*) FROM messages m JOIN records r ON r.id=m.record_id WHERE r.superseded=1`)
		thenRows(t, st, chunks, `SELECT c.kind, c.role, c.text FROM chunks c JOIN records r ON r.id=c.record_id WHERE r.superseded=0 ORDER BY r.line_no, c.seq`)
		thenCount(t, st, len(chunks), `SELECT count(*) FROM chunks`)
		thenCount(t, st, len(chunks), `SELECT count(*) FROM chunk_fts`)
		thenCount(t, st, toolFTS, `SELECT count(*) FROM tool_fts`)
		thenRows(t, st, changes, `SELECT tool, file_path, op, added_chars FROM file_changes ORDER BY id`)
		thenCount(t, st, len(changes), `SELECT count(*) FROM file_fts`)
		thenCount(t, st, outputs, `SELECT count(*) FROM tool_outputs`)
		thenCount(t, st, usageRows, `SELECT count(*) FROM usage`)

		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		agent := "<nil>"
		if agentID != "" {
			agent = agentID
		}
		thenRows(t, st, []string{fmt.Sprintf("%s|%s|%s|%d|%d", sid, shape, agent, fi.Size(), fi.Size())},
			`SELECT session_id, kind, agent_id, "offset", size FROM files`)
		thenRows(t, st, []string{fmt.Sprintf("%s|proj|%s|%d|%s", sid, shape, len(messages), title)},
			`SELECT session_id, project, kind, message_count, title, custom_title FROM sessions`)
	})
}

// A write that fails anywhere in the ingest of a file fails the whole file:
// nothing of the pass is stored, the file gets a retry time, a sweep leaves
// it alone until then, and the next ingest after the fault is gone stores
// everything. Full: 42 combinations, and where the pass fails interacts with
// what was already stored (a rewrite deletes before it inserts).
func TestIngestFaultMatrix(t *testing.T) {
	// The transcript writes every table an ingest touches.
	lines := []lineSpec{specLine("user-text", 1), specLine("assistant-text", 2), specLine("assistant-tool-use", 3), specLine("tool-result", 3)}
	body := lines[0].line + lines[1].line + lines[2].line + lines[3].line
	m := matrixtest.Matrix{
		Name: "ingest-fault",
		Dims: []matrixtest.Dim{
			{Name: "failing-write", Levels: []string{"insert:records", "insert:messages", "insert:chunks", "insert:file_changes", "insert:tool_outputs",
				"insert:usage", "insert:sessions", "update:files",
				"delete:messages", "delete:chunks", "delete:file_changes", "update:records",
				"missing:records", "missing:messages"}},
			{Name: "archived-before", Levels: []string{"nothing", "an-earlier-part", "a-version-since-rewritten"}},
		},
		Strategy: matrixtest.Full,
		Exclude: []matrixtest.Exclusion{
			{
				Reason: "the session row exists once the file was ingested, and an existing row is updated, not inserted, so an insert fault on sessions cannot fire",
				Match: func(c matrixtest.Combo) bool {
					return c.Is("failing-write", "insert:sessions") && !c.Is("archived-before", "nothing")
				},
			},
			{
				Reason: "only the ingest of a rewritten file deletes derived rows and marks records superseded",
				Match: func(c matrixtest.Combo) bool {
					w := c.Get("failing-write")
					return (strings.HasPrefix(w, "delete:") || w == "update:records") && !c.Is("archived-before", "a-version-since-rewritten")
				},
			},
		},
	}
	matrixtest.Run(t, m, func(t *testing.T, c matrixtest.Combo) {
		st, root := setup(t)
		path := mainPath(root)
		event, table, _ := strings.Cut(c.Get("failing-write"), ":")
		if table == "files" {
			// The write that records how far the file was read. The retry
			// time is another column of the same row and must still be set.
			event = `update of "offset"`
		}
		wantAfter := Result{NewLines: 4, NewChunks: 2}
		liveAfter, chunksAfter := 4, 2
		switch c.Get("archived-before") {
		case "nothing":
			givenTranscript(t, path, body)
		case "an-earlier-part":
			givenTranscript(t, path, userLine(7, proseB))
			whenIngested(t, st, root, path)
			givenAppended(t, path, body)
			liveAfter, chunksAfter = 5, 3
		case "a-version-since-rewritten":
			givenTranscript(t, path, body)
			whenIngested(t, st, root, path)
			givenTranscript(t, path, userLine(9, proseC), body)
			wantAfter = Result{NewLines: 5, NewChunks: 3, Reset: true}
			liveAfter, chunksAfter = 5, 3
		}
		before := archiveCounts(t, st)
		live := `SELECT count(*) FROM records WHERE superseded=0`
		liveBefore := count(t, st, live)

		var lift func()
		if event == "missing" {
			// A table the archive lacks: the pass fails as soon as it needs it.
			putBack := givenMissingTable(t, st, table)
			whenIngestFails(t, st, root, path, "no such table: "+table)
			putBack()
			lift = func() {}
		} else {
			lift = givenFailingWrite(t, st, strings.ToUpper(event), table)
			whenIngestFails(t, st, root, path, "injected fault on "+table)
		}

		// Nothing of the failed pass is stored. Only the files row of a
		// never-seen file is new: it carries the retry time.
		thenCount(t, st, liveBefore, live)
		after := archiveCounts(t, st)
		if c.Is("archived-before", "nothing") {
			if want := "files=1 records=0 messages=0 chunks=0 chunk_fts=0 tool_fts=0 sessions=0 file_changes=0 file_fts=0 tool_outputs=0 summaries=0 usage=0 assets=0 asset_fts=0 "; after != want {
				t.Fatalf("after the failed ingest:\n got %s\nwant %s", after, want)
			}
		} else if after != before {
			t.Fatalf("the failed ingest changed the archive:\n was %s\n now %s", before, after)
		}
		thenInBackoff(t, st, path, 1)
		if sum := whenSwept(t, st, root, ""); sum.Skipped != 1 || sum.Files != 0 || sum.NewLines != 0 {
			t.Fatalf("a sweep must skip a file in backoff: %+v", sum)
		}

		lift()
		if res := whenIngested(t, st, root, path); res != wantAfter {
			t.Fatalf("ingest after the fault: %+v, want %+v", res, wantAfter)
		}
		thenNotInBackoff(t, st, path)
		thenLossless(t, st, path)
		thenCount(t, st, liveAfter, live)
		thenCount(t, st, chunksAfter, `SELECT count(*) FROM chunks`)
		thenCount(t, st, 1, `SELECT count(*) FROM usage`)
		thenCount(t, st, 1, `SELECT count(*) FROM file_changes`)
		thenCount(t, st, 1, `SELECT count(*) FROM tool_outputs`)
	})
}
