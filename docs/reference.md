# session-index

Claude Code forgets. Old transcripts expire and compaction hides earlier detail. `session-index` keeps all of it in a local archive that Claude can search.

- **Lossless.** Every transcript line is stored, and `session-index restore` rebuilds a session byte for byte (a test covers it).
- **Searchable.** Full text, meaning (embeddings from Ollama or a hosted provider) or both, and one command that shows where a token first appeared: `search --oldest`, `show --find`. Claude Code's own short recaps of where a session stood are searchable too (`search --role recap`), and a hit whose text you did not type is marked: `[compaction summary]` for a compaction summary, `[injected]` for a line the client wrote (a skill body, hook feedback).
- **Usage and cost.** Tokens and estimated cost by model, day, project, session or agent, across this machine and every peer archive it can read (`--own` for this one only), plus an offline HTML dashboard. Prices are the Claude API list prices; `session-index usage prices` shows them, and a `pricing` section in the config replaces or adds a model with its own input, output, cache-read, 5-minute and 1-hour cache-write prices.
- **Inside Claude Code.** A search skill, the `session-searcher` agent, usage skills, a `/sessions` command, and five tools: `search`, `show`, `commands` (how a shell command was run before), `files` (which sessions changed a file) and `open_items` (what recent sessions left unfinished, or a brief for continuing one; also `session-index open`).
- **Hints, not blocks.** Claude is told the archive exists, and gets one short hint when it greps transcript files, when a prompt refers to an earlier session, and after a compaction. A notice appears if nothing has been archived for three days, or when a session or a day passes a cost budget you set. Each of these has a switch under Settings.
- **One settings form.** Settings also holds what the binary needs: this machine's name, the archive file, publishing (on or off, folder, timing), other machines' archives, the embedding and summary models, and a reminder while the archive is not encrypted. A setting you change is saved into `config.json` at the next session start, so `session-index` in a terminal reads the same values; a setting left at its default never replaces what you wrote in `config.json` by hand. `session-index config set KEY=VALUE` does the same from a terminal.
- **Status for dashboards.** `session-index status` prints the archive's pipeline (files, lines, chunks, embedded, summarized, each with done, pending and failed) and what needs attention, each with the command that fixes it; `--json` prints the same as `index-status/1` JSON, which the index-status plugin draws, and `--detail` adds the daily series and the project, kind and machine splits. It is read-only and quick: no integrity check, no model call (`doctor` does those).
- **Model and search statistics.** `status` also reports, per model, what it made (done, waiting, failed and why, per day) and, once a run was measured, how fast it ran: items, seconds and the tokens the provider reported for `embed` and `summarize`. For search it reports which route answered (vector, full text, hybrid, the fallback when the embedder was down), how long searches and query embeddings took, how many searches found nothing, and how many had a result opened with `show` within 30 minutes. The measurements are kept in `metrics.jsonl` beside the archive: one line per run or search, with the mode, timings and hashed result ids, never the query or any content; the file is cut in half when it passes 4 MiB. `SESSION_INDEX_METRICS=off` turns the measuring off. An opened result is counted only when it is opened with `show`, so that figure is a lower bound.
- **Savings and tool-use statistics.** `search` and `show` also write to `metrics.jsonl` how many bytes they printed (`out_b`), who ran them (`by`: `agent`, `human`, `lab` or `other`, from `SESSION_INDEX_CALLER`, else `CLAUDECODE=1`, else whether stdout is a terminal; the plugin's tools set `agent`) and, for a search, what a grep over the transcript lines would have put into context instead (`base_b`, `base_c`: the archived length of the hits' records, capped at 30,000 bytes, one call). `status --json` adds them up as a `savings` block (rows per day, caller and kind), left out until the first such event. The archive tier adds a `tool_use` block: the enrichment pass (`sweep`, `embed`, `catch-up`) reads every tool call of the archived transcripts once into the `tool_calls` table (class `index`, `grep`, `read`, `find` or `other`, the size of the input and of the result) and caches the block: calls and result bytes per day and class, the mean grep and read result sizes and how many reads followed a grep, and for the calls of the three indexes what followed them (reads within the next ten calls, responses later in the session, and the list price per million tokens of the models that made them when the built-in table knows them). `status` only reads that cached block, so a dashboard can poll it; the block is left out while the archive has no tool calls.
- **Explain, map and live state (for the index-status dashboard).** `session-index search QUERY --json --explain` adds an `explain` object (`search-explain/1`) beside the hits: the route and why, the time and row counts of each stage, each leg's rank and raw score (bm25, L2 distance, cosine), the fused candidates (at most 200), and the cosine between the query and the hits; each hit also carries a `key` (its `chunk_id`). `--explain-terms` also embeds up to 8 query terms on their own and reports their cosine to the hits. An explained search is not written to the metrics log and the ranking is unchanged. `session-index vectors --json [--limit 20000] [--dims 2]` prints an evenly spread, deterministic sample of the stored vectors reduced by a principal component analysis (`vectors/1`: the limit is at most 200000 and the dimensions at most 32); it keeps its projection basis in `vectors-basis.json` beside the archive: one basis of up to 32 components, fitted once on a fixed-size deterministic sample whatever `--limit` and `--dims` are (they only choose how many points and how many of its first components are exported), and refitted only when the embedder changes or the vector count moves by more than 10% from the count it was fitted at, so coordinates stay stable while the archive grows slowly; while that file exists for the archive's embedder an explained search adds `xy` (the first two components, the dashboard's default map) per hit and `query_xy`. `status --json` lists the jobs that hold a run lock (`running`: embed, summarize, publish, encrypt, rebuilds), found by probing the lock files without waiting. `config --json` prints the effective configuration and the keys `config set` accepts with their type, current value, default and source (env variable, config.json, capacity preset or default), and the active preset (`config/1`).
- **Search other machines.** `session-index publish` writes an encrypted, read-only replica of the archive to a folder you choose (a synced one, for example) after a stretch of inactivity; other machines list it under `paths.peers` and search it after `session-index unlock`. Set the folder as `paths.publish`, run `session-index publish init` once, then set `"publish": {"enabled": true}` (`idle_minutes` 30 and `max_hours` 24 by default); `session-index publish status` shows the last copy. To roll back, keep earlier copies: `session-index config set publish.keep_daily=7 publish.keep_weekly=4` keeps the copy each publish replaces in the folder's `backups` subfolder as `archive-YYYYMMDD.db` with its manifest, one per day for the last 7 days that have one and one per week for the last 4 weeks (both 0 by default: no copies). Each copy is a whole archive of the size `publish status` shows, and that command lists the copies kept. A machine that lists the replica under `paths.peers` reads the newest kept copy instead whenever the replica itself is still syncing or damaged, and says which day's copy it read. To go back to a copy, list it under `paths.peers` to search it where it lies, or copy it and the `archive.key` beside it to another folder as `sessions.db` and make that the archive (`SESSION_INDEX_DB=<that file>`, or move both files to the archive's place). A replica whose size does not match its manifest is not kept, and `publish status` says so.
- **Reads are read-only.** `search`, `show`, `files`, `stats`, `status`, `usage` (and `usage dashboard`), `vectors`, `restore` (it writes only the target folder) and `open` open the archive read-only (SQLite `mode=ro`, `query_only`): they never create, migrate or write it, and work while another process is writing. `search` and `show` append one line to the statistics file beside the archive (see above), nothing else (a `search --explain` appends none, and `vectors` writes only its basis file beside the archive). With no own archive they say so and exit 1 (`search` still searches configured peer archives alone, with a note, and exits 1 only when no peer is usable either); on an archive written by an older version they name the missing table or column and ask for a writing command (`session-index sweep`) to upgrade it. A vec0 `chunk_vec` of an earlier version is still read, with a note. `open` also takes a short write handle to count its summarizer request against the daily cap.
- **Safe to leave on.** Hooks never fail a session, the archive stays on your machine, and it can be encrypted at rest. `embed`, `summarize`, `sweep` and `backfill` stop on SIGINT or SIGTERM (Ctrl-C, `kill`): work not yet written stays pending, their locks are released and they exit with code 130.

## Install

Everything installs, updates and uninstalls through the Claude Code plugin commands. The plugin bundles the `session-index` binary for macOS, Linux and Windows (amd64 and arm64).

```
claude plugin marketplace add wamra/wammy-plugins
claude plugin install session-index@wammy-plugins
```

Restart Claude Code (or run `/reload-plugins`). The tools and hints are a mod, tested on Claude Code v2.1.329.

| | Command |
|---|---|
| Update | `claude plugin update session-index@wammy-plugins` |
| Settings | `claude plugin configure session-index@wammy-plugins` |
| Disable / enable | `claude plugin disable session-index@wammy-plugins` / `claude plugin enable session-index@wammy-plugins` |
| Uninstall | `claude plugin uninstall session-index@wammy-plugins` |

**Upgrading to 2.2.** Nothing to do. The first command that writes the archive (a hook does) adds two columns, and the background embed a hook starts then reads the archived lines once to mark compaction summaries and injected lines and to index the recaps: about half a minute for 370,000 archived lines on an M1 Mac, in short steps that resume if interrupted, and without re-embedding anything but the new recap text. The transcript files are not needed for this, so sessions whose files are gone are covered. A machine still on 2.0 or 2.1 keeps reading and writing the archive; what it archives is completed by the next run of a 2.2 machine. One exception: `rebuild-derived` run by a 2.0 or 2.1 binary drops the marks and recaps of everything archived so far, and they do not come back by themselves, so run it from 2.2. A published copy from a 2.0 or 2.1 machine is searched as before, without the marks, until that machine updates and publishes again.

From 2.2 the archive records each one-time upgrade it has had (the `migrations` table), so a release without one runs nothing, a new archive starts with all of them recorded, and an archive several releases behind gets the missing ones in order.

**Upgrading to 2.0.** Update every machine that shares or peers an archive. 2.0 fixes two database driver bugs that could corrupt an encrypted archive under many parallel sessions, and converts the stored vectors once, on the first write, without re-embedding. The file grows until the next `VACUUM`. A machine still on 1.x keeps full-text search and archiving on a converted archive, but its vector and hybrid search fail. The newer SQLite also indexes text past a NUL byte, where 1.x stopped, so on an archive written by 1.x `doctor` (and 2.0.0 itself) reports a "malformed inverted index" for the full-text tables that hold such text, and a 2.0.0 write that deletes such a row can fail or damage the index. Later 2.x builds rebuild every full-text index once, on the first write that is not a hook (the background embed a hook starts does it), with NUL bytes replaced by spaces in the indexed text; the archived records are not changed, and nothing is re-embedded. Until then, and for rows a 1.x or 2.0.0 machine writes later, such rows are deleted by the next rebuild instead. Skip 2.0.0 on machines that share an archive. Run `session-index doctor` after upgrading; if it still reports a failed integrity check, run `session-index repair`.

**The database file.** A new install keeps it at `~/.index/sessions.db`. Earlier versions named it `archive.db` (before that `archive.sqlite`). On macOS and Linux the first command that writes to it while nothing else has it open renames it to `sessions.db` in the same folder and leaves the old name as a link, so sessions still running an older version keep using the same data. A `paths.db` in `config.json` that names the old file is rewritten, with the previous file kept as `config.json.bak`. Two empty folders, `archive.db-wal` and `archive.db-journal`, are left beside the link: keep them while the link is there, as they stop a process that looked up the old name before the rename from writing a second log next to the database. A database with any other name, one set with `SESSION_INDEX_DB`, and every database on Windows keep their name. Published replicas are still called `archive.db`. Older versions cannot `encrypt` or `decrypt` a renamed database (they refuse and change nothing).

Uninstalling removes the plugin and its stored options. The archive is yours and stays, by default in `~/.claude/cache/session-archive/` (or `~/.index/` on a new install). Delete that folder to remove it. Run `session-index doctor` (while the plugin is enabled, Claude can run it from the Bash tool) to check the archive and the hooks.

Semantic search needs Ollama with `embeddinggemma`, or another provider set in `~/.config/session-index/config.json`. Without one, search falls back to full text.

**No hosted models behind a local server.** Ollama can forward a request to its hosted service, so with provider `ollama`, or `openai` at a local or private address, a model whose tag is `cloud` or ends in `-cloud`, or that the server lists with `remote_model` or `remote_host` (`GET /api/tags`), is refused before any text is sent. `embed`, `summarize`, `open`, `rebuild-derived` and vector search fail with the reason, `doctor` reports it, automatic search warns and uses full text, and archiving carries on. There is no opt-in; to use a hosted model, configure its provider explicitly.

**Installed it the old way?** Run `session-index doctor`. It lists leftovers from earlier routes (a plugin from the old `session-index` marketplace, hooks in `settings.json`, copied skills) and prints the commands that remove them.

## Catch-up when idle

Embedding normally runs from the hooks when a session stops, so a small or busy machine can fall behind. `session-index catch-up` drains the backlog on its own: it sweeps new transcripts of this machine's profile, embeds every pending chunk (the order is the usual one, oldest first), then summarizes with the time left, in slices of 10 items, and embeds the new summaries. It takes the same embed and summarize locks as the other commands, so it never runs beside them. The summarize step follows the existing rules: it is skipped, with a line saying so, when summaries are off (preset `lite`, or `summarize.enabled` false), and it stops while chunks still wait to be embedded. Presets change nothing here.

```
session-index catch-up [--budget 30m] [--max-load 0.7] [--force] [--dry-run]
```

- `--budget` is the total time of one run (default 30 minutes, the same as the default schedule); the run stops cleanly at it. Exit code 0 when it ran, stopped early or had nothing to do; 1 only on a real error (archive cannot be opened, embedder or summarizer failing, sweep failing).
- **Idle gate**, checked before the run (skipped by `--force`): it does not start on battery power, when the 1-minute load average per CPU is above `--max-load` (default 0.7), or when the user touched keyboard or mouse in the last 2 minutes. A refusal exits 0 with one line and is recorded. During the run the gate is re-checked every 15 seconds for battery and user activity (not load: the run raises it) and the run stops at that point. A signal that cannot be read counts as passed.

  | | battery | load | user activity |
  |---|---|---|---|
  | macOS | `pmset -g batt` | `sysctl vm.loadavg` | `ioreg -c IOHIDSystem` (HIDIdleTime) |
  | Linux | `/sys/class/power_supply` (Mains, USB) | `/proc/loadavg` | not checked |
  | Windows | `GetSystemPowerStatus` | not checked | not checked |
- `--dry-run` prints the gate result and what would run, and changes and records nothing.

Files beside the archive:

- `catchup.last`: one line, overwritten each run, tab-separated, 7 fields: time (RFC 3339 UTC), result (`ran`, `skipped` or `error`), detail (one line: what it did, or why it did not run), seconds, chunks embedded, items summarized, errors (empty when none).
- `catchup.log`: one record line per run in the same format, each followed by the run's output indented by two spaces; cut to its last 200 KB when it passes 1 MB.
- `catchup.stdout`: what a scheduler captures from the process (macOS agent), cut the same way at the start of each run.

### Schedule it

Nothing installs by itself. These two commands are the only way to add or remove the scheduler entry:

```
session-index install-schedule [--every 30m] [--dry-run] [--allow-temp] [--allow-cloud-paths]
session-index remove-schedule [--dry-run]
```

`--dry-run` prints the exact file contents and commands and touches nothing. Installing again leaves the same state; `remove-schedule` removes only what the install created and lists it. `--every` is 5 minutes to 24 hours.

| OS | What is created | Commands |
|---|---|---|
| macOS | `~/Library/LaunchAgents/io.github.wamra.session-index.catchup.plist` (StartInterval, ProcessType Background, LowPriorityIO, Nice 10) | `launchctl bootstrap gui/<uid> ...`, `launchctl bootout gui/<uid>/<label>` |
| Linux | `~/.config/systemd/user/session-index-catchup.service` and `.timer` (Nice=10, IOSchedulingClass=idle, OnBootSec and OnUnitInactiveSec) | `systemctl --user enable --now session-index-catchup.timer`; without a working `systemctl --user` it prints the crontab line and changes nothing |
| Windows | scheduled task `session-index-catchup` | `schtasks /Create /SC MINUTE /MO <n> /RL LIMITED /F` (no admin rights), `schtasks /Delete /F` |

The entry runs the absolute path of the binary that ran `install-schedule`, which is refused when it sits in a temp or build folder (`--allow-temp` overrides). After a plugin update moves the binary, run `install-schedule` again.

**macOS cloud folders.** A background job that reads `~/Library/CloudStorage` or `~/Library/Mobile Documents` waits on a macOS consent prompt (TCC) that nobody can click, and hangs. When the archive or the transcripts folder is under one of them, `install-schedule` refuses unless you pass `--allow-cloud-paths`. Keep the archive on a local path (`paths.db`).

## License

MIT. See [LICENSE](../LICENSE).
