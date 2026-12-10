---
name: usage-dashboard
description: Generate the Claude Code usage dashboard: a self-contained HTML page with history by day and model, cost, cache hit rate, model efficiency, which agent used which model, effort mix, top sessions and projects. Use when the user asks for a usage dashboard, a usage chart, usage history, or "show me my usage".
---

# Usage dashboard

```bash
session-index usage dashboard                       # writes usage-dashboard.html next to the archive, prints the path
session-index usage dashboard --out ~/Desktop/usage.html
session-index usage dashboard --since 90d --project myapp --out /tmp/usage-myapp.html
```

The command prints the absolute path of the file it wrote. It accepts the same filters as `session-index usage` (`--since`, `--until`, `--project`, `--model`, `--session`, `--agent`, `--kind`, `--profile`).

The page works offline, follows the system light or dark theme, and has a range switch (7, 30, 90 days, all) and a metric switch (estimated cost, output tokens, cache reads, cache writes, uncached input, requests). The main chart is a pivot with four more switches: across (time, or one bar per model family, model, agent, effort, project or machine), split by (the same dimensions, token type for cache reads, 5-minute and 1-hour cache writes, uncached input and output, or no split), per (day, week, month; auto picks week on long ranges) and show as (amount, share %, running total). A click on a legend entry hides or shows that series, and the table under the chart lists the same split with every measure.

## Rules

- Open it for the user (`open FILE` on macOS, `xdg-open` on Linux, `start` on Windows) and give the path as a link.
- The page names sessions and projects. It is written readable by the owner only; do not publish or upload it unless the user asks.
- Costs on it are estimates at the Claude API list price; a subscription is not billed per token.
- If stderr mentions history from before usage tracking, tell the user to run `session-index usage backfill` first; ask before running it.
