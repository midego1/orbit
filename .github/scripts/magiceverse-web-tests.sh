#!/usr/bin/env bash
# Runs the web tests (apps/web, `bun test src`) and fails only on a test that is not in
# .github/magiceverse/web-test-known-failures.txt: some tests fail on coollabsio/orbit main itself, which runs no
# web tests in CI. A new failure is run once more on its own file, so a flaky test is reported but does not fail.
# Used by .github/workflows/magiceverse-checks.yml; run it from the repository root.
set -uo pipefail

known_file=.github/magiceverse/web-test-known-failures.txt
log=$(mktemp)
trap 'rm -f "$log" "$log".*' EXIT

(cd apps/web && bun test src --pass-with-no-tests) > "$log" 2>&1
status=$?
grep -E '^ *[0-9]+ (pass|fail)$|^Ran [0-9]+ tests' "$log" || true

# "<file>\t<test name>" for every failed test; bun prints the file name before the results of that file
failures() {
  awk '/^src\/.*\.test\.tsx?:$/ { file = substr($0, 1, length($0) - 1); next }
       /^\(fail\) / { name = substr($0, 8); sub(/ \[[0-9.]+m?s\]$/, "", name); print file "\t" name }' "$1"
}

grep -v -e '^#' -e '^$' "$known_file" | sort -u > "$log.known"
failures "$log" | sort -u > "$log.failed"
cut -f2 "$log.failed" | sort -u > "$log.failed-names"

if [ "$status" -ne 0 ] && [ ! -s "$log.failed" ]; then
  # bun failed without a failed test (a crash, a syntax error): never pass that
  tail -n 50 "$log"
  echo "::error::bun test failed (exit $status) without a failed test"
  exit 1
fi

# failures that are not known
awk -F'\t' 'NR == FNR { known[$0] = 1; next } !($2 in known)' "$log.known" "$log.failed" > "$log.new"
# known failures that pass now: the list can shrink
comm -23 "$log.known" "$log.failed-names" > "$log.fixed"

if [ -s "$log.fixed" ]; then
  echo "::notice::Known web test failures that pass now (remove them from $known_file):"
  sed 's/^/  /' "$log.fixed"
fi

if [ ! -s "$log.new" ]; then
  echo "Web tests: $(wc -l < "$log.failed") failures, all known (upstream)."
  exit 0
fi

echo "New web test failures, run again on their own file:"
sed 's/^/  /' "$log.new"
mapfile -t files < <(cut -f1 "$log.new" | sort -u)
(cd apps/web && bun test "${files[@]}") > "$log.again" 2>&1
failures "$log.again" | sort -u > "$log.again-failed"
# a new failure that also fails on its own
awk -F'\t' 'NR == FNR { again[$0] = 1; next } ($0 in again)' "$log.again-failed" "$log.new" > "$log.still"
if [ -s "$log.still" ]; then
  grep -v '^\s*at ' "$log.again" | tail -n 120
  echo "::error::New web test failures (not in $known_file):"
  sed 's/^/  /' "$log.still"
  exit 1
fi
echo "::warning::Flaky web tests (failed in the full run, passed on their own file):"
sed 's/^/  /' "$log.new"
