#!/usr/bin/env bash
# Writes the release page text for a version to stdout: what changed since the
# previous version tag, then the test figures of the last coverage run.
#
#   scripts/ci-local.sh                       # produces the figures for all three systems
#   scripts/release-notes.sh v1.2.3 > docs/releases/v1.2.3.md
#
# usage: release-notes.sh VERSION [PREVIOUS_TAG]
#
# Stops unless the macOS, Linux and Windows jobs of scripts/ci-local.sh passed on this code.
# VERSION need not be a tag yet: before the tag exists the changes are those up to HEAD.
# The file is a draft: write "What's new", "Upgrading" and "Known issues" with
# scripts/release-notes-prompt.md. The tag build refuses a file that still has a line
# starting with "EDIT:".
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
usage="usage: release-notes.sh VERSION [PREVIOUS_TAG]"
[ $# -ge 1 ] || { echo "$usage" >&2; exit 2; }
version="$1"

end="HEAD"
if git rev-parse -q --verify "refs/tags/$version" >/dev/null; then end="$version"; fi
prev="${2:-}"
if [ -z "$prev" ]; then
  prev=$(git describe --tags --abbrev=0 --match 'v*' "$end^" 2>/dev/null || true)
fi
range="$end"
[ -z "$prev" ] || range="$prev..$end"

logs="$(git rev-parse --absolute-git-dir)/ci-local"
cov="$logs/coverage"
for job in mac linux-arm64 windows; do
  sha=$(cat "$logs/$job.commit" 2>/dev/null) && git diff --quiet "$sha" "$end" -- . ':!docs' ||
    { echo "no passing '$job' run for this code: run scripts/ci-local.sh on a committed tree" >&2; exit 1; }
done

# Events of one action in one test output. Top-level tests are counted: a subtest has a slash in its name.
events() { grep "\"Action\":\"$2\"" "$1" || true; }
count() { grep -c "$@" || true; }
row() {
  local name="$1" file="$2"
  [ -s "$file" ] || { echo "no test output in $file" >&2; exit 1; }
  echo "| $name | $(events "$file" pass | count '"Test":"[^"/]*"') | $(events "$file" fail | count '"Test":"[^"/]*"') |"
}
total=$(awk '/^total:/ {print $NF}' "$cov/func.txt")
# The helper's own tests run matrices too; they are not scenarios of the product.
combos=$(events "$cov/test.json" pass | grep -v '/internal/matrixtest"' | count '"Test":"[^"]*/combo:')
scenarios=$(events "$cov/test.json" pass | count '"Test":"Test[A-Za-z0-9_]*Scenarios/')

echo "## What's new"
echo
if [ -n "$(git log --no-merges --format=%s "$range" | head -1)" ]; then
  git log --no-merges --reverse --format='- %s' "$range"
else
  echo "- No changes."
fi
echo
echo "## Upgrading"
echo
echo "EDIT: say whether anything breaks, what happens to stored data, and how to update."
echo
echo "## Tested"
echo
echo "| System | Tests passed | Failed |"
echo "|---|---|---|"
row macOS "$cov/test.json"
row Linux "$logs/linux-arm64.json"
row Windows "$logs/windows.json"
echo
line="Code covered by tests: $total"
[ "$((combos + scenarios))" -eq 0 ] || line="Scenarios checked: $((combos + scenarios)) · $line"
echo "$line"
echo
echo "## Known issues"
echo
echo "EDIT: list what a user should watch for, or write \"None known.\""
url=$(git config --get remote.origin.url | sed -e 's#^git@github.com:#https://github.com/#' -e 's#\.git$##')
case "$url" in
  https://github.com/*) [ -z "$prev" ] || { echo; echo "All commits: $url/compare/$prev...$version"; } ;;
esac
