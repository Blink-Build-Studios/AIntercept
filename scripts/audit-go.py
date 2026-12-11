#!/usr/bin/env python3
"""govulncheck on every Go module, with the Go the images build with (`make audit-go`).

Fails on a vulnerability the code calls (govulncheck's own rule: symbol-level findings), unless
EXCEPTIONS lists it until a date. An exception is only for a fix too new for the 14-day
release-age rule: it names the day the fix passes, and fails from that day, and as soon as the
finding is gone, so it's removed with the bump.
"""

import json
import os
import pathlib
import re
import subprocess
import sys
from datetime import UTC, date, datetime

REPO = pathlib.Path(__file__).resolve().parents[1]
MODULES = ["aintercept", "fixture"]
GOVULNCHECK = "golang.org/x/vuln/cmd/govulncheck@v1.10.0"

# osv id: (the day the fix passes the release-age rule, why)
GO_1_26_12 = "fixed in Go 1.26.12; golang:1.26.12-bookworm was first published 2026-12-08"
EXCEPTIONS = {
    "GO-2026-7037": ("2026-12-22", GO_1_26_12),
    "GO-2026-7039": ("2026-12-22", GO_1_26_12),
    "GO-2026-7049": ("2026-12-22", GO_1_26_12),
    "GO-2026-7051": ("2026-12-22", GO_1_26_12),
    "GO-2026-7052": ("2026-12-22", GO_1_26_12 + ", and in golang.org/x/net v0.64.0, released 2026-12-08"),
}


def go_version() -> str:
    """The Go the images build with: aintercept/Dockerfile's golang:X.Y.Z builder."""
    m = re.search(r"^FROM .*\bgolang:(\d+\.\d+\.\d+)-", (REPO / "aintercept" / "Dockerfile").read_text(), re.M)
    if not m:
        sys.exit("audit-go: no golang:X.Y.Z FROM in aintercept/Dockerfile")
    return m.group(1)


def objects(out: str):
    """govulncheck -format json's stream of objects."""
    dec, i = json.JSONDecoder(), 0
    while True:
        while i < len(out) and out[i].isspace():
            i += 1
        if i >= len(out):
            return
        obj, i = dec.raw_decode(out, i)
        yield obj


def called(out: str) -> dict[str, str]:
    """The vulnerabilities the code calls, by osv id: where, and the fix."""
    found: dict[str, list[str]] = {}
    for obj in objects(out):
        f = obj.get("finding")
        if not f or "function" not in f["trace"][0]:
            continue
        vuln, entry = f["trace"][0], f["trace"][-1]
        pos = entry.get("position", {})
        where = (f"{vuln['module']}@{vuln['version']} (fixed in {f.get('fixed_version', 'no release')}), "
                 f"called from {pos.get('filename', entry.get('function'))}:{pos.get('line', '?')}")
        found.setdefault(f["osv"], [])
        if where not in found[f["osv"]]:
            found[f["osv"]].append(where)
    return {osv: "; ".join(w) for osv, w in found.items()}


def failures(found: dict[str, str], exceptions: dict[str, tuple[str, str]], today: date) -> list[str]:
    out = []
    for osv, where in sorted(found.items()):
        until = exceptions.get(osv, (None,))[0]
        if until is None:
            out.append(f"{osv}: {where} (https://pkg.go.dev/vuln/{osv})")
        elif today >= date.fromisoformat(until):
            out.append(f"{osv}: {where}; its exception ended {until}: the fix passes the release-age rule, bump it")
    for osv in sorted(set(exceptions) - set(found)):
        out.append(f"{osv}: no longer found; remove its exception from scripts/audit-go.py")
    return out


def main() -> int:
    toolchain = f"go{go_version()}"
    found = {}
    for m in MODULES:
        print(f"govulncheck {m} ({toolchain})", flush=True)
        run = subprocess.run(["go", "run", GOVULNCHECK, "-format", "json", "./..."], cwd=REPO / m, text=True,
                             stdout=subprocess.PIPE, env={**os.environ, "GOTOOLCHAIN": toolchain})
        if run.returncode != 0:
            print(f"audit-go: govulncheck failed in {m}", file=sys.stderr)
            return 1
        for osv, where in called(run.stdout).items():
            found[osv] = f"{found[osv]}; {where}" if osv in found else where
    today = datetime.now(UTC).date()
    for osv in sorted(set(found) & set(EXCEPTIONS)):
        until, why = EXCEPTIONS[osv]
        if today < date.fromisoformat(until):
            print(f"{osv}: excepted until {until} ({why}): {found[osv]}")
    errors = failures(found, EXCEPTIONS, today)
    for e in errors:
        print(e, file=sys.stderr)
    if errors:
        return 1
    print("audit-go: ok")
    return 0


if __name__ == "__main__":
    sys.exit(main())
