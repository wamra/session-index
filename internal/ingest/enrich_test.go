package ingest

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/wamra/session-index/internal/store"
)

const recapBody = "Reviewing the pricing service: the cache invalidation fix is verified and three tests remain."

func flagLine(n int, text, extra string) string {
	return fmt.Sprintf(`{"type":"user","uuid":"f%d","sessionId":"%s","timestamp":"2026-01-01T00:02:%02dZ",%s"message":{"role":"user","content":%q}}`, n, sid, n%60, extra, text) + "\n"
}

func recapLine(n int, text string) string {
	return fmt.Sprintf(`{"type":"system","subtype":"away_summary","uuid":"r%d","sessionId":"%s","timestamp":"2026-01-01T00:03:%02dZ","isMeta":false,"content":%q}`, n, sid, n%60, text+" (disable recaps in /config)") + "\n"
}

// fixture is one session with a typed prompt, a compaction summary, an
// injected line, an answer and a recap.
func fixture() string {
	return userLine(1, longText) +
		flagLine(2, "Summary of the earlier conversation: "+longText, `"isCompactSummary":true,`) +
		flagLine(3, "Base directory for this skill: "+longText, `"isMeta":true,`) +
		asstLine(4, longText) +
		recapLine(5, recapBody)
}

// state is everything the enrichment pass is responsible for.
func state(t *testing.T, st *store.Store) string {
	t.Helper()
	var b strings.Builder
	rows, err := st.DB().Query(`SELECT r.uuid, COALESCE(m.is_compact_summary,-1), COALESCE(m.is_meta,-1) FROM messages m JOIN records r ON r.id=m.record_id ORDER BY r.id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var u string
		var c, m int
		rows.Scan(&u, &c, &m)
		fmt.Fprintf(&b, "%s:%d,%d ", u, c, m)
	}
	rows.Close()
	rows, err = st.DB().Query(`SELECT r.uuid, c.session_id, c.kind, c.text FROM chunks c JOIN records r ON r.id=c.record_id WHERE c.role=? ORDER BY r.id, c.seq`, RecapRole)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var u, s, k, x string
		rows.Scan(&u, &s, &k, &x)
		fmt.Fprintf(&b, "| %s %s %s %q ", u, s, k, x)
	}
	rows.Close()
	fmt.Fprintf(&b, "| fts=%d", count(t, st, `SELECT count(*) FROM chunk_fts WHERE chunk_fts MATCH '"invalidation"'`))
	return b.String()
}

// asOlderBinary rewrites the rows above record id after into what a binary
// from before the flags and recaps would have left.
func asOlderBinary(t *testing.T, st *store.Store, after int64) {
	t.Helper()
	for _, q := range []string{
		`UPDATE messages SET is_compact_summary=NULL, is_meta=NULL WHERE record_id > ?`,
		`DELETE FROM chunk_fts WHERE rowid IN (SELECT id FROM chunks WHERE role='recap' AND record_id > ?)`,
		`DELETE FROM chunks WHERE role='recap' AND record_id > ?`,
	} {
		if _, err := st.DB().Exec(q, after); err != nil {
			t.Fatal(q, err)
		}
	}
}

func sweep(t *testing.T, st *store.Store, root string) {
	t.Helper()
	if _, err := Sweep(context.Background(), st, root, ""); err != nil {
		t.Fatal(err)
	}
}

func TestIngestWritesFlagsAndRecapChunks(t *testing.T) {
	st, root := setup(t)
	write(t, mainPath(root), fixture(), false)
	sweep(t, st, root)
	got := state(t, st)
	want := `u1:0,0 f2:1,0 f3:0,1 a4:0,0 | r5 ` + sid + ` main "` + recapBody + `" | fts=1`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if n := count(t, st, `SELECT count(*) FROM chunks WHERE role='recap' AND embedded_at IS NULL`); n != 1 {
		t.Fatalf("the recap chunk must wait for the embedder: %d", n)
	}
	// Nothing is left for the pass on lines this binary archived.
	if n, err := Enrich(context.Background(), st); err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestEnrichFillsAnEarlierArchiveOnce(t *testing.T) {
	st, root := setup(t)
	write(t, mainPath(root), fixture(), false)
	sweep(t, st, root)
	want := state(t, st)
	asOlderBinary(t, st, 0)
	if state(t, st) == want {
		t.Fatal("fixture not degraded")
	}
	ctx := context.Background()
	n, err := Enrich(ctx, st)
	if err != nil || n != 5 { // the four messages, plus the recap
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := state(t, st); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if n, err := Enrich(ctx, st); err != nil || n != 0 {
		t.Fatalf("second run: n=%d err=%v", n, err)
	}
	if got := state(t, st); got != want {
		t.Fatalf("second run changed rows: %s", got)
	}
	if mark, top := enrichMark(ctx, st.DB()), int64(count(t, st, `SELECT MAX(id) FROM records`)); mark != top {
		t.Fatalf("mark %d, newest record %d", mark, top)
	}
}

func TestEnrichResumesAfterAnInterruption(t *testing.T) {
	defer func(n int) { enrichBatch = n }(enrichBatch)
	enrichBatch = 1
	st, root := setup(t)
	write(t, mainPath(root), fixture(), false)
	sweep(t, st, root)
	want := state(t, st)
	asOlderBinary(t, st, 0)
	ctx := context.Background()
	// One batch, then the process dies.
	n, more, err := enrichOnce(ctx, st.DB())
	if err != nil || n != 1 || !more {
		t.Fatalf("n=%d more=%v err=%v", n, more, err)
	}
	mark := enrichMark(ctx, st.DB())
	if mark == 0 || state(t, st) == want {
		t.Fatalf("mark=%d: the first batch must be kept and the rest still open", mark)
	}
	// A cancelled run changes nothing and reports it.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Enrich(cctx, st); err == nil {
		t.Fatal("cancelled run returned no error")
	}
	if enrichMark(ctx, st.DB()) != mark {
		t.Fatal("cancelled run moved the mark")
	}
	n, err = Enrich(ctx, st)
	if err != nil || n != 4 {
		t.Fatalf("resume: n=%d err=%v", n, err)
	}
	if got := state(t, st); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestEnrichPicksUpLinesAnOlderBinaryArchivesLater(t *testing.T) {
	st, root := setup(t)
	p := mainPath(root)
	write(t, p, fixture(), false)
	sweep(t, st, root)
	ctx := context.Background()
	if _, err := Enrich(ctx, st); err != nil {
		t.Fatal(err)
	}
	top := int64(count(t, st, `SELECT MAX(id) FROM records`))
	// A session started before the update keeps archiving with the old binary.
	write(t, p, flagLine(6, "Stop hook feedback: "+longText, `"isMeta":true,`)+recapLine(7, "Second account: "+recapBody), true)
	sweep(t, st, root)
	want := state(t, st)
	asOlderBinary(t, st, top)
	n, err := Enrich(ctx, st)
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := state(t, st); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if !strings.Contains(want, "f6:0,1") || !strings.Contains(want, "| r7 ") {
		t.Fatalf("fixture: %s", want)
	}
}

func TestEnrichSkipsSupersededAndUnusableLines(t *testing.T) {
	st, root := setup(t)
	write(t, mainPath(root), fixture()+
		`{"type":"system","subtype":"away_summary","uuid":"r8","sessionId":"`+sid+`","content":{"not":"text"}}`+"\n"+
		`{"type":"system","subtype":"compact_boundary","uuid":"b9","sessionId":"`+sid+`","content":"Conversation compacted"}`+"\n", false)
	sweep(t, st, root)
	if n := count(t, st, `SELECT count(*) FROM chunks WHERE role='recap'`); n != 1 {
		t.Fatalf("recap chunks: %d", n)
	}
	asOlderBinary(t, st, 0)
	if _, err := st.DB().Exec(`UPDATE records SET superseded=1 WHERE uuid IN ('f2','r5')`); err != nil {
		t.Fatal(err)
	}
	n, err := Enrich(context.Background(), st)
	if err != nil || n != 3 { // u1, f3 and a4: f2 and r5 are superseded, r8 has no text
		t.Fatalf("n=%d err=%v", n, err)
	}
	if c := count(t, st, `SELECT count(*) FROM chunks WHERE role='recap'`); c != 0 {
		t.Fatalf("a superseded recap was indexed: %d", c)
	}
	if c := count(t, st, `SELECT count(*) FROM messages m JOIN records r ON r.id=m.record_id WHERE r.uuid='f2' AND m.is_meta IS NULL`); c != 1 {
		t.Fatal("a superseded line was enriched")
	}
}

func TestEnrichWalksSmallWindows(t *testing.T) {
	defer func(n int64) { enrichWindow = n }(enrichWindow)
	enrichWindow = 2
	st, root := setup(t)
	write(t, mainPath(root), fixture(), false)
	sweep(t, st, root)
	want := state(t, st)
	ctx := context.Background()
	// Nothing to do in any window: the mark still reaches the newest record.
	if _, err := st.DB().Exec(`DELETE FROM meta WHERE key=?`, enrichKey); err != nil {
		t.Fatal(err)
	}
	if n, err := Enrich(ctx, st); err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	top := int64(count(t, st, `SELECT MAX(id) FROM records`))
	if mark := enrichMark(ctx, st.DB()); mark != top {
		t.Fatalf("mark %d, newest record %d", mark, top)
	}
	asOlderBinary(t, st, 0)
	st.DB().Exec(`DELETE FROM meta WHERE key=?`, enrichKey)
	if n, err := Enrich(ctx, st); err != nil || n != 5 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := state(t, st); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestRederiveKeepsFlagsAndRecaps(t *testing.T) {
	st, root := setup(t)
	write(t, mainPath(root), fixture(), false)
	sweep(t, st, root)
	want := state(t, st)
	if _, err := Rederive(context.Background(), st, ""); err != nil {
		t.Fatal(err)
	}
	if got := state(t, st); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestRewrittenFileDropsItsRecapChunks(t *testing.T) {
	st, root := setup(t)
	p := mainPath(root)
	write(t, p, fixture(), false)
	ctx := context.Background()
	if _, err := File(ctx, st, root, p, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE chunks SET embedded_at='x'`); err != nil {
		t.Fatal(err)
	}
	write(t, p, userLine(8, "Completely different content, longer than before, x.")+recapLine(9, "Rewritten account: "+recapBody)+userLine(10, longText+longText+longText), false)
	r, err := File(ctx, st, root, p, "")
	if err != nil || !r.Reset {
		t.Fatalf("%+v %v", r, err)
	}
	got := state(t, st)
	want := `u8:0,0 u10:0,0 | r9 ` + sid + ` main "Rewritten account: ` + recapBody + `" | fts=1`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	// The superseded lines stay out when the pass runs afterwards.
	if n, err := Enrich(ctx, st); err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := state(t, st); got != want {
		t.Fatalf("after the pass: %s", got)
	}
}
