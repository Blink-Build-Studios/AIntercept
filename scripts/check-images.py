#!/usr/bin/env python3
"""Fail unless the runtime images hold only what runs in production (#146).

Builds each image for this machine's platform, untagged (the image ID only), then lists the
files its final stage adds: the layers above its base image, which is pinned by digest
(scripts/check-pins.py), so the base's own layers are known exactly.

- aintercept: `/aintercept` alone (the example Interceptors are aintercept-examples).
- aintercept-examples: the two example Interceptors.
- aintercept-api: the venv and the built UI. No MSW service worker, no tests, no samples, no
  source tree beside the installed package.
And each base, pulled here anyway, is no newer than the `# digest published` date recorded above
its FROM (the date check-pins.py holds to the 14-day release-age rule offline).

Needs Docker; `make check-images`, and CI's `images` job.
"""

import json
import pathlib
import re
import subprocess
import sys
import tarfile
import tempfile
import time

REPO = pathlib.Path(__file__).resolve().parents[1]
# name: (Dockerfile, context, target; None is the default, the last stage)
IMAGES = {
    "aintercept": ("aintercept/Dockerfile", "aintercept", None),
    "aintercept-examples": ("aintercept/Dockerfile", "aintercept", "examples"),
    "aintercept-api": ("api/Dockerfile", ".", None),
}
FROM = re.compile(r"^FROM\s+(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?\s*$", re.I | re.M)
SITE = re.compile(r"^app/\.venv/lib/python[\d.]+/site-packages/")
DEV = re.compile(r"(^|/)(tests?|samples|mocks)/|\.(stories|test|spec)[.-]|(^|/)mockServiceWorker\.js$")


def stage_base(dockerfile: str, target: str | None) -> str:
    """The image a stage starts from: the named one, or the last."""
    stages = FROM.findall(dockerfile)
    if target is None:
        return stages[-1][0]
    return next(image for image, name in stages if name.lower() == target)


def problems(kind: str, files: list[str], public: set[str]) -> list[str]:
    """What's wrong with the files an image's final stage adds (paths without the leading /)."""
    out = []
    if kind in ("aintercept", "aintercept-examples"):
        want = {"aintercept"} if kind == "aintercept" else {"redact-interceptor", "rabbit-interceptor"}
        out += [f"/{f}: not part of {kind}" for f in sorted(set(files) - want)]
        out += [f"/{f}: missing" for f in sorted(want - set(files))]
        return out
    ui_top = public | {"index.html", "assets"}
    for f in sorted(files):
        if f.startswith("app/ui/"):
            rel = f.removeprefix("app/ui/")
            if rel.split("/")[0] not in ui_top or DEV.search(rel):
                out.append(f"/{f}: not part of the production UI (index.html, assets/, ui/public)")
        elif f.startswith("app/.venv/"):
            rel = SITE.sub("", f)
            if rel != f and (rel.startswith(("tests/", "test/")) or (rel.startswith("aintercept_api/") and DEV.search(rel))):
                out.append(f"/{f}: tests or samples in the API's venv")
        else:
            out.append(f"/{f}: not the venv or the UI")
    if "app/ui/index.html" not in files:
        out.append("/app/ui/index.html: missing (the built UI)")
    if not any(SITE.sub("", f).startswith("aintercept_api/") for f in files):
        out.append("aintercept_api: not installed in /app/.venv")
    return out


def recorded_date(dockerfile: str, base: str) -> str | None:
    """The `# digest published` date check-pins.py holds above the base's FROM."""
    m = re.search(r"^#\s*digest published (\d{4}-\d{2}-\d{2})[^\n]*\nFROM\s+(?:--\S+\s+)*" + re.escape(base) + r"\b",
                  dockerfile, re.M)
    return m.group(1) if m else None


def date_problems(created: str, recorded: str | None) -> list[str]:
    """The base image can't be newer than the date recorded for it (check-pins.py's age rule)."""
    if recorded is None:
        return ["no `# digest published` date above its FROM"]
    if created[:10] > recorded:
        return [f"created {created[:10]}, after its recorded date {recorded}"]
    return []


def docker(*args: str, **kw) -> str:
    return subprocess.run(["docker", *args], check=True, text=True, stdout=subprocess.PIPE, **kw).stdout.strip()


def pull(ref: str, attempts: int = 4) -> None:
    """docker pull, retried: a registry's passing 5xx shouldn't fail the check."""
    for n in range(attempts):
        if subprocess.run(["docker", "pull", "-q", ref], stdout=subprocess.DEVNULL).returncode == 0:
            return
        if n < attempts - 1:
            time.sleep(5 * 2**n)
    sys.exit(f"check-images: couldn't pull {ref}")


def added_files(image: str, base: str) -> list[str]:
    """Every file in the layers an image adds above its base."""
    pull(base)
    layers = json.loads(docker("image", "inspect", "-f", "{{json .RootFS.Layers}}", image))
    base_layers = json.loads(docker("image", "inspect", "-f", "{{json .RootFS.Layers}}", base))
    if layers[: len(base_layers)] != base_layers:
        sys.exit(f"check-images: {image} isn't built on {base}")
    files = []
    with tempfile.TemporaryFile() as saved:
        subprocess.run(["docker", "save", image], check=True, stdout=saved)
        saved.seek(0)
        with tarfile.open(fileobj=saved) as outer:
            manifest = json.load(outer.extractfile("manifest.json"))
            for path in manifest[0]["Layers"][len(base_layers) :]:
                with tarfile.open(fileobj=outer.extractfile(path), mode="r:*") as layer:
                    files += [m.name.removeprefix("./") for m in layer if not m.isdir() and ".wh." not in m.name]
    return files


def main() -> int:
    public = {p.name for p in (REPO / "ui" / "public").iterdir()}
    errors = []
    for kind, (dockerfile, context, target) in IMAGES.items():
        args = ["build", "-q", "-f", str(REPO / dockerfile)] + (["--target", target] if target else [])
        image = docker(*args, str(REPO / context))
        text = (REPO / dockerfile).read_text()
        base = stage_base(text, target)
        files = added_files(image, base)
        created = docker("image", "inspect", "-f", "{{.Created}}", base)
        found = problems(kind, files, public) + [f"base {base}: {p}" for p in date_problems(created, recorded_date(text, base))]
        errors += [f"{kind}: {p}" for p in found]
        print(f"{kind}: {len(files)} files over its base" + ("" if found else ", ok"))
    for e in errors:
        print(e, file=sys.stderr)
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
