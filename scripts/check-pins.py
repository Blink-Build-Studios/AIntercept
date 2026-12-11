#!/usr/bin/env python3
"""Fail unless dependencies are pinned exactly and the two-week release-age rule
is configured (docs/ui/BUILD_PLAN.md §11).

- ui/package.json: every dependency is an exact x.y.z version; packageManager is exact.
- ui/pnpm-workspace.yaml: minimumReleaseAge >= 20160 minutes (14 days), so pnpm
  refuses to install anything released in the last two weeks.
- api/pyproject.toml: every runtime and dev dependency is `name==x.y.z`, and
  [tool.uv] exclude-newer is at least 14 days in the past, so uv resolves nothing newer.
- The Postgres image (docs/PIPELINE.md v7): docker-compose.yml pins it by digest, and every CI
  service container runs that same image (scripts/test-pg.sh reads it from docker-compose.yml).
- Every Dockerfile's FROM is a tag pinned by digest (`golang:1.26.12-bookworm@sha256:...`), unless
  it names an earlier stage, under a `# digest published YYYY-MM-DD` line at least 14 days old (the
  release-age rule, read from the registry when pinning: the image config's `created`, or the tag's
  history), and every Go builder is the same image (`make audit-go` runs
  govulncheck with its Go).
- Every workflow `uses:` is pinned to a full commit SHA, with its version in a comment
  (`actions/checkout@<sha> # v4.4.0`).
The owner's exception to the release-age rule: a security fix may override it, recorded with the
advisory IDs it fixes, and only that way. A FROM's line reads `# digest published 2026-12-08;
security exception: GO-2026-7037, ...`; a Go module's require line carries `// security exception:
GO-...` (scripts/audit-go.py checks Go modules' release dates, from the module proxy). Under age
without an advisory still fails.
Lockfile freshness is checked by CI's `pnpm install --frozen-lockfile` and `uv sync --locked`.
"""

import json
import os
import pathlib
import re
import sys
import tomllib
from datetime import UTC, datetime, timedelta

REPO = pathlib.Path(__file__).resolve().parents[1]
EXACT = re.compile(r"^\d+\.\d+\.\d+$")
MIN_AGE = timedelta(days=14)
DIGEST_REF = re.compile(r"^[a-z0-9][\w./-]*(?::\d+/[\w./-]+)?:[\w.-]+@sha256:[0-9a-f]{64}$")
FROM = re.compile(r"^FROM\s+(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?\s*$", re.I)
USES = re.compile(r"^\s*(?:-\s+)?uses:\s*['\"]?([^'\"\s#]+)['\"]?\s*(#.*)?$")
PUBLISHED = re.compile(r"^#\s*digest published (\d{4}-\d{2}-\d{2})(?:;\s*security exception:(.*))?$")
ADVISORY = re.compile(r"^(GO-\d{4}-\d+|CVE-\d{4}-\d+|GHSA(-[0-9a-z]{4}){3})$")


def advisories(text: str) -> list[str] | None:
    """A security exception's advisory IDs (GO-, CVE- or GHSA-), comma-separated; None unless all are."""
    ids = [i.strip() for i in text.split(",")]
    return ids if all(ADVISORY.match(i) for i in ids) else None
SKIP_DIRS = {".git", "node_modules", ".venv", "data", ".cache", "dist", "storybook-static"}


def dockerfile_lines(text: str) -> list[tuple[str, str]]:
    """The Dockerfile's instructions, with line continuations joined, each with the comment line
    right above it ("" if none)."""
    lines, cur, above, prev = [], "", "", ""
    for raw in text.splitlines():
        if not cur and raw.lstrip().startswith("#"):
            prev = raw.strip()
            continue
        if not cur:
            above, prev = prev, ""
        if raw.rstrip().endswith("\\"):
            cur += raw.rstrip()[:-1] + " "
            continue
        lines.append((cur + raw, above))
        cur = ""
    if cur:
        lines.append((cur, above))
    return lines


def froms(text: str) -> list[tuple[str, str | None, str]]:
    """Each FROM's image, stage name, and the comment line above it."""
    out = []
    for line, above in dockerfile_lines(text):
        m = FROM.match(line.strip())
        if m:
            out.append((m.group(1), m.group(2), above))
    return out


def dockerfile_errors(path: str, text: str, now: datetime | None = None) -> list[str]:
    now = now or datetime.now(UTC)
    errors, stages = [], set()
    for image, stage, above in froms(text):
        if image.lower() in stages or image == "scratch":
            pass
        elif not DIGEST_REF.match(image):
            errors.append(f"{path}: FROM {image}: pin a tag by digest (name:tag@sha256:...)")
        elif not (m := PUBLISHED.match(above)):
            errors.append(f"{path}: FROM {image}: say when the digest was published, on the line above "
                          "(# digest published YYYY-MM-DD)")
        elif m.group(2) is not None and advisories(m.group(2)) is None:
            errors.append(f"{path}: FROM {image}: a security exception names the advisories it fixes "
                          "(; security exception: GO-..., CVE-...)")
        elif m.group(2) is None and now - datetime.fromisoformat(m.group(1)).replace(tzinfo=UTC) < MIN_AGE:
            errors.append(f"{path}: FROM {image}: its digest, published {m.group(1)}, is less than 14 days old "
                          "(a security fix may override this: add `; security exception: <advisory IDs>`)")
        if stage:
            stages.add(stage.lower())
    return errors


def go_builder_errors(files: dict[str, str]) -> list[str]:
    """Every Go builder is one image, so govulncheck checks the Go every image is built with."""
    seen = {image: path for path, text in files.items() for image, _, _ in froms(text) if image.startswith("golang:")}
    if len(seen) > 1:
        return [f"Dockerfiles build with different Go images: {', '.join(f'{p} {i}' for i, p in sorted(seen.items()))}"]
    return []


def dockerfiles() -> dict[str, str]:
    """Every Dockerfile in the repo, by path from the root."""
    out = {}
    for root, dirs, names in os.walk(REPO):
        dirs[:] = [d for d in dirs if d not in SKIP_DIRS]
        for name in names:
            if name == "Dockerfile" or name.startswith("Dockerfile.") or name.endswith(".Dockerfile"):
                p = pathlib.Path(root) / name
                out[str(p.relative_to(REPO))] = p.read_text()
    return out


GO_REQUIRE = re.compile(r"^\s*(?:require\s+)?([\w.~/-]+\.[\w.~/-]+)\s+(v\S+)\s*//(.*)$")
SECURITY_EXCEPTION = re.compile(r"security exception:(.*)$")


def gomod_exceptions(text: str) -> dict[str, list[str] | None]:
    """The go.mod requirements under a security exception (`// [indirect; ]security exception:
    GO-...`): module path to its advisories, or None when they aren't advisory IDs."""
    out = {}
    for line in text.splitlines():
        m = GO_REQUIRE.match(line)
        if m and (e := SECURITY_EXCEPTION.search(m.group(3))):
            out[m.group(1)] = advisories(e.group(1))
    return out


def gomod_errors(path: str, text: str) -> list[str]:
    return [f"{path}: {mod}: a security exception names the advisories it fixes (// security exception: GO-...)"
            for mod, ids in gomod_exceptions(text).items() if ids is None]


def workflow_errors(path: str, text: str) -> list[str]:
    errors = []
    for n, line in enumerate(text.splitlines(), 1):
        m = USES.match(line)
        if not m:
            continue
        ref, comment = m.group(1), m.group(2) or ""
        if ref.startswith("./"):
            continue
        if ref.startswith("docker://"):
            if not DIGEST_REF.match(ref.removeprefix("docker://")):
                errors.append(f"{path}:{n}: uses {ref}: pin the image by digest")
            continue
        action, _, version = ref.partition("@")
        if not re.fullmatch(r"[0-9a-f]{40}", version):
            errors.append(f"{path}:{n}: uses {ref}: pin a full commit SHA (with the version in a comment)")
        elif not re.match(r"#\s*v?\d+(\.\d+)*\b", comment):
            errors.append(f"{path}:{n}: uses {action}@{version}: say its version in a comment (# vX.Y.Z)")
    return errors


def main() -> int:
    errors: list[str] = []

    pkg = json.loads((REPO / "ui" / "package.json").read_text())
    for section in ("dependencies", "devDependencies"):
        for name, spec in pkg.get(section, {}).items():
            if not EXACT.match(spec):
                errors.append(f"ui/package.json {section}.{name} = {spec!r}: pin an exact version")
    if not re.match(r"^pnpm@\d+\.\d+\.\d+$", pkg.get("packageManager", "")):
        errors.append("ui/package.json packageManager must be an exact pnpm@x.y.z")

    ws = (REPO / "ui" / "pnpm-workspace.yaml").read_text()
    m = re.search(r"^minimumReleaseAge:\s*(\d+)\s*$", ws, re.M)
    if not m or int(m.group(1)) < MIN_AGE.days * 24 * 60:
        errors.append("ui/pnpm-workspace.yaml minimumReleaseAge must be >= 20160 (14 days)")

    py = tomllib.loads((REPO / "api" / "pyproject.toml").read_text())
    deps = list(py["project"].get("dependencies", []))
    for group in py.get("dependency-groups", {}).values():
        deps += group
    for d in deps:
        if not re.match(r"^[A-Za-z0-9_.-]+==\d+(\.\d+)*$", d):
            errors.append(f"api/pyproject.toml dependency {d!r}: pin as name==x.y.z")
    cutoff = py.get("tool", {}).get("uv", {}).get("exclude-newer")
    if not cutoff:
        errors.append("api/pyproject.toml [tool.uv] exclude-newer is missing")
    elif datetime.now(UTC) - datetime.fromisoformat(cutoff.replace("Z", "+00:00")) < MIN_AGE:
        errors.append(f"api/pyproject.toml exclude-newer {cutoff} is less than 14 days ago")

    postgres = re.compile(r"^\s*image:\s*(postgres:\S+)", re.M)
    pinned = postgres.findall((REPO / "docker-compose.yml").read_text())
    if len(pinned) != 1 or not re.fullmatch(r"postgres:[\w.-]+@sha256:[0-9a-f]{64}", pinned[0]):
        errors.append(f"docker-compose.yml: one postgres image, pinned by digest (found {pinned})")
    else:
        for wf in sorted((REPO / ".github" / "workflows").glob("*.yml")):
            for image in postgres.findall(wf.read_text()):
                if image != pinned[0]:
                    errors.append(f"{wf.relative_to(REPO)}: {image} isn't docker-compose.yml's {pinned[0]}")

    files = dockerfiles()
    for path, text in sorted(files.items()):
        errors += dockerfile_errors(path, text)
    errors += go_builder_errors(files)
    for m in ("aintercept", "fixture"):
        errors += gomod_errors(f"{m}/go.mod", (REPO / m / "go.mod").read_text())
    for wf in sorted((REPO / ".github" / "workflows").glob("*.yml")):
        errors += workflow_errors(str(wf.relative_to(REPO)), wf.read_text())

    for e in errors:
        print(e, file=sys.stderr)
    if errors:
        return 1
    print("pins: ok")
    return 0


if __name__ == "__main__":
    sys.exit(main())
