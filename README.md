# session-index

Claude Code forgets. Old transcripts expire and compaction hides earlier detail. `session-index` keeps all of it in a local archive that Claude can search.

- **Lossless.** Every transcript line is stored, and `session-index restore` rebuilds a session byte for byte (a test covers it).
- **Searchable.** Full text, meaning (embeddings from Ollama or a hosted provider) or both, and one command that shows where a token first appeared: `search --oldest`, `show --find`. Claude Code's own short recaps of where a session stood are searchable too (`search --role recap`), and a hit whose text you did not type is marked: `[compaction summary]` for a compaction summary, `[injected]` for a line the client wrote (a skill body, hook feedback).
- **Usage and cost.** Tokens and estimated cost by model, day, project, session or agent, across this machine and every peer archive it can read (`--own` for this one only), plus an offline HTML dashboard. Prices are the Claude API list prices; `session-index usage prices` shows them, and a `pricing` section in the config replaces or adds a model with its own input, output, cache-read, 5-minute and 1-hour cache-write prices.
- **Inside Claude Code.** A search skill, the `session-searcher` agent, usage skills, a `/sessions` command, and five tools: `search`, `show`, `commands` (how a shell command was run before), `files` (which sessions changed a file) and `open_items` (what recent sessions left unfinished, or a brief for continuing one; also `session-index open`).
- **Hints, not blocks.** Claude is told the archive exists, and gets one short hint when it greps transcript files, when a prompt refers to an earlier session, and after a compaction. A notice appears if nothing has been archived for three days, or when a session or a day passes a cost budget you set. Each of these has a switch under Settings.
- **One settings form.** Settings also holds what the binary needs: this machine's name, the archive file, publishing (on or off, folder, timing), other machines' archives, the embedding and summary models, and a reminder while the archive is not encrypted. A setting you change is saved into `config.json` at the next session start, so `session-index` in a terminal reads the same values; a setting left at its default never replaces what you wrote in `config.json` by hand. `session-index config set KEY=VALUE` does the same from a terminal.
- **Status for dashboards.** `session-index status` prints the archive's pipeline (files, lines, chunks, embedded, summarized, each with done, pending and failed) and what needs attention, each with the command that fixes it; `--json` prints the same as `index-status/1` JSON, which the index-status plugin draws, and `--detail` adds the daily series and the project, kind and machine splits. It is read-only and quick: no integrity check, no model call (`doctor` does those).
- **Search other machines.** `session-index publish` writes an encrypted, read-only replica of the archive to a folder you choose (a synced one, for example) after a stretch of inactivity; other machines list it under `paths.peers` and search it after `session-index unlock`. Set the folder as `paths.publish`, run `session-index publish init` once, then set `"publish": {"enabled": true}` (`idle_minutes` 30 and `max_hours` 24 by default); `session-index publish status` shows the last copy. To roll back, keep earlier copies: `session-index config set publish.keep_daily=7 publish.keep_weekly=4` keeps the copy each publish replaces in the folder's `backups` subfolder as `archive-YYYYMMDD.db` with its manifest, one per day for the last 7 days that have one and one per week for the last 4 weeks (both 0 by default: no copies). Each copy is a whole archive of the size `publish status` shows, and that command lists the copies kept. A machine that lists the replica under `paths.peers` reads the newest kept copy instead whenever the replica itself is still syncing or damaged, and says which day's copy it read. To go back to a copy, list it under `paths.peers` to search it where it lies, or copy it and the `archive.key` beside it to another folder as `archive.db` and make that the archive (`SESSION_INDEX_DB=<that file>`, or move both files to the archive's place). A replica whose size does not match its manifest is not kept, and `publish status` says so.
- **Reads are read-only.** `search`, `show`, `files`, `stats`, `status`, `usage` (and `usage dashboard`), `restore` (it writes only the target folder) and `open` open the archive read-only (SQLite `mode=ro`, `query_only`): they never create, migrate or write it, and work while another process is writing. With no own archive they say so and exit 1 (`search` still searches configured peer archives alone, with a note, and exits 1 only when no peer is usable either); on an archive written by an older version they name the missing table or column and ask for a writing command (`session-index sweep`) to upgrade it. A vec0 `chunk_vec` of an earlier version is still read, with a note. `open` also takes a short write handle to count its summarizer request against the daily cap.
- **Safe to leave on.** Hooks never fail a session, the archive stays on your machine, and it can be encrypted at rest.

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

Uninstalling removes the plugin and its stored options. The archive is yours and stays, by default in `~/.claude/cache/session-archive/` (or `~/.index/` on a new install). Delete that folder to remove it. Run `session-index doctor` (while the plugin is enabled, Claude can run it from the Bash tool) to check the archive and the hooks.

Semantic search needs Ollama with `embeddinggemma`, or another provider set in `~/.config/session-index/config.json`. Without one, search falls back to full text.

**No hosted models behind a local server.** Ollama can forward a request to its hosted service, so with provider `ollama`, or `openai` at a local or private address, a model whose tag is `cloud` or ends in `-cloud`, or that the server lists with `remote_model` or `remote_host` (`GET /api/tags`), is refused before any text is sent. `embed`, `summarize`, `open`, `rebuild-derived` and vector search fail with the reason, `doctor` reports it, automatic search warns and uses full text, and archiving carries on. There is no opt-in; to use a hosted model, configure its provider explicitly.

**Installed it the old way?** Run `session-index doctor`. It lists leftovers from earlier routes (a plugin from the old `session-index` marketplace, hooks in `settings.json`, copied skills) and prints the commands that remove them.

## License

MIT. See [LICENSE](LICENSE).
