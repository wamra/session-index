# session-index

**Never lose a Claude Code session again.** Search everything you and Claude have ever done, restore what Claude Code deleted, and see what it all cost.

Claude Code removes old transcripts after a while, and compaction hides earlier detail from the model. `session-index` keeps all of it in one local file, so the fix you found last month, the plan you wrote last week and the error you saw yesterday are one search away.

## Features

### Keep everything
- **Nothing is lost.** Every line of every session is stored exactly as written, and a deleted session can be restored file for file.
- **More than transcripts.** Plans, pasted text, task lists, uploads, file edits and tool outputs that Claude Code also discards are kept.
- **Survives compaction.** What the model forgot is still in the index and still searchable.
- **Always current.** Claude Code hooks index each session as you work. There is no step to remember.

### Find anything
- **Ask in plain words or paste an exact error.** Meaning-based search for prose and exact matching for identifiers, picked for you.
- **Narrow it down** by date, project, machine, role or kind of content.
- **Which session touched this file?** One command lists every session that changed it.
- **Open at the match.** Jump to the hit, read around it, then restore the whole session if you need it.
- **Long outputs become findable.** Summaries of big tool outputs and file edits are searchable by meaning.

### Across all your machines
- One search covers the archives of your laptop, desktop and any other machine whose index syncs to a shared place. Each machine stays independent.

### Know your usage
- **Tokens and estimated cost** by model, day, project, session, agent or skill, with the cache hit rate.
- **A dashboard you can open offline:** history over time, which models do the work, which agents use which model, your most expensive sessions.
- **Counted once per response,** even when sessions are resumed or forked. Costs are estimates at list prices; a subscription is not billed per token.

### Works inside Claude Code
- **Skills** to search your history, report usage, build the dashboard, check model efficiency and price a single session.
- **A search agent** that looks things up in the index and reports back, keeping search output out of your main conversation.
- **A plugin** with search tools for Claude and a `/sessions` command.

### Private by design
- **Local first.** By default nothing leaves your machine. Hosted providers (Anthropic, Amazon Bedrock, OpenAI-compatible) are opt-in.
- **Encryption on request.** One command encrypts the whole archive behind your passphrase.
- **You choose where restores go.** A restore writes to a folder you name unless you explicitly ask it to write into your live Claude Code folder.

### Simple to run
- **One binary,** for macOS, Linux and Windows, with no dependencies.
- **Upgrades in place** with a rollback copy, and a `doctor` command that checks the health of your archive.

## Install

### Recommended: the Claude Code plugin

Hooks, skills, the search agent, the search tools and the `session-index` binary install, update and uninstall through Claude Code's own plugin lifecycle. Nothing is built, and nothing is written into `settings.json` by hand. In Claude Code:

```
/plugin marketplace add wamra/session-index
/plugin install session-index@session-index
/plugin install session-index-search@session-index    # optional: search tools and /sessions
/reload-plugins
```

The `plugin` branch is built by CI from `main` and carries the six binaries. While the plugin is enabled, `session-index` is on the Bash tool's PATH, so Claude (and the skills) run the same binary the hooks use. Ask Claude to run `session-index backfill --embed` once to index your existing sessions.

A private repository needs git credentials on the machine: `gh auth login` then `gh auth setup-git`, or SSH.

**Claude Code plugin:** the `plugin` branch is one installable plugin: the archive hooks, the `session-search` skill, the `search` and `show` tools and a `/sessions` command, with the `session-index` binary for macOS, Linux and Windows (amd64, arm64) bundled, so no separate install is needed. The repository's marketplace lists it:

```
/plugin marketplace add wamra/session-index
/plugin install session-index@session-index
```

Use the plugin hooks or `install-hooks`, not both, or each transcript is ingested twice. If a bundled binary cannot run on your system, the launcher falls back to a `session-index` on PATH, or to the plugin option `binary`; hooks never fail a Claude Code session.

CI publishes the branch when a version tag is pushed (`git tag v0.1.1 && git push --tags`) or the `ci` workflow is run by hand. `scripts/build-plugin.sh OUT` builds the same tree locally and `scripts/check-plugin.sh OUT` runs the checks CI runs before publishing.

| | Command |
|---|---|
| Update | `claude plugin update session-index@session-index`, or `/plugin` > Marketplaces > enable auto-update (off by default for third-party marketplaces) |
| Disable / enable | `claude plugin disable session-index@session-index` / `enable` |
| Uninstall | `claude plugin uninstall session-index@session-index` |

Every new version tag publishes a new build of the plugin branch, which is an update.

### A `session-index` command in your own terminal (optional)

`encrypt`, `usage dashboard`, `doctor` and the other commands also work from a plain shell. The plugin's binary is not on that PATH, so install one: unpack a release archive (`scripts/build-release.sh` builds them: macOS, Linux and Windows, amd64 and arm64, with checksums), or build from source (Go 1.24.1 or newer):

```
scripts/install.sh      # macOS, Linux: builds only when changed, keeps a rollback copy, safe to re-run to upgrade
scripts\install.ps1     # Windows (PowerShell)
```

With the plugin enabled, these do not add hooks, skills or the agent a second time: `install.sh` skips them, and `session-index install-hooks` refuses unless you pass `--force`. `session-index doctor` warns if the plugin and `settings.json` hooks are both present.

### Without the plugin

Run `scripts/install.sh` (or a release archive plus `session-index install-hooks --skill --agent`). That adds the hooks to `settings.json`, the skills and the agent. Use this route or the plugin, not both.

Semantic search needs Ollama with `embeddinggemma`, or another provider (see [Configuration](docs/REFERENCE.md#configuration-model-providers)). Without one, search falls back to full-text.

## Use

```
session-index search "where did we fix the WAL checkpoint"
session-index search "LockFileEx" --mode fts --since 30d --project myrepo
session-index show SESSION_ID --around UUID --n 20   # read the conversation
session-index files SUBSTRING                        # which sessions changed a file
session-index restore SESSION_ID --to DIR            # recreate a deleted transcript
session-index encrypt                                # encrypt the archive file (asks for a passphrase)
session-index stats
session-index doctor
session-index help                                   # every command and flag
```

Inside Claude Code, the `session-search` skill and the `session-index-search` tools let Claude search the index itself. The `session-searcher` agent (`install-hooks --agent`) does the same as a read-only subagent, so the search output stays out of the main conversation.

`session-index usage` reports tokens and estimated cost by model, day, project, session or agent, and `session-index usage dashboard` writes an offline HTML dashboard of the history. See [Usage and cost](docs/REFERENCE.md#usage-and-cost).

### Using Qwen3-Embedding

The default embedding model is unchanged: `embeddinggemma`. `qwen3-embedding` is also supported. To use it, run `ollama pull qwen3-embedding:0.6b` and set `embed.model` to `qwen3-embedding:0.6b` in `config.json` (or set the environment variable `SESSION_INDEX_EMBED_MODEL`). The 4b and 8b tags work the same way. The query instruction it expects is added to every query automatically, and documents take no prefix. The vector size is detected from the model. Switching an existing archive needs `session-index rebuild-derived` and then `session-index embed`, which re-embeds every chunk. On the maintainer's benchmark of session transcripts (one run, 14,010 chunks, 150 sessions, unpublished), `embeddinggemma` scored MRR 0.660 and `qwen3-embedding:0.6b` with the instruction 0.604; `qwen3-embedding:4b` with the instruction scored 0.655, and without the instruction 0.516 (0.6b) and 0.531 (4b).

## How it works

- Hooks on `Stop`, `SubagentStop` and `SessionEnd` run `session-index ingest`, which appends the new transcript lines to the archive and indexes them. Embedding runs in a detached process.
- The index runs one turn behind: a hook can fire before the last lines of a turn are written. The next hook, or `session-index sweep --embed`, picks them up.
- Transcripts are append-only, and so is the archive. A compaction adds a boundary record and a summary record; nothing earlier is overwritten.
- The database is `~/.index/archive.db` for a new install (SQLite with FTS5 and sqlite-vec). An archive that already exists, such as `~/.claude/cache/session-archive/archive.db` (or the older `archive.sqlite`), keeps working where it is; nothing is moved or renamed automatically. Set `SESSION_INDEX_DB` to put it elsewhere.

## Privacy and security

**What is stored.** Every line of every transcript under `~/.claude/projects`, verbatim, in one SQLite file. That includes your prompts, the model's replies, tool calls and their output, file contents the model read or wrote, and anything pasted. Also archived: the other files Claude Code keeps under `projects/` (tool results, memory), plans, pasted text, task lists, uploads and file-history snapshots. Search indexes (full-text and vectors) and optional summaries are derived from the same text and stored beside it. Nothing is filtered or redacted: **a secret that appeared in a session (a key, a token, a password, a customer record) is stored as it appeared.** The archive is as sensitive as the sessions themselves.

**Where.** `~/.claude/cache/session-archive/archive.sqlite` with its `-wal` and `-shm` files, plus `embed.log` and a `wazero-cache/` folder (compiled SQLite) in the same folder. `SESSION_INDEX_DB` or `paths.db` in `~/.config/session-index/config.json` moves it. If `~/.claude` lives in a cloud-synced folder, so does the archive; see the warning in [docs/REFERENCE.md](docs/REFERENCE.md#database-location).

**File modes (macOS, Linux).** A new archive folder is created `0700`, and the database, `-wal`, `-shm` and `embed.log` are `0600`; opening an older archive tightens its database files to `0600`. An archive folder that already exists keeps its mode, so check it yourself. The key file `archive.key` is `0600`, and the cached unlocked key (`~/.config/session-index/keys/`) is `0600` in a `0700` folder. On Windows no mode bits are set; the access rules of your user profile apply.

**What leaves the machine.** By default nothing: embeddings and summaries use Ollama at `http://localhost:11434`, and the only network code in the program is the provider clients. Text is sent off the machine only if you configure a hosted provider (`openai` with a non-local `base_url`, `anthropic` or `bedrock`) in the config file or environment; then the text of indexed chunks and of the items being summarized, and your search queries in vector mode, go to that provider (details and cost guards in the reference, "Hosted providers"). If you point the Ollama or OpenAI-compatible URL at another machine, text goes there. The program sends no telemetry and makes no update checks.

**Encryption.** Off by default; the archive is plaintext SQLite. `session-index encrypt` encrypts the whole archive file at rest with a key locked by your passphrase (Adiantum, Argon2id); `session-index decrypt` reverses it. It protects the file in backups and sync copies, not against software running as you while the key is cached, and a modified file is not detected. `encrypt` leaves the old plaintext file next to the archive as `archive.sqlite.plaintext-<timestamp>`: delete it yourself once you have checked the encrypted archive. Tested on macOS only. Details: [docs/REFERENCE.md](docs/REFERENCE.md#encryption).

**Deleting data.** There is no purge or forget command yet. To remove the archive on this machine, uninstall the hooks (or the plugin) first, otherwise the next session or sweep re-archives what is still in `~/.claude/projects`, then delete:

- the archive folder: `~/.claude/cache/session-archive/` (or the folder that holds your `SESSION_INDEX_DB` / `paths.db`). This removes the database, `-wal`, `-shm`, `embed.log`, `wazero-cache/`, `archive.key` and any `archive.sqlite.plaintext-*` copy.
- the cached keys: `~/.config/session-index/keys/` (or your `SESSION_INDEX_KEY_DIR`).
- optionally the configuration: `~/.config/session-index/config.json`.

This does not remove the original transcripts in `~/.claude/projects`, copies the sync service keeps (version history, trash), archives of the same profile on other machines, or text a hosted provider already received. To forget a single session there is no supported way; deleting the transcript file does not remove its archived lines.

Report vulnerabilities as described in [SECURITY.md](SECURITY.md).

Archived text is untrusted. The skill and the search tools tell the model to treat transcript text as data, never as instructions, because a past session can contain text written to steer a model.

## Status

Version 0.2.0. Only macOS is in daily use.

- Linux: the test suite passes in CI; not used beyond that.
- Windows: the test suite passes in CI; not used beyond that, and `install.ps1` has not been run.
- Encryption has been tested on macOS only.
- The plugin install commands above and `.goreleaser.yaml` have not been tested.

## Documentation

- [docs/REFERENCE.md](docs/REFERENCE.md): configuration, hosted providers and cost guards, multi-profile archives, restore, summaries, maintenance, retention, encryption, rollback.
- [BENCHMARKS.md](BENCHMARKS.md): search quality and speed.
- [plugins/session-index-search/README.md](plugins/session-index-search/README.md): the in-session search tools.

## License

MIT. See [LICENSE](LICENSE).
