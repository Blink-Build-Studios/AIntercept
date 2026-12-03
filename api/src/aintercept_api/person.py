"""A transaction's channel and a model's family, as the request rows and the drawer name them
(handoff §5.2.7, §11L.6)."""

import json
import re
from importlib import resources
from typing import Any


def _load_catalog() -> list[dict[str, Any]]:
    """The endpoint catalog (aintercept/internal/events/endpoints.json, copied here by `make regen`)."""
    data = json.loads(resources.files("aintercept_api").joinpath("endpoints.json").read_text())
    return [dict(e, segs=e["path"].strip("/").split("/")) for e in data["endpoints"]]


_CATALOG = _load_catalog()


def _match(pattern: list[str], path: list[str]) -> bool:
    """A path's segments against a pattern's: "*" is one segment, a final "**" the rest."""
    for i, p in enumerate(pattern):
        if p == "**" and i == len(pattern) - 1:
            return True
        if i >= len(path) or (p != "*" and p != path[i]) or (p == "*" and path[i] == ""):
            return False
    return len(path) == len(pattern)


def entry_of(host: str | None, method: str | None, path: str) -> dict[str, Any] | None:
    """The catalog entry naming a request (events.LookupEndpoint): the first matching host, method and
    path, else None."""
    h, m = (host or "").lower(), (method or "").upper()
    segs = re.split(r"[?#]", path, maxsplit=1)[0].strip("/").split("/")
    for e in _CATALOG:
        hosts, methods = e["hosts"], e.get("methods") or []
        if (h in hosts or "*" in hosts) and (not methods or m in methods) and _match(e["segs"], segs):
            return {k: v for k, v in e.items() if k != "segs"}
    return None


def kind_of(host: str | None, method: str | None, path: str) -> str:
    """A request's channel, as the observer's catalog names it (events.RequestChannel): the first entry
    matching host, method and path, else "unknown"."""
    e = entry_of(host, method, path)
    return str(e["channel"]) if e else "unknown"


def model_family(model: str | None) -> str:
    if not model:
        return "—"
    m = re.match(r"claude-(opus|sonnet|haiku)", model)
    return m.group(1) if m else model
