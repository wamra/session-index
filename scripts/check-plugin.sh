#!/usr/bin/env bash
# Gate for a staged plugin tree: CI runs it before publishing, so a bad build never replaces the
# good plugin branch. Usage: scripts/check-plugin.sh OUT [EXPECTED_VERSION_TEXT]
# With PLUGIN_TAG=vX.Y.Z set, plugin.json must carry exactly "version": "X.Y.Z"; without it, no version.
set -euo pipefail
OUT="${1:?usage: check-plugin.sh OUT [EXPECTED_VERSION_TEXT]}"; WANT="${2:-}"
fail() { echo "check-plugin: $*" >&2; exit 1; }
for t in darwin-amd64 darwin-arm64 linux-amd64 linux-arm64 windows-amd64.exe windows-arm64.exe; do
  f="$OUT/bin/session-index-$t"; [ -f "$f" ] || fail "missing $f"
  [ "$(wc -c < "$f")" -gt 5000000 ] || fail "$f is smaller than 5 MB"
done
[ -f "$OUT/bin/session-index" ] || fail "missing the launcher"
[ -z "$(find "$OUT/bin" -type f ! -perm -u+x)" ] || fail "a file in bin/ is not executable"
[ ! -e "$OUT/plugins" ] || fail "nested plugins/ must not be shipped"
[ -z "$(find "$OUT" -name plugin.json -not -path "$OUT/.claude-plugin/plugin.json")" ] || fail "more than one plugin.json: the tree must hold one plugin"
for f in LICENSE README.md skills/session-search/SKILL.md; do
  [ -s "$OUT/$f" ] || fail "missing or empty $f"
done
[ "$(du -sk "$OUT" | cut -f1)" -lt 120000 ] || fail "tree is larger than 120 MB"
[ ! -e "$OUT/.claude-plugin/marketplace.json" ] || fail "the plugin tree must not carry a marketplace.json (the wammy-plugins marketplace lists it)"
PLUGIN_TAG="${PLUGIN_TAG:-}" node - "$OUT" <<'JS' || fail "manifest check failed"
const fs = require('fs'), path = require('path'), out = process.argv[2]
const read = (p) => JSON.parse(fs.readFileSync(`${out}/${p}`, 'utf8'))
const plugin = read('.claude-plugin/plugin.json')
const tag = process.env.PLUGIN_TAG
if (tag) {
  if (!/^v\d+\.\d+\.\d+$/.test(tag)) throw new Error(`tag ${tag} is not vX.Y.Z`)
  if (plugin.version !== tag.slice(1)) throw new Error(`plugin.json version is ${JSON.stringify(plugin.version)}, want "${tag.slice(1)}"`)
} else if ('version' in plugin) throw new Error('plugin.json pins a version outside a tag build')
if (/on PATH/i.test(plugin.description || '') || !/bundled/i.test(plugin.description || '')) throw new Error('plugin.json description must say the binaries are bundled and must not ask for one on PATH')
if (!plugin.userConfig || !plugin.userConfig.binary) throw new Error('plugin.json has no binary option')
const hooks = read('hooks/hooks.json')
if (!hooks.hooks || typeof hooks.hooks !== 'object' || Array.isArray(hooks.hooks)) throw new Error('hooks.json has no top-level "hooks" object')
if (!Array.isArray(hooks.modules) || hooks.modules.length !== 1 || !fs.existsSync(path.join(out, 'hooks', hooks.modules[0]))) throw new Error('hooks.json "modules" must list one module that exists next to it')
const cmds = []
for (const [ev, groups] of Object.entries(hooks.hooks)) for (const g of groups) for (const h of g.hooks) {
  if (h.type !== 'command') throw new Error(`${ev}: only command hooks are expected`)
  cmds.push(h.command)
  // On Windows an async SessionEnd hook of a `claude -p` session never ingests: the process is gone before it
  // ingests anything. The synchronous hook ingests in under a second and starts the embed worker detached.
  if (ev === 'SessionEnd' && h.async) throw new Error('SessionEnd: the ingest hook must be synchronous (no "async")')
}
if (cmds.length === 0 || !cmds.every((c) => c.includes('"${CLAUDE_PLUGIN_ROOT}/bin/session-index"') && c.endsWith('|| true'))) throw new Error('hook commands must call the quoted bundled launcher and end with || true')
const mod = fs.readFileSync(path.join(out, 'hooks', hooks.modules[0]), 'utf8')
const prefix = `mcp__${plugin.name}__`
const modTools = new Set([...mod.matchAll(/mcp__[A-Za-z0-9_-]+__[A-Za-z0-9_]+/g)].map((m) => m[0]))
if (modTools.size === 0 || [...modTools].some((t) => !t.startsWith(prefix))) throw new Error(`the mod must name its tools ${prefix}<tool>; found ${[...modTools].join(', ')}`)
const walk = (d) => fs.readdirSync(d, { withFileTypes: true }).flatMap((e) => e.isDirectory() ? walk(path.join(d, e.name)) : [path.join(d, e.name)])
for (const f of [...walk(`${out}/skills`), ...walk(`${out}/agents`)].filter((f) => f.endsWith('.md'))) {
  for (const m of fs.readFileSync(f, 'utf8').matchAll(/mcp__[A-Za-z0-9_-]+__[A-Za-z0-9_]+/g)) {
    if (!modTools.has(m[0])) throw new Error(`${path.relative(out, f)} names tool ${m[0]}, which the mod does not register`)
  }
}
JS
# With no bundled binary and nothing on PATH the launcher must exit 127 with a message, not loop or hang.
iso="$(mktemp -d)"; cp "$OUT/bin/session-index" "$iso/"; code=0
( PATH="$iso:/usr/bin:/bin" "$iso/session-index" version >/dev/null 2>&1 ) || code=$?
[ "$code" = 127 ] || fail "launcher without a binary exited $code, not 127"
msg="$(PATH="$iso:/usr/bin:/bin" "$iso/session-index" version 2>&1 >/dev/null || true)"
case "$msg" in *"no bundled binary"*) ;; *) fail "launcher without a binary printed no clear message: $msg" ;; esac
# A hook command (launcher plus "|| true") must exit 0 in that situation.
( PATH="$iso:/usr/bin:/bin" sh -c 'sh "$1" ingest --stdin-hook </dev/null 2>/dev/null || true' _ "$iso/session-index" ) || fail "hook command form failed the session"
got="$("$OUT/bin/session-index" version)" || fail "launcher could not run the bundled binary"
[ -z "$WANT" ] || case "$got" in *"$WANT"*) ;; *) fail "version '$got' does not contain '$WANT'" ;; esac
echo "check-plugin: ok ($got)"
