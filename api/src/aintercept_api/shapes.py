"""An endpoint's schema samples merged into a schema definition: the MCP server's `shape` tool
(docs/MCP.md). The samples are structure only (docs/SCHEMA_REPORT.md: keys, field numbers, type names
and length buckets); so is everything here. Only the sampler's type names are read, never a value: a
leaf that isn't one is "unknown".

Per half (request, response), by body kind:

- JSON: a JSON Schema (2020-12). Each property has the types seen with their counts (x-types), its
  presence (x-presence: seen in n of the m objects that could carry it; `required` when n = m), string
  length buckets (x-length) and, for an array, its items' schema.
- Protobuf: the field tree, by field number: wire types with counts, the same presence, length
  buckets, nested messages (fields) and repeated fields (items).
- SSE, WebSocket and framed (gRPC, Connect) streams: a schema per event or message type, and how many
  samples carried it. A type's variants (its distinct structures in one sample) each count as one
  object, so a field only some variants carry is optional.
"""

from __future__ import annotations

import re
from collections import Counter
from typing import Any

SCHEMA_DIALECT = "https://json-schema.org/draft/2020-12/schema"

_ARRAY = re.compile(r"^array\[\d+\]$")
_BUCKET = re.compile(r"^(str|string|bytes|compressed)\((0|<=8|<=64|<=512|<=4k|>4k)\)$")
_JSON_LEAF = {"int": "integer", "float": "number", "bool": "boolean", "null": "null"}
_PROTO_LEAF = {"varint", "fixed32", "fixed64", "empty"}
TRUNCATED = "…truncated…"


class Node:
    """What the samples showed at one place in the structure."""

    def __init__(self) -> None:
        self.types: Counter[str] = Counter()
        self.lengths: Counter[str] = Counter()
        self.objects = 0  # how many objects (messages) were seen here
        self.props: dict[str, Node] = {}
        self.seen: Counter[str] = Counter()  # property → objects that carried it
        self.items: Node | None = None
        self.truncated = 0

    def add(self, sk: Any, proto: bool) -> None:
        if isinstance(sk, dict):
            if len(sk) == 1:
                ((k, v),) = sk.items()
                if isinstance(v, list) and (_ARRAY.match(k) or (proto and k == "repeated")):
                    self.types["repeated" if proto else "array"] += 1
                    self.items = self.items or Node()
                    for el in v:
                        self.items.add(el, proto)
                    return
            self.types["message" if proto else "object"] += 1
            self.objects += 1
            for k, v in sk.items():
                self.props.setdefault(str(k), Node()).add(v, proto)
                self.seen[str(k)] += 1
            return
        if not isinstance(sk, str):
            self.types["unknown"] += 1
            return
        if sk == TRUNCATED:
            self.truncated += 1
            return
        if m := _BUCKET.match(sk):
            kind, bucket = m.groups()
            self.types["string" if kind == "str" else kind] += 1
            self.lengths[bucket] += 1
            return
        if proto and sk in _PROTO_LEAF:
            self.types[sk] += 1
        elif not proto and sk in _JSON_LEAF:
            self.types[_JSON_LEAF[sk]] += 1
        else:
            self.types["unknown"] += 1

    # --- output ---------------------------------------------------------------------------------

    def json_schema(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        names = sorted(self.types)
        if names:
            out["type"] = names[0] if len(names) == 1 else names
            out["x-types"] = dict(sorted(self.types.items()))
        if self.lengths:
            out["x-length"] = dict(self.lengths)
        if self.objects:
            out["properties"] = {
                k: {**self.props[k].json_schema(), "x-presence": {"seen": self.seen[k], "of": self.objects}}
                for k in sorted(self.props)
            }
            out["required"] = sorted(k for k in self.props if self.seen[k] == self.objects)
        if self.items is not None:
            out["items"] = self.items.json_schema()
        if self.truncated:
            out["x-truncated"] = self.truncated
        return out

    def proto_tree(self) -> dict[str, Any]:
        out: dict[str, Any] = {}
        wire = {k: v for k, v in self.types.items() if k not in ("message", "repeated")}
        if self.objects:
            out["type"] = "message"
            out["fields"] = {
                k: {**self.props[k].proto_tree(), "x-presence": {"seen": self.seen[k], "of": self.objects}}
                for k in sorted(self.props, key=_field_order)
            }
            out["required"] = sorted((k for k in self.props if self.seen[k] == self.objects), key=_field_order)
        if wire:
            out["wire_types"] = dict(sorted(wire.items()))
        if self.lengths:
            out["lengths"] = dict(self.lengths)
        if self.items is not None:
            out["repeated"] = self.types["repeated"]
            out["items"] = self.items.proto_tree()
        if self.truncated:
            out["x-truncated"] = self.truncated
        return out


def _field_order(k: str) -> tuple[int, str]:
    return (int(k), "") if k.isdigit() else (1 << 30, k)


def is_proto(sk: Any) -> bool:
    """A skeleton is a protobuf field tree when its keys are field numbers and its leaves the walker's
    type names (JSON's are str(..), int, ...)."""
    if isinstance(sk, dict):
        if not sk:
            return False
        return all((k.isdigit() or k == "repeated") and (is_proto(v) or v == TRUNCATED) for k, v in sk.items())
    if isinstance(sk, list):
        return all(is_proto(v) for v in sk)
    return isinstance(sk, str) and (sk in _PROTO_LEAF or sk.startswith(("string(", "bytes(", "compressed(")))


class Stream:
    """One event or message type across the samples."""

    def __init__(self) -> None:
        self.samples = 0
        self.variants = 0
        self.node = Node()
        self.proto = False

    def out(self) -> dict[str, Any]:
        schema = self.node.proto_tree() if self.proto else self.node.json_schema()
        return {"samples": self.samples, "variants": self.variants, "schema": schema}


class Half:
    """One half (request or response) across the samples."""

    def __init__(self) -> None:
        self.samples = 0
        self.kinds: Counter[str] = Counter()
        self.framings: Counter[str] = Counter()
        self.truncated = 0
        self.json = Node()
        self.proto = Node()
        self.events: dict[str, Stream] = {}
        self.messages: dict[str, Stream] = {}

    def add(self, bs: dict[str, Any]) -> None:
        self.samples += 1
        self.kinds[str(bs.get("kind") or "")] += 1
        if bs.get("framing"):
            self.framings[str(bs["framing"])] += 1
        if bs.get("truncated"):
            self.truncated += 1
        sk = bs.get("skeleton")
        if sk is not None:
            if bs.get("kind") == "protobuf" or is_proto(sk):
                self.proto.add(sk, True)
            else:
                self.json.add(sk, False)
        for field, streams in (("events", self.events), ("messages", self.messages)):
            for typ, variants in (bs.get(field) or {}).items():
                st = streams.setdefault(str(typ), Stream())
                st.samples += 1
                for v in variants or []:
                    st.variants += 1
                    st.proto = st.proto or (typ != "end" and is_proto(v))
                    st.node.add(v, st.proto)

    def out(self) -> dict[str, Any]:
        out: dict[str, Any] = {"samples": self.samples, "kinds": dict(self.kinds), "truncated": self.truncated}
        if self.framings:
            out["framings"] = dict(self.framings)
        if self.json.types:
            out["json"] = {"$schema": SCHEMA_DIALECT, **self.json.json_schema()}
        if self.proto.types:
            out["protobuf"] = self.proto.proto_tree()
        if self.events:
            out["events"] = {k: self.events[k].out() for k in sorted(self.events)}
        if self.messages:
            out["messages"] = {k: self.messages[k].out() for k in sorted(self.messages)}
        return out


def merge(samples: list[dict[str, Any]]) -> dict[str, Any]:
    """Schema samples (the observers' records) merged: per half, see the module's docstring. A sample
    that isn't one is skipped."""
    req, resp = Half(), Half()
    for s in samples:
        fp = s.get("schema_fingerprint") or {}
        if isinstance(fp.get("request"), dict):
            req.add(fp["request"])
        if isinstance(fp.get("response"), dict):
            resp.add(fp["response"])
    return {"request": req.out(), "response": resp.out()}
