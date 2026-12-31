package bddtest

// Gaps says, for every scenario tagged @gap, what is missing. A scenario for
// behaviour that is not built yet is skipped with this reason; the traceability
// test fails on a @gap scenario without a reason and on a reason without a
// @gap scenario. Remove the entry and the tag when the behaviour exists.
var Gaps = map[string]string{
	"S-RDY-05": "embedRun gives runSummarize the raw error writer (cmd_embed.go:63) and the drainLocked after it (cmd_embed.go:64) rewrites embed.last with an empty complaint, so a hook run whose summarizer model is missing leaves no record",
	"S-TIM-11": "an in-flight summarize call is cancelled with the run's context when the budget ends (summarize/run.go process, wctx), so its summary is lost",
	"S-FOL-09": "summarizeRun never embeds what it wrote (cmd_summarize.go); the summary chunks wait for the next embed run",
	"S-REC-07": "lines printed by the embed run, which the hook sends to embed.log, carry no timestamp (cmd_embed.go, common.go drainOnce)",
	"S-REC-08": "the line printed when the archive is locked, 'open archive: migrate: sqlite3: database is locked' (cmd_embed.go:32), has no timestamp; it waits 30 s for the lock first",
	"S-REC-09": "no run history exists for summarize runs; only catch-up keeps catchup.log (location runs.jsonl is a proposal)",
	"S-REC-10": "no run history exists for the hook-started embed run (location runs.jsonl is a proposal)",
	"S-REC-11": "nothing sets files.deleted_at: the row of a deleted transcript stays as it was (internal/ingest never sets deleted_at)",
	"S-LIF-09": "behaviour question: a change past the first 4 KiB of a transcript that also grew is not seen as a rewrite (ingest.go:240-249 compares only the size and the sha256 of the first 4096 bytes, as the prefixHash comment says), so the archive keeps the old line and restore returns the old bytes, while the README promises a byte-for-byte restore",
	"S-LIF-10": "known defect: after a rewrite the new live lines are numbered from MAX(line_no)+1 over the superseded rows, whose line_no is negative (ingest.go:260), so they start at 0 or below and restore refuses the session with \"line_no gap: expected 1, found 0\" (restore.go:306); the README promises a byte-for-byte restore",
	"S-DMG-08": "known defect: docs/reference.md:16 says the read commands open the archive read-only and never create or write it, yet in a folder this process cannot write every one of them fails with \"attempt to write a readonly database\"; OpenReadOnly (store.go:168-195) opens with mode=ro only, and SQLite documents that a WAL database opened read-only needs its -shm file or the immutable flag",
	"S-MSV-08": "behaviour question: an embed run whose server answered with an HTTP error is reported as \"ollama unreachable at ...\" without the status (common.go:589-590 prints no detail for provider.ErrDown, which provider.go:76-77 defines as unreachable or refusing service), while summarize keeps the detail (cmd_summarize.go:221)",
	"S-INT-04": "known defect: embed --max is enforced by a goroutine that polls the pending count every 50 ms (cmd_embed.go:49-62), so against a fast server --max 1 --batch 1 embeds every pending chunk; the comment at cmd_embed.go:42 says the overshoot is bounded to one batch",
	"S-STG-03": "behaviour question: an automatic search for words that are not identifier-shaped runs only the vector leg (search.go:538-546) and falls back to full text only when the embedder is down, so sessions archived but not yet embedded are not found; the search matrix oracle expects exactly that (internal/search/run_matrix_test.go:148-150), while an identifier query that finds no text does try vectors (search.go:522-532)",
	"S-ATT-03": "known defect: status opens the archive before it builds the report (cmd_status.go:98-101), and the open of a locked encrypted archive or of one with an encrypt marker fails, so status --json exits 1 and its own attention items for a locked key and an interrupted encrypt run (cmd_status.go:198-207) are never shown",
	"S-CUP-02": "behaviour question: catch-up runs embed and summarize in their lenient mode (cmd_catchup.go:233 and :283 drainLocked strict=false, cmd_catchup.go:265 runSummarize strict=false), which turns an unreachable server into exit 0 with a warning (common.go:589-594), so catch-up records \"ran\"; an embedder that answers wrongly does exit 1 (S-CUP-01); the reference says an embedder or summarizer failing exits 1",
	"S-MSV-11": "behaviour question: an automatic search falls back to full text only when the embedder is down (search.go:548-555); any other embedder error, such as a reply that is not JSON, fails the whole search with exit 1 (search.go:556-557)",
}
