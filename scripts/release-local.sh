#!/usr/bin/env bash
# Dry run of a release, on this Mac: builds and checks exactly what the release jobs on GitHub publish,
# then prints the commands that publish it. It pushes nothing, tags nothing and creates no release:
# you run the printed commands yourself.
# Usage: scripts/release-local.sh vX.Y.Z
# Run scripts/ci-local.sh first: a release should only go out when every CI job passes.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
TAG="${1:?usage: release-local.sh vX.Y.Z}"
[[ "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "release-local: '$TAG' is not vX.Y.Z" >&2; exit 1; }
NAME="$(basename "$(git remote get-url origin)" .git)"
git diff --quiet HEAD && [ -z "$(git ls-files -o --exclude-standard)" ] || { echo "release-local: the working tree is not clean; commit first" >&2; exit 1; }
! git rev-parse -q --verify "refs/tags/$TAG" >/dev/null || [ "$(git rev-parse "$TAG^{commit}")" = "$(git rev-parse HEAD)" ] ||
  { echo "release-local: tag $TAG already exists on another commit" >&2; exit 1; }
SHA="$(git rev-parse --short=7 HEAD)"
notes="docs/releases/$TAG.md"
[ -s "$notes" ] || { echo "release-local: $notes is missing: write it with scripts/release-notes.sh" >&2; exit 1; }
! grep -q '^EDIT:' "$notes" || { echo "release-local: $notes still has an EDIT: line" >&2; exit 1; }
for os in macOS Linux Windows; do grep -q "^| $os |" "$notes" || { echo "release-local: $notes has no $os test row" >&2; exit 1; }; done

echo "== release archives"
scripts/build-release.sh "$TAG"
(cd dist && shasum -a 256 -c checksums.txt)
x="$(mktemp -d)"; trap 'rm -rf "$x"' EXIT
tar -xzf "dist/${NAME}_${TAG}_linux_amd64.tar.gz" -C "$x"
got="$(docker run --rm --platform linux/amd64 -v "$x:/x:ro" debian:trixie-slim "/x/${NAME}_${TAG}_linux_amd64/$NAME" version)"
[ "$got" = "$NAME $TAG" ] || { echo "release-local: linux/amd64 binary says '$got', not '$NAME $TAG'" >&2; exit 1; }
echo "linux/amd64: $got"

echo "== plugin tree"
PLUGIN="$ROOT/dist/plugin"
case "$NAME" in
  session-index) PLUGIN_TAG="$TAG" scripts/build-plugin.sh "$PLUGIN" "$TAG" && PLUGIN_TAG="$TAG" scripts/check-plugin.sh "$PLUGIN" "$TAG" ;;
  code-index)    scripts/build-plugin.sh "$PLUGIN" "$TAG" && scripts/check-plugin.sh "$PLUGIN" "$TAG" ;;
  specs-index)   scripts/build-plugin.sh "$PLUGIN" "$TAG" "$TAG" && scripts/check-plugin.sh "$PLUGIN" "$TAG" "$TAG" ;;
  *) echo "release-local: no plugin recipe for $NAME" >&2; exit 1 ;;
esac

remote="$(git ls-remote origin plugin | cut -f1)"
if [ -n "$remote" ] && git fetch -q --depth 1 origin plugin 2>/dev/null; then
  new="$(cd "$PLUGIN" && git init -q -b plugin . && git add -A && git write-tree)"; rm -rf "$PLUGIN/.git"
  [ "$(git rev-parse FETCH_HEAD^{tree})" = "$new" ] && echo "note: the published plugin branch already has this exact tree"
fi

cat <<EOF

Built and checked: dist/ (archives, checksums.txt) and dist/plugin (plugin tree, version ${TAG#v}).
Nothing was pushed. To publish $TAG, run these yourself:

  git tag $TAG $SHA && git push origin $TAG
EOF
[ "$NAME" = code-index ] && cat <<EOF
  gh release create $TAG dist/*.tar.gz dist/*.zip dist/checksums.txt --title $TAG --generate-notes --verify-tag
EOF
cat <<EOF
  cd dist/plugin && git init -q -b plugin && git add -A && git commit -q -m "Plugin build of $TAG ($SHA)" && git push -f $(git remote get-url origin) plugin

The last command replaces the "plugin" branch on GitHub (an orphan branch with one commit, as the CI job does);
it is what users get from claude plugin update. Pushing the tag also starts the GitHub workflow, which publishes
the same thing: if you publish by hand, disable the workflow's publish jobs first.
EOF
