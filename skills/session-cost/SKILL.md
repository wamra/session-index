---
name: session-cost
description: Break down the token usage and estimated cost of one Claude Code session: per model, per agent type and subagent, per day, including advisor calls. Use when the user asks "what did this session cost", "why was that session so expensive", "which subagent used the most", or wants the usage of the current or a named session.
---

# Session cost breakdown

Find the session id first: the current session id if the user means this one, else `session-index search QUERY --json` or `session-index usage --by session --since 30d --json` (keys are session ids, `label` is the title). A unique prefix of the id is enough.

```bash
session-index usage --session ID --by none --json           # total
session-index usage --session ID --by model --json
session-index usage --session ID --by agent,model --json     # main thread vs each subagent type
session-index usage --session ID --by agent_id --limit 15 --json   # individual subagents ("-" = main thread)
session-index usage --session ID --by part --json            # main vs advisor vs declined attempts
session-index usage --session ID --by day --json
```

`session-index show ID` prints the conversation itself when the user wants to see what a costly stretch was doing.

## Reporting rules

- Lead with the total and the largest contributor, then a short table (model or agent, requests, output, cache hit rate, estimated cost).
- A response repeated in a resumed or forked session is counted once, normally in the session that made it; say so if the user compares a fork with its original.
- Costs are estimates at the Claude API list price; a subscription is not billed per token.
- The current session is archived by hooks as it runs, so its latest turns may be missing by a few minutes.
