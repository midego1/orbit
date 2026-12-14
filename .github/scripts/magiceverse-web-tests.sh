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

# the name of every failed test ("<describe> > <test>"); bun prints each one once per file and, on GitHub Actions,
# once more in a summary at the end
failures() {
  sed -n 's/^(fail) \(.*\) \[[0-9.]*m\{0,1\}s\]$/\1/p; t; s/^(fail) \(.*\)$/\1/p' "$1" | sort -u
}

grep -v -e '^#' -e '^$' "$known_file" | sort -u > "$log.known"
failures "$log" > "$log.failed"

if [ "$status" -ne 0 ] && [ ! -s "$log.failed" ]; then
  # bun failed without a failed test (a crash, a syntax error): never pass that
  tail -n 50 "$log"
  echo "::error::bun test failed (exit $status) without a failed test"
  exit 1
fi

comm -13 "$log.known" "$log.failed" > "$log.new"
# known failures that pass in this run; some fail only after other files ran, so remove a line only when it passes
# in several runs
comm -23 "$log.known" "$log.failed" > "$log.fixed"

if [ -s "$log.fixed" ]; then
  echo "::notice::Known web test failures that passed in this run (remove a line from $known_file once it passes in several runs):"
  sed 's/^/  /' "$log.fixed"
fi

if [ ! -s "$log.new" ]; then
  echo "Web tests: $(wc -l < "$log.failed") failures, all known (upstream)."
  exit 0
fi

echo "New web test failures, run again on their own file:"
sed 's/^/  /' "$log.new"
# the test file of each new failure, found by the test's own name (the part after the last " > ")
: > "$log.files"
: > "$log.unfound"
while IFS= read -r name; do
  found=$(grep -rlF --include='*.test.ts' --include='*.test.tsx' -- "${name##* > }" apps/web/src || true)
  if [ -n "$found" ]; then echo "$found" >> "$log.files"; else echo "$name" >> "$log.unfound"; fi
done < "$log.new"
: > "$log.again"
if [ -s "$log.files" ]; then
  mapfile -t files < <(sed 's|^apps/web/||' "$log.files" | sort -u)
  (cd apps/web && bun test "${files[@]}") > "$log.again" 2>&1
fi
failures "$log.again" > "$log.again-failed"
# a new failure that also fails on its own file, or whose file was not found
{ comm -12 "$log.new" "$log.again-failed"; cat "$log.unfound"; } | sort -u > "$log.still"
if [ -s "$log.still" ]; then
  grep -v '^\s*at ' "$log.again" | tail -n 120
  echo "::error::New web test failures (not in $known_file):"
  sed 's/^/  /' "$log.still"
  exit 1
fi
echo "::warning::Flaky web tests (failed in the full run, passed on their own file):"
sed 's/^/  /' "$log.new"
