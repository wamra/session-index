# session-index

**Spend tokens on the problem, not on finding things.** Claude looks it up instead of rereading it.

| With the indexes | Tokens without | Tokens with | Saved |
|---|---|---|---|
| 🔎 **Find code** (definitions, callers, impact) | 66.6k | 4.6k | **93%** |
| 🧠 **Recall a past session** | 17.4M | 5.1M | **up to 71%** |

<sub>Estimated tokens. 31-question code benchmark; 558 queries on a real daily-use archive.</sub>

- 🧠 **Never lose a session.** Every transcript line is kept, and can be restored byte for byte.
- 🔎 **Ask in plain words.** Search by meaning or exact text.
- 💰 **See what you spend.** Tokens and cost by model, day and project.
- 🔒 **Yours.** Stored on your machine, with optional encryption.

## Install

```
claude plugin marketplace add wamra/wammy-plugins
claude plugin install session-index@wammy-plugins
```

Restart Claude Code. macOS, Linux and Windows.

[Full reference](docs/reference.md) · [MIT](LICENSE)
