#!/usr/bin/env bash
# Measures what the tests cover, two ways:
#   statements  go test -coverprofile over every package (the plain default
#               mode: each package counts what its own tests execute)
#   scenarios   the matrix combinations (subtests named "combo:...", from
#               internal/matrixtest) and the Gherkin scenarios that passed
# It writes the profile, the per-package table and one document per matrix
# under the output folder (default .git/coverage, which git never tracks).
#
#   scripts/coverage.sh [-o DIR] [-min PERCENT] [packages...]
#
# With -min it exits 1 when the total statement coverage is below PERCENT.
set -euo pipefail
cd "$(dirname "$0")/.."

out=.git/coverage
min=
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out=$2; shift 2 ;;
    -min) min=$2; shift 2 ;;
    *) break ;;
  esac
done
[ $# -gt 0 ] || set -- ./...

# A package with no tests counts as 0% only if go test can run the covdata
# tool. A toolchain that go downloaded into the module cache has no covdata
# and cannot build one there (the cache is read-only), and go test then fails
# those packages with "no such tool covdata". Use a writable copy of the
# toolchain, with covdata built into it, kept under COVERAGE_GOROOT_DIR.
if [ ! -x "$(go env GOTOOLDIR)/covdata" ]; then
  src=$(go env GOROOT)
  dst=${COVERAGE_GOROOT_DIR:-${TMPDIR:-/tmp}/coverage-goroot}/$(go env GOVERSION)
  # One run at a time makes the copy; a run that starts meanwhile waits for it.
  mkdir -p "$(dirname "$dst")"
  until mkdir "$dst.lock" 2>/dev/null; do sleep 1; done
  trap 'rmdir "$dst.lock" 2>/dev/null || true' EXIT
  if [ ! -x "$dst/bin/go" ] || [ ! -x "$(GOTOOLCHAIN=local GOROOT=$dst "$dst/bin/go" env GOTOOLDIR)/covdata" ]; then
    if [ -e "$dst" ]; then chmod -R u+w "$dst"; rm -rf "$dst"; fi
    cp -R "$src" "$dst"
    chmod -R u+w "$dst"
    (cd "$dst/src" && GOTOOLCHAIN=local GOROOT=$dst "$dst/bin/go" build \
      -o "$(GOTOOLCHAIN=local GOROOT=$dst "$dst/bin/go" env GOTOOLDIR)/covdata" cmd/covdata)
  fi
  rmdir "$dst.lock"
  trap - EXIT
  export GOTOOLCHAIN=local GOROOT=$dst PATH="$dst/bin:$PATH"
fi

rm -rf "$out"
mkdir -p "$out/matrices"
out=$(cd "$out" && pwd)

status=0
MATRIX_DOC_DIR="$out/matrices" go test -count=1 -timeout 30m -json \
  -coverprofile="$out/cover.out" "$@" > "$out/test.json" || status=$?

go tool cover -func="$out/cover.out" > "$out/func.txt"
total=$(awk '/^total:/ {sub("%","",$NF); print $NF}' "$out/func.txt")

# One line per package: statement coverage as go test printed it.
grep -o '"Output":"[^"]*coverage: [^"]*' "$out/test.json" |
  sed -e 's/"Output":"//' -e 's/\\t/ /g' -e 's/\\n//' | grep -v '^coverage:' > "$out/packages.txt" || true

# The helper's own tests run matrices too; they are not scenarios of the product.
product() { grep -v '/internal/matrixtest"' "$out/test.json" || true; }
combos=$(product | grep '"Action":"pass"' | grep -c '"Test":"[^"]*/combo:' || true)
combos_failed=$(product | grep '"Action":"fail"' | grep -c '"Test":"[^"]*/combo:' || true)
matrices=$(find "$out/matrices" -name '*.md' | wc -l | tr -d ' ')
# godog reports each scenario as a subtest of the Test...Scenarios function.
scenarios=$(grep '"Action":"pass"' "$out/test.json" | grep -c '"Test":"Test[A-Za-z0-9_]*Scenarios/' || true)
failed=$(grep '"Action":"fail"' "$out/test.json" | grep -c '"Test":"' || true)

cat "$out/packages.txt"
echo
echo "statements:          $total%"
echo "matrices:            $matrices"
echo "matrix combinations: $combos passed, $combos_failed failed"
echo "Gherkin scenarios:   $scenarios passed"
echo "failed tests:        $failed"
echo "details:             $out"

[ "$status" -eq 0 ] || { echo "go test failed (exit $status)"; exit "$status"; }
if [ -n "$min" ] && awk -v t="$total" -v m="$min" 'BEGIN { exit !(t < m) }'; then
  echo "statement coverage $total% is below $min%"
  exit 1
fi
