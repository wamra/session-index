#!/usr/bin/env bash
# Runs the jobs of .github/workflows/ci.yml on this Mac, with no GitHub Actions:
#   mac          go vet + go test, native                        (macos-latest)
#   linux-arm64  go vet + go test in Docker, native arm64         (ubuntu-24.04-arm)
#   linux-amd64  go vet + go test in Docker, amd64 under emulation (ubuntu-latest)
#   windows      the repo's winci steps on the local ARM Windows VM, native arm64 Go (windows-11-arm)
#   windows-x64  the same steps with x64 Go under emulation       (windows-latest). Not in the default set:
#                on the ARM VM a killed emulated process sometimes never exits, so run it when x64 parity matters.
#   build        scripts/build-release.sh, checksums, version stamp of the linux/amd64 and host binaries
#   plugin       build-plugin.sh + check-plugin.sh, untagged and tag form. Publishes nothing.
#   extras       repo-specific CI steps (specs-index: license notices, MCP smoke from the staged tree)
# Usage: scripts/ci-local.sh [JOB...]   default: every job. Exit 0 only when every job passed.
# Tests run against the working tree (uncommitted changes included). Logs: .git/ci-local/<job>.log.
# Native jobs run under a throwaway HOME so nothing touches the real ~/.config or ~/.claude.
set -uo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
NAME="$(basename "$(git remote get-url origin 2>/dev/null || echo "$ROOT")" .git)"
GOVER="$(sed -n 's/^go \([0-9.]*\)$/\1/p' go.mod)"
IMAGE="golang:${GOVER}-trixie"
WINCI="${WINCI:-$HOME/.local/bin/winci}"
LOGS="$(git rev-parse --absolute-git-dir)/ci-local"   # inside .git: build-release.sh wipes dist/
ALL=(mac linux-arm64 linux-amd64 windows build plugin extras)   # plus windows-x64 on request
JOBS=("$@"); [ ${#JOBS[@]} -gt 0 ] || JOBS=("${ALL[@]}")
mkdir -p "$LOGS"

# A throwaway HOME that keeps the real Go caches, so native jobs reuse downloaded modules.
TMPROOT="$(mktemp -d)"; trap 'chmod -R u+w "$TMPROOT" 2>/dev/null; rm -rf "$TMPROOT"' EXIT
GOENV_KEEP=(GOMODCACHE="$(go env GOMODCACHE)" GOCACHE="$(go env GOCACHE)" GOPATH="$(go env GOPATH)")
isolated() { mkdir -p "$TMPROOT/home"; env HOME="$TMPROOT/home" USERPROFILE="$TMPROOT/home" XDG_CONFIG_HOME="$TMPROOT/home/.config" "${GOENV_KEEP[@]}" "$@"; }

# The working tree (tracked and untracked, minus ignored files) as a tar stream.
tree_tar() { git ls-files -z -co --exclude-standard | while IFS= read -r -d '' f; do [ -e "$f" ] && printf '%s\0' "$f"; done | COPYFILE_DISABLE=1 tar --null -T - -cf -; }  # no macOS ._ files

job_mac() { isolated go vet ./... && isolated scripts/coverage.sh -o "$LOGS/coverage"; }

linux() {
  # Docker Desktop's DNS sometimes fails a lookup: retry, then fall back to a local copy of the image.
  local i; for i in 1 2 3; do docker pull -q --platform "linux/$1" "$IMAGE" >/dev/null && break; sleep 5; done
  docker image inspect "$IMAGE" >/dev/null || return 1
  # Tests run as a non-root user, as on GitHub's runners: root ignores file permissions,
  # so tests of unreadable files and directories would fail.
  tree_tar | docker run --rm -i --platform "linux/$1" -e GOTOOLCHAIN=local \
    -v ci-local-gomod-ci:/home/ci/go/pkg/mod -v "ci-local-gocache-ci-$1:/home/ci/.cache/go-build" "$IMAGE" \
    bash -c 'useradd -M -d /home/ci ci && chown ci:ci /home/ci /home/ci/go /home/ci/go/pkg /home/ci/go/pkg/mod /home/ci/.cache /home/ci/.cache/go-build &&
      mkdir /w && cd /w && tar -xf - && chown -R ci:ci /w &&
      su ci -s /bin/bash -c "export PATH=/usr/local/go/bin:\$PATH HOME=/home/ci GOPATH=/home/ci/go GOTOOLCHAIN=local; go vet ./... >&2 && go test -timeout 20m -json ./..."'
}
job_linux-arm64() { linux arm64 >"$LOGS/linux-arm64.json"; local s=$?; grep '"Action":"fail"' "$LOGS/linux-arm64.json"; return $s; }
job_linux-amd64() { linux amd64; }

# The repo's steps, then the tests once more as JSON for the release page.
job_windows() {
  "$WINCI" run --repo "$ROOT" || return 1
  "$WINCI" run --repo "$ROOT" -- "go test -timeout 20m -json ./..." >"$LOGS/windows.json"
}
job_windows-x64() { WINCI_GO_ARCH=amd64 "$WINCI" run --repo "$ROOT"; }

job_build() {
  local v=v0.0.0-local
  scripts/build-release.sh "$v" || return 1
  (cd dist && shasum -a 256 -c checksums.txt) || return 1
  local host; host="$(go env GOOS)_$(go env GOARCH)"
  for t in "$host" linux_amd64; do
    rm -rf "$TMPROOT/x" && mkdir -p "$TMPROOT/x" && tar -xzf "dist/${NAME}_${v}_${t}.tar.gz" -C "$TMPROOT/x" || return 1
    local bin="$TMPROOT/x/${NAME}_${v}_${t}/$NAME" got
    if [ "$t" = "$host" ]; then got="$(isolated "$bin" version)"
    else got="$(docker run --rm --platform linux/amd64 -v "$TMPROOT/x:/x:ro" debian:trixie-slim "/x/${NAME}_${v}_${t}/$NAME" version)"; fi
    echo "$t: $got"
    case "$got" in *"$v"*) ;; *) echo "version output '$got' does not carry $v" >&2; return 1 ;; esac
  done
}

job_plugin() {
  local sha; sha="$(git rev-parse --short=7 HEAD)"
  case "$NAME" in
    session-index)
      isolated scripts/build-plugin.sh "$TMPROOT/plugin" "$sha" && isolated scripts/check-plugin.sh "$TMPROOT/plugin" "$sha" &&
      PLUGIN_TAG=v0.0.0 isolated scripts/build-plugin.sh "$TMPROOT/plugin-tag" v0.0.0 && PLUGIN_TAG=v0.0.0 isolated scripts/check-plugin.sh "$TMPROOT/plugin-tag" v0.0.0 ;;
    code-index)
      isolated scripts/build-plugin.sh "$TMPROOT/plugin" && isolated scripts/check-plugin.sh "$TMPROOT/plugin" &&
      isolated scripts/build-plugin.sh "$TMPROOT/plugin-tag" v0.0.0 && PLUGIN_TAG=v0.0.0 isolated scripts/check-plugin.sh "$TMPROOT/plugin-tag" v0.0.0 ;;
    specs-index)
      isolated scripts/build-plugin.sh "$TMPROOT/plugin" "$sha" && isolated scripts/check-plugin.sh "$TMPROOT/plugin" "$sha" &&
      isolated scripts/build-plugin.sh "$TMPROOT/plugin-tag" v0.0.0 v0.0.0 && isolated scripts/check-plugin.sh "$TMPROOT/plugin-tag" v0.0.0 v0.0.0 ;;
    *) echo "no plugin job for $NAME" >&2; return 1 ;;
  esac
}

job_extras() {
  case "$NAME" in
    specs-index)
      # THIRD_PARTY_LICENSES.txt is current
      go mod download && scripts/gen-notices.sh "$TMPROOT/notices.md" && diff THIRD_PARTY_LICENSES.txt "$TMPROOT/notices.md" || return 1
      # The MCP server starts from the staged plugin tree and answers
      isolated scripts/build-plugin.sh "$TMPROOT/smoke-plugin" || return 1
      mkdir -p "$TMPROOT/project" "$TMPROOT/home/.config/specs-index" && cp -R testdata/corpus/features "$TMPROOT/project/" &&
        echo '{"provider":{"embed":"none"}}' > "$TMPROOT/home/.config/specs-index/config.json" || return 1
      (cd "$TMPROOT/project" && isolated "$TMPROOT/smoke-plugin/bin/specs-index" add features --root . &&
        isolated "$TMPROOT/smoke-plugin/bin/specs-index" index --root .) || return 1
      isolated node scripts/mcp-smoke.js "$TMPROOT/smoke-plugin" "$TMPROOT/project" ;;
    *) echo "no extra CI steps for $NAME" ;;
  esac
}

declare -a RESULTS=(); failed=0
for j in "${JOBS[@]}"; do
  declare -F "job_$j" >/dev/null || { echo "unknown job: $j (jobs: ${ALL[*]} windows-x64)" >&2; exit 2; }
  start=$SECONDS
  printf '== %s ... ' "$j"
  rm -f "$LOGS/$j.commit"
  if "job_$j" >"$LOGS/$j.log" 2>&1; then
    s=PASS
    [ -n "$(git status --porcelain -- . ':!docs')" ] || git rev-parse HEAD >"$LOGS/$j.commit"
  else s=FAIL; failed=1; fi
  echo "$s ($((SECONDS - start))s, log $LOGS/$j.log)"
  RESULTS+=("$(printf '%-12s %s %5ss' "$j" "$s" "$((SECONDS - start))")")
done
echo; echo "ci-local $NAME @ $(git rev-parse --short HEAD)$(git diff --quiet HEAD || echo ' +uncommitted')"
printf '  %s\n' "${RESULTS[@]}"
exit $failed
