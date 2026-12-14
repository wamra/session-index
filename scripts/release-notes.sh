#!/usr/bin/env bash
# Writes the release page text for a version to stdout: what changed since the
# previous version tag, then the test figures of the last coverage run.
#
#   scripts/coverage.sh                       # produces the figures (.git/coverage)
#   scripts/release-notes.sh v1.2.3 > docs/releases/v1.2.3.md
#
# usage: release-notes.sh [-c DIR] [-t NAME=FILE]... VERSION [PREVIOUS_TAG]
#   -c DIR        coverage output to read (default: .git/coverage)
#   -t NAME=FILE  the output of `go test -json ./...` on one more system, for its row of the
#                 table, for example -t Linux=linux.json -t Windows=windows.json. The first row
#                 is the system the coverage ran on.
#
# VERSION need not be a tag yet: before the tag exists the changes are those up to HEAD.
# The file is a draft. "What's new" holds the commit subjects, oldest first: rewrite them as what
# a user gets. Every line that starts with "EDIT:" must be replaced by hand; the tag build
# refuses a file that still has one.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
usage="usage: release-notes.sh [-c DIR] [-t NAME=FILE]... VERSION [PREVIOUS_TAG]"
cov=".git/coverage"
others=()
while getopts "c:t:" opt; do
  case "$opt" in
    c) cov="$OPTARG" ;;
    t) case "$OPTARG" in *=*) others+=("$OPTARG") ;; *) echo "$usage" >&2; exit 2 ;; esac ;;
    *) echo "$usage" >&2; exit 2 ;;
  esac
done
shift $((OPTIND - 1))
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

[ -s "$cov/test.json" ] && [ -s "$cov/func.txt" ] ||
  { echo "no coverage output in $cov: run scripts/coverage.sh first" >&2; exit 1; }

# Events of one action in one test output. Top-level tests are counted: a subtest has a slash in its name.
events() { grep "\"Action\":\"$2\"" "$1" || true; }
count() { grep -c "$@" || true; }
row() {
  local name="$1" file="$2"
  [ -s "$file" ] || { echo "no test output in $file" >&2; exit 1; }
  echo "| $name | $(events "$file" pass | count '"Test":"[^"/]*"') | $(events "$file" fail | count '"Test":"[^"/]*"') |"
}
case "$(uname -s)" in Darwin) here="macOS" ;; Linux) here="Linux" ;; *) here="Windows" ;; esac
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
row "$here" "$cov/test.json"
for o in ${others[@]+"${others[@]}"}; do row "${o%%=*}" "${o#*=}"; done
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
