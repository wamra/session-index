---
name: usage-report
description: Report Claude Code token usage and estimated cost from the session archive: totals, by model, day, week, month, project, session, agent, skill or effort. Use when the user asks "how much did I use", "what did this week cost", "usage by model", "which project used the most tokens", or wants usage numbers for a period.
---

# Usage report

`session-index usage` reads the archive's `usage` table: one row per API response, counted once however many transcript lines repeat it, with advisor calls and fallback attempts as their own rows.

## Run

```bash
session-index usage --json                          # by model, all time
session-index usage --by day --since 30d --json     # history
session-index usage --by project --since 7d --json
session-index usage --by agent,model --json         # combine dimensions
session-index usage --by none --since 24h --json    # totals only
```

- `--by`: `model`, `family`, `day`, `week`, `month`, `session`, `project`, `agent`, `agent_id`, `kind`, `skill`, `effort`, `profile`, `part`; comma-separated to combine.
- Filters: `--since 7d|24h|YYYY-MM-DD`, `--until`, `--project S`, `--model S`, `--session ID`, `--agent TYPE` (`main` = main thread), `--kind main|subagent|workflow`, `--profile NAME`.
- `--limit 0` returns every group. Without `--json` it prints a table.
- The report covers this machine and every peer archive it can read (other machines or profiles); `archives` in the output names them, `--by profile` splits by machine, `--own` keeps to this machine. A peer that cannot be read is named on stderr: say the total leaves it out.
- `session-index usage prices [--json]` lists the prices in use and whether each comes from the built-in list or the `pricing` section of the config.

Each group has `requests`, `sessions`, `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_write_5m_tokens`, `cache_write_1h_tokens`, `thinking_tokens`, `web_search_requests`, `cost_usd`, `unpriced_tokens`, `cache_hit_rate`, `cost_per_request_usd`, `output_per_request`.

## Reporting rules

- `cost_usd` is an estimate: the Claude API list price on the `pricing_as_of` date in the output. A subscription is not billed per token. Say "estimated, at API list price" once.
- Local models cost $0 unless the config prices them. `unpriced_tokens` > 0 means a Claude model has no known price; name that gap, and that a `pricing` entry in the config closes it.
- A session archived by an older session-index has no usage rows until `session-index usage backfill` reads it; a recent session that is missing or shows no cost is that case.
- If stderr says the archive has history from before usage tracking, tell the user to run `session-index usage backfill` (reads archived lines, a few seconds, changes nothing else) and that numbers are incomplete until then. Do not run it without asking.
- Lead with the answer (one number or a short table), then at most three observations. Do not paste the raw JSON.
