#!/usr/bin/env bash
# Self-test of .github/scripts/magiceverse-web-tests.py on small test trees: it must pass only when every failure is
# listed, and fail on an unlisted failure, a test file that does not load, a failure that depends on the order of the
# run, a listed name in another file, and an unlisted error outside any test. Run from the repository root; needs bun and python3.
set -euo pipefail
gate=$(pwd)/.github/scripts/magiceverse-web-tests.py
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
failed=0

# case <name> <expected exit> <expected text>: runs the gate on $tmp/<name> with its known.txt
case_() {
  local name=$1 want=$2 text=$3 code=0
  python3 -I "$gate" --web "$tmp/$name" --known "$tmp/$name/known.txt" > "$tmp/$name.log" 2>&1 || code=$?
  if [ "$code" != "$want" ] || ! grep -qF -- "$text" "$tmp/$name.log"; then
    echo "FAIL $name: exit $code (want $want), text '$text'"
    sed 's/^/    /' "$tmp/$name.log" | tail -n 30
    failed=1
  else
    echo "ok   $name"
  fi
}

tree() { mkdir -p "$tmp/$1/src"; printf '%s\n' "${@:2}" > "$tmp/$1/known.txt"; }
file() { mkdir -p "$(dirname "$tmp/$1")"; cat > "$tmp/$1"; }

base() {
  file "$1/src/a.test.ts" <<'EOF'
import { describe, expect, test } from 'bun:test'
test('passes', () => expect(1).toBe(1))
describe('Group', () => { test('known fails', () => expect(1).toBe(2)) })
EOF
}

# 1. every failure listed: pass
tree listed 'src/a.test.ts::Group > known fails'
base listed
case_ listed 0 "all listed"

# 2. a failure that is not listed: fail
tree unlisted 'src/a.test.ts::Group > known fails'
base unlisted
file unlisted/src/b.test.ts <<'EOF'
import { expect, test } from 'bun:test'
test('new failure', () => expect('a').toBe('b'))
EOF
case_ unlisted 1 "src/b.test.ts::new failure: fails, also on its own"

# 3. a test file that does not load, next to a listed failure: fail
tree noload 'src/a.test.ts::Group > known fails'
base noload
file noload/src/broken.test.ts <<'EOF'
import './does-not-exist'
import { test } from 'bun:test'
test('never runs', () => {})
EOF
case_ noload 1 "does not load"

# 4. a failure that only shows after another test ran (state left behind): fail, named as order-dependent
tree order 'src/a.test.ts::Group > known fails'
base order
file order/src/c.test.ts <<'EOF'
import { expect, test } from 'bun:test'
const state = globalThis as { leaked?: boolean }
test('leaves state behind', () => { state.leaked = true })
test('needs a clean state', () => expect(state.leaked).toBeUndefined())
EOF
case_ order 1 "src/c.test.ts::needs a clean state: fails in the full run but passes on its own"

# 5. a listed name in another file does not excuse a failure: fail
tree otherfile 'src/a.test.ts::Group > known fails'
base otherfile
file otherfile/src/d.test.ts <<'EOF'
import { describe, expect, test } from 'bun:test'
describe('Group', () => { test('known fails', () => expect(1).toBe(2)) })
EOF
case_ otherfile 1 "src/d.test.ts::Group > known fails"

# 6. an error outside any test (a timer that throws after its test ended), next to a listed failure: fail
leak() {
  file "$1/src/leak.test.ts" <<'EOF'
import { beforeAll, describe, expect, test } from 'bun:test'
test('leaks a timer', () => { setTimeout(() => { throw new Error('boom') }, 5); expect(1).toBe(1) })
describe('later', () => {
  beforeAll(async () => { await new Promise((r) => setTimeout(r, 50)) })
  test('runs after a slow hook', () => {})
})
EOF
}
tree outside 'src/a.test.ts::Group > known fails'
base outside
leak outside
case_ outside 1 "src/leak.test.ts::(unhandled error) error: boom: an error outside any test"

# 7. the same error, listed with the file it surfaces in and its first line: pass
tree outsidelisted 'src/a.test.ts::Group > known fails' 'src/leak.test.ts::(unhandled error) error: boom'
base outsidelisted
leak outsidelisted
case_ outsidelisted 0 "all listed"

# 8. a line without a file: refused
tree format 'Group > known fails'
base format
case_ format 1 "write \`<file>::<test>\`"

exit "$failed"
