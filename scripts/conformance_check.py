"""Fail if a failing conformance check is not a missing test fixture.

The conformance suite baselines whole scenarios. Some scenarios mix checks that
need a fixture (a test tool the suite expects) with checks about real protocol
behavior, so baselining the scenario would hide a regression in the real checks.
This script reads the saved results and allows a failure only when its message
says a fixture is missing.

Usage: python3 -I conformance_check.py <results-dir>
"""
import json
import pathlib
import re
import sys

# Messages the suite prints when the server under test lacks a fixture.
FIXTURE = re.compile(
    r"unknown (tool|prompt)"
    r"|Tool '[^']*' not found"
    r"|Not testable"
    r"|Resource not found"
    r"|Prerequisite failed"
    r"|Expected InputRequiredResult",
    re.IGNORECASE,
)


# The Tasks extension is not implemented on purpose (issue #934, blocked on the
# Go SDK) and its scenarios are not scored for 2026-07-28. They fail for that
# reason, not for a missing fixture, so they are skipped here.
SKIPPED_PREFIX = "server-tasks-"


def main() -> int:
    root = pathlib.Path(sys.argv[1])
    bad = []
    seen = 0
    for path in sorted(root.glob("*/checks.json")):
        if path.parent.name.startswith(SKIPPED_PREFIX):
            continue
        for check in json.loads(path.read_text()):
            if check.get("status") != "FAILURE":
                continue
            seen += 1
            msg = check.get("errorMessage") or ""
            if not FIXTURE.search(msg):
                bad.append(f"{path.parent.name}: {check.get('id')}: {msg[:200]}")
    if bad:
        print("Failing checks that are not missing fixtures (real regressions):")
        for line in bad:
            print("  -", line)
        return 1
    print(f"ok: {seen} failing checks, all missing-fixture messages")
    return 0


if __name__ == "__main__":
    sys.exit(main())
