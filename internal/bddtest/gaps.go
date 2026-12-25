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
}
