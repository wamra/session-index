#!/usr/bin/env bash
# Stage the installable plugin into OUT: the repository's plugin files (manifest, hooks and the
# search mod, launcher, skills, agents) plus the six binaries. CI force-pushes OUT as the orphan
# "plugin" branch. Usage: scripts/build-plugin.sh OUT [VERSION]
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="${1:?usage: build-plugin.sh OUT [VERSION]}"
VERSION="${2:-$(git -C "$ROOT" describe --tags --always --dirty 2>/dev/null || echo dev)}"
rm -rf "$OUT"; mkdir -p "$OUT/.claude-plugin" "$OUT/hooks" "$OUT/bin"
for t in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  os="${t%/*}"; arch="${t#*/}"; ext=""; [ "$os" = windows ] && ext=".exe"
  ( cd "$ROOT" && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$OUT/bin/session-index-$os-$arch$ext" ./cmd/session-index )
done
cp "$ROOT/bin/session-index" "$OUT/bin/session-index"
cp "$ROOT/.claude-plugin/plugin.json" "$OUT/.claude-plugin/"
cp "$ROOT/hooks/hooks.json" "$ROOT/hooks/register.ts" "$OUT/hooks/"
for d in "$ROOT"/skills/*/; do mkdir -p "$OUT/skills/$(basename "$d")" && cp "$d/SKILL.md" "$OUT/skills/$(basename "$d")/"; done
mkdir -p "$OUT/agents" && cp "$ROOT"/agents/*.md "$OUT/agents/"
cp "$ROOT/LICENSE" "$ROOT/README.md" "$OUT/"
chmod +x "$OUT"/bin/*
