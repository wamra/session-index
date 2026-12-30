# Prompt for the worded part of a release page

Used with the commits since the previous version tag. The "Tested" block is not written by hand:
`scripts/release-notes.sh` builds it from the CI runs.

```
Write the release page text for {plugin} {version}.

Input: the commits since {previous_version}, with bodies and changed file paths, below.

Reader: someone deciding whether to install or update this plugin. They have not read the code.

Output exactly two sections, in Markdown, nothing before or after:

## What's new
- 1 to 6 bullets, most valuable first.
- Each bullet is one user-visible feature or fix, stated as what the user can now do or
  what no longer goes wrong. Start a fix with "Fix:".
- Name the command, option or config key when there is one.

## Upgrading
- First bullet: "No breaking changes." or "Breaking: " followed by what breaks and what to do.
- One bullet for any effect on stored data, config or disk space, with numbers from the commits.
- Last bullet: "Update:" with one sub-bullet per command, in the order to run them,
  each command in backticks on its own line. Add a sub-bullet for a required follow-up
  step, such as restarting the session, only when the commits or the README call for it.

Rules:
- Use only facts in the commits. If a commit's user effect is unclear, leave it out.
- Leave out commits that touch only tests, CI, scripts, docs or refactoring.
  If nothing is left, write the single bullet "- Maintenance release: no user-visible changes."
- No history or process remarks: nothing about tags, builds, earlier releases or how the
  work was done.
- No adjectives of praise, no "we", no emoji, no internal function, file or package names.
- Sentences under 25 words. Plain present tense.

Update commands:
{update_commands}

Commits:
{commits}
```
