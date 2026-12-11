#!/usr/bin/env python3
"""govulncheck on every Go module, with the Go the images build with, and the Go modules' release
age (`make audit-go`, CI's audit-go job; both need the network).

- govulncheck: fails on any vulnerability the code calls (govulncheck's own rule: symbol-level
  findings).
- Release age: every module in each build list (`go list -m all`) was released at least 14 days
  ago, by the module proxy's time, unless its go.mod require line carries a security exception
  naming the advisories the version fixes (`// security exception: GO-...`; the owner's rule, and
  scripts/check-pins.py's format). Under age without one fails.
"""

import importlib.util
import json
import os
import pathlib
import re
import subprocess
import sys
from datetime import UTC, datetime, timedelta

REPO = pathlib.Path(__file__).resolve().parents[1]
MODULES = ["aintercept", "fixture"]
GOVULNCHECK = "golang.org/x/vuln/cmd/govulncheck@v1.10.0"
MIN_AGE = timedelta(days=14)
REQUIRE = re.compile(r"^\s*(?:require\s+)?([\w.~/-]+\.[\w.~/-]+)\s+v\S+")

_spec = importlib.util.spec_from_file_location("check_pins", REPO / "scripts" / "check-pins.py")
pins = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(pins)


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


def requires(gomod: str) -> set[str]:
    """The modules a go.mod requires: tidy, every module the build uses."""
    return {m.group(1) for line in gomod.splitlines() if (m := REQUIRE.match(line))}


def module_age_errors(mods: list[dict], exceptions: dict[str, list[str] | None], now: datetime,
                      required: set[str] | None = None) -> list[str]:
    """`go list -m -json all`'s modules (those go.mod requires) released less than 14 days ago
    without a security exception."""
    out = []
    for m in mods:
        if m.get("Main") or "Time" not in m or (required is not None and m["Path"] not in required):
            continue
        released = datetime.fromisoformat(m["Time"].replace("Z", "+00:00"))
        if now - released < MIN_AGE and not exceptions.get(m["Path"]):
            out.append(f"{m['Path']}@{m['Version']}: released {released.date()}, less than 14 days ago "
                       "(a security fix may override this: `// security exception: <advisory IDs>` on its require line)")
    return out


def main() -> int:
    toolchain = f"go{go_version()}"
    env = {**os.environ, "GOTOOLCHAIN": toolchain}
    found, errors = {}, []
    for m in MODULES:
        print(f"govulncheck {m} ({toolchain})", flush=True)
        run = subprocess.run(["go", "run", GOVULNCHECK, "-format", "json", "./..."], cwd=REPO / m, text=True,
                             stdout=subprocess.PIPE, env=env)
        if run.returncode != 0:
            print(f"audit-go: govulncheck failed in {m}", file=sys.stderr)
            return 1
        for osv, where in called(run.stdout).items():
            found[osv] = f"{found[osv]}; {where}" if osv in found else where
        # The module's own build list (GOWORK=off: go.work would merge the modules'), its release times
        # from the module proxy.
        listed = subprocess.run(["go", "list", "-m", "-json", "all"], cwd=REPO / m, text=True,
                                stdout=subprocess.PIPE, env={**env, "GOWORK": "off"}, check=True)
        gomod = (REPO / m / "go.mod").read_text()
        errors += [f"{m}: {e}" for e in module_age_errors(list(objects(listed.stdout)), pins.gomod_exceptions(gomod),
                                                          datetime.now(UTC), requires(gomod))]
    errors = [f"{osv}: {where} (https://pkg.go.dev/vuln/{osv})" for osv, where in sorted(found.items())] + errors
    for e in errors:
        print(e, file=sys.stderr)
    if errors:
        return 1
    print("audit-go: ok")
    return 0


if __name__ == "__main__":
    sys.exit(main())
