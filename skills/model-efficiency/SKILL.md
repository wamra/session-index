---
name: model-efficiency
description: Analyse how efficiently Claude models are being used: cost share per model, cache hit rate, cache write mix, output per request, effort levels, and which agent types run on which model, with concrete suggestions. Use when the user asks "am I using the right models", "where is my usage going", "how do I cut usage", "is caching working", or asks about model or effort efficiency.
---

# Model efficiency review

Work from data, in this order. Use a period the user named, else `--since 30d`.

```bash
session-index usage --by model --since 30d --limit 0 --json
session-index usage --by agent,model --since 30d --limit 0 --json
session-index usage --by effort,model --since 30d --limit 0 --json
session-index usage --by part --since 30d --json          # main vs advisor vs declined attempts
session-index usage --by week --since 90d --json          # trend
session-index usage --by session --since 30d --limit 10 --json
```

## What to look for

| Signal | Where | Meaning |
|---|---|---|
| A top-tier model with a large cost share on a subagent type that does search, lookup or mechanical edits | `agent,model` | Candidate to run that agent type on a smaller model |
| Low `cache_hit_rate` for a model or agent (well under the overall rate) | `model`, `agent,model` | Short-lived contexts or prompts that change early; many small subagents each pay a cache write |
| High `cache_write_1h_tokens` relative to `cache_read_tokens` | `model` | 1-hour writes cost twice the input price and only pay off when re-read |
| `advisor` part with a large cost | `part` | Advisor calls are billed at the advisor model's rate, on top of the main model |
| `declined` part | `part` | Attempts a fallback model replaced |
| High effort on high-volume, simple agent types | `effort,model` | Effort raises output and thinking tokens |
| `output_per_request` far above the others | `model`, `agent,model` | Long generations; check thinking share |
| A few sessions holding most of the cost | `session` | Look at those sessions before changing defaults |

## Reporting rules

- Lead with the conclusion: where the usage goes and the one or two changes with the largest effect, each with the number behind it.
- Quote figures from the output only. Never state a price, a multiplier or a saving from memory; estimate a saving only by re-pricing tokens the output already shows, and label it an estimate.
- Costs are estimates at the Claude API list price (`pricing_as_of` in the output). On a subscription they show relative weight, not a bill.
- A cheaper model is a suggestion to try, not a finding: token counts say nothing about answer quality. Say so.
- For a visual version, use the `usage-dashboard` skill.
