#!/usr/bin/env python3
"""Runs the web tests (`bun test src` in apps/web) and fails on every failure that is not listed in
.github/magiceverse/web-test-known-failures.txt as `<file>::<test>`.

Some tests fail on coollabsio/orbit main itself, which runs no web tests in CI; they are listed. The run also fails
when bun counts more failures, or more test files, than its JUnit report names: a test file that does not load
(a missing module, a syntax error, a throw at the top) has no test name, only a count. Each failure that is not
listed runs once more on its own, to say whether it is broken or depends on the order of the run; either way the
run fails until the test is fixed or listed.

Errors outside any test (bun's ` N error`: a timer or promise that throws after its test ended, printed as
"# Unhandled error between tests") fail the run too, unless the file they surface in and their first line are listed
as `<file>::(unhandled error) <first line>`. bun names the file that was running when the error surfaced, which need
not be the file it came from. Not caught, when every failure of the run is listed: an error that surfaces after bun
printed its summary (bun only exits 1), or one that lands while a listed failing test runs (bun charges it to that
test, so it adds no ` N error`).

Used by .github/workflows/magiceverse-checks.yml from the repository root. The self-test is
.github/scripts/magiceverse-web-tests-selftest.sh.
"""

import argparse
import os
import re
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET
from pathlib import Path

TEST_FILE = re.compile(r"(\.test|_test|\.spec|_spec)\.(ts|tsx|js|jsx|mjs|cjs|mts|cts)$")
ANSI = re.compile(r"\x1b\[[0-9;]*m")
UNHANDLED = "(unhandled error) "


def error_count(output):
    """bun's count of errors outside tests (the last summary); 0 when it prints none."""
    counts = re.findall(r"^ *(\d+) errors?$", output, re.M)
    return int(counts[-1]) if counts else 0


def unhandled(output):
    """Each "Unhandled error between tests" as (the file running then, the first line of the error)."""
    found, file, waiting = [], "", False
    for raw in output.splitlines():
        line = ANSI.sub("", raw).strip()
        # on GitHub Actions bun writes the header as a log group: `::group::<file>:`
        header = re.match(r"^(?:::group::|##\[group\])?(\S+?\.(?:test|spec)\.[cm]?[jt]sx?):$", line)
        if header:
            file = header.group(1)
        elif "Unhandled error between tests" in line:
            if waiting:
                found.append((file, "(no message)"))
            waiting = True
        elif waiting and re.match(r"^[A-Za-z]*(Error|error)\b.*: ", line):
            found.append((file, line))
            waiting = False
    if waiting:
        found.append((file, "(no message)"))
    return found


def summary(output):
    """bun's own counts: failed tests and files run (the last summary in the output)."""
    fails = re.findall(r"^ *(\d+) fail$", output, re.M)
    files = re.findall(r"^Ran \d+ tests? across (\d+) files?\.", output, re.M)
    if not fails or not files:
        return None
    return int(fails[-1]), int(files[-1])


def junit(path):
    """(files, failures): the test files of the report, and each failed test as (file, "describe > test")."""
    root = ET.parse(path).getroot()
    files, failures = set(), []

    def walk(suite, file, names):
        for child in suite:
            if child.tag == "testsuite":
                walk(child, file, names + [child.get("name", "")])
            elif child.tag == "testcase":
                if child.find("failure") is not None or child.find("error") is not None:
                    failures.append((file, " > ".join(names + [child.get("name", "")])))

    for top in root.findall("testsuite") if root.tag == "testsuites" else [root]:
        file = top.get("file") or top.get("name", "")
        files.add(file)
        walk(top, file, [])
    return files, failures


def known(path):
    entries = set()
    for number, line in enumerate(Path(path).read_text().splitlines(), 1):
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        if "::" not in line:
            sys.exit(f"{path}:{number}: write `<file>::<test>`, not {line!r}")
        file, name = line.split("::", 1)
        entries.add((file, name))
    return entries


def run(command, cwd):
    result = subprocess.run(command, cwd=cwd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    return result.returncode, result.stdout


def alone(bun, web, file, name):
    """Runs one test on its own: True when it fails again."""
    pattern = "^" + re.escape(name.replace(" > ", " ")) + "$"
    code, output = run([bun, "test", "./" + file, "-t", pattern], web)
    counts = summary(output)
    return counts is None or counts[0] > 0 or code != 0


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--web", default="apps/web")
    parser.add_argument("--known", default=".github/magiceverse/web-test-known-failures.txt")
    parser.add_argument("--bun", default="bun")
    args = parser.parse_args()
    web = Path(args.web)
    listed = known(args.known)
    listed_errors = {(file, name[len(UNHANDLED):]) for file, name in listed if name.startswith(UNHANDLED)}
    listed = {(file, name) for file, name in listed if not name.startswith(UNHANDLED)}

    with tempfile.TemporaryDirectory() as tmp:
        report = os.path.join(tmp, "junit.xml")
        code, output = run([args.bun, "test", "src", "--pass-with-no-tests", "--reporter=junit",
                            f"--reporter-outfile={report}"], web)
        counts = summary(output)
        lines = [line for line in output.splitlines() if re.match(r"^ *\d+ (pass|fail|error)$|^Ran \d+ tests", line)]
        print("\n".join(lines))
        if counts is None or not os.path.exists(report):
            print(output[-6000:])
            print(f"::error::bun test (exit {code}) wrote no summary or no JUnit report")
            return 1
        files, failures = junit(report)

    problems = []
    fail_count, file_count = counts
    if fail_count != len(failures):
        problems.append(f"bun counts {fail_count} failed tests, its report names {len(failures)}: a test file that "
                        "does not load counts as a failure without a name")
    if file_count != len(files):
        on_disk = {str(p.relative_to(web)) for p in (web / "src").rglob("*") if TEST_FILE.search(p.name)}
        missing = sorted(on_disk - files)
        problems.append(f"bun ran {file_count} test files, its report has {len(files)}; not in the report: "
                        + (", ".join(missing) if missing else "(unknown)"))
    errors = error_count(output)
    surfaced = unhandled(output)
    if errors > len(surfaced):
        problems.append(f"bun counts {errors} errors outside tests, but prints only {len(surfaced)} of them")
    for file, message in sorted(set(surfaced) - listed_errors):
        problems.append(f"{file}::{UNHANDLED}{message}: an error outside any test (a timer or promise that outlived "
                        f"its test); fix it, or, if it is upstream's, list this line in {args.known}")
    if code != 0 and not failures and not problems:
        problems.append(f"bun test failed (exit {code}) without a failed test")

    failed = set(failures)
    new = sorted(failed - listed)
    passing = sorted(listed - failed)
    if passing:
        print(f"::notice::{len(passing)} listed web tests passed in this run (some fail only in some orders; remove "
              f"a line from {args.known} once it passes in several runs)")
        for file, name in passing:
            print(f"  {file}::{name}")
    for file, name in new:
        if alone(args.bun, web, file, name):
            problems.append(f"{file}::{name}: fails, also on its own")
        else:
            problems.append(f"{file}::{name}: fails in the full run but passes on its own (it depends on the order "
                            f"of the run); fix it, or, if it is upstream's test, list it in {args.known}")

    if problems:
        print(output[-8000:] if new or fail_count != len(failures) or surfaced else "")
        for problem in problems:
            print(f"::error::{problem}")
        return 1
    print(f"Web tests: {len(failures)} failures, all listed (upstream).")
    return 0


if __name__ == "__main__":
    sys.exit(main())
