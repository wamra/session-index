#!/usr/bin/env bash
# Install or upgrade session-index from a local checkout (macOS or Linux).
# Safe to run again: it rebuilds only when the checkout changed, keeps a rollback
# copy of the binary it replaces, adds the Claude Code hooks, skills and the
# session-searcher agent only where missing, and skips them when the
# session-index plugin is enabled (the plugin brings its own, so nothing runs twice).
# Usage: scripts/install.sh [--bin-dir DIR] [--no-hooks] [--force]
set -euo pipefail

BIN_DIR="${HOME}/.local/bin"
HOOKS=1
FORCE=0
KEEP_BACKUPS=3
while [ "$#" -gt 0 ]; do
  case "$1" in
    --bin-dir) BIN_DIR="$2"; shift 2 ;;
    --no-hooks) HOOKS=0; shift ;;
    --force) FORCE=1; shift ;;
    -h|--help) sed -n '2,9p' "$0"; exit 0 ;;
    *) echo "unknown flag: $1" >&2; exit 2 ;;
  esac
done

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
command -v go >/dev/null 2>&1 || { echo "Go is required to build from source: https://go.dev/dl/" >&2; exit 1; }

mkdir -p "$BIN_DIR"
BIN="$BIN_DIR/session-index"
WANT="$(git -C "$ROOT" describe --tags --always 2>/dev/null || echo dev)"
DIRTY=""
[ -n "$(git -C "$ROOT" status --porcelain 2>/dev/null)" ] && DIRTY="-dirty"
VERSION="$WANT$DIRTY"
HAVE=""
[ -x "$BIN" ] && HAVE="$("$BIN" version 2>/dev/null | awk '{print $NF}' || true)"

if [ "$FORCE" = 0 ] && [ -z "$DIRTY" ] && [ "$HAVE" = "$VERSION" ]; then
  echo "== session-index $VERSION is already installed in $BIN_DIR (use --force to rebuild)"
else
  echo "== building session-index $VERSION${HAVE:+ (replacing $HAVE)}"
  ( cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$BIN.new" ./cmd/session-index )
  if [ -x "$BIN" ] && [ -n "$HAVE" ] && [ "$HAVE" != "$VERSION" ]; then
    cp -p "$BIN" "$BIN.$HAVE.bak"
    echo "rollback copy: $BIN.$HAVE.bak"
  fi
  mv -f "$BIN.new" "$BIN"
  # Keep the newest few rollback copies only.
  # shellcheck disable=SC2012
  ls -t "$BIN".*.bak 2>/dev/null | tail -n +$((KEEP_BACKUPS + 1)) | while read -r old; do rm -f "$old"; done
  echo "installed $BIN ($("$BIN" version))"
fi

case ":$PATH:" in *":$BIN_DIR:"*) ;; *) echo "NOTE: $BIN_DIR is not on PATH; add it to your shell profile." ;; esac

SETTINGS="${HOME}/.claude/settings.json"
if [ "$HOOKS" = 1 ]; then
  if [ -f "$SETTINGS" ] && grep -Eq '"session-index@[^"]*"[[:space:]]*:[[:space:]]*true' "$SETTINGS"; then
    echo "== the session-index plugin is enabled: skipping hooks, skills and agent (the plugin provides them; update it with: claude plugin update session-index@session-index)"
  else
    echo "== hooks, skills and agent (existing entries are kept, nothing is added twice)"
    "$BIN" install-hooks --skill --agent
  fi
fi
echo "== doctor"
"$BIN" doctor || true
echo
echo "Next: session-index backfill --embed    (index your existing sessions)"
echo "      session-index usage backfill      (after an upgrade from a version before the usage table)"
