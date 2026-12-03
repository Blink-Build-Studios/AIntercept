"""The MCP server's `shape` tool (aintercept_api.shapes, docs/MCP.md): an endpoint's schema samples
merged into a schema definition. The samples are the sampler's own output on the capture corpus's
real (anonymized) calls, as each case's expect.json records it (`shape.request`, `shape.response`),
plus small hand-written skeletons for the merge's rules."""

import gzip
import json
import pathlib

import pytest

from aintercept_api import mcp_server, shapes
from aintercept_api.mcp_server import Tools
from aintercept_api.objects import LocalSource

CAPTURES = pathlib.Path(__file__).resolve().parents[2] / "aintercept" / "internal" / "events" / "testdata" / "captures"


def corpus_shape(case: str, half: str) -> dict:
    """The sampler's body shape of a corpus case's request or response."""
    return dict(json.loads((CAPTURES / case / "expect.json").read_text())[f"shape.{half}"])


def rec(request=None, response=None, path="/p", shape="s1", status=200, method="POST"):
    fp = {"reason": "no_model", "status": "unrecognized", "shape": shape}
    if request is not None:
        fp["request"] = request
    if response is not None:
        fp["response"] = response
    return {"host": "h.example", "method": method, "path": path, "status": status, "schema_fingerprint": fp}


def js(skeleton):
    return {"kind": "json", "skeleton": skeleton}


# ── merging ──────────────────────────────────────────────────────────────────


def test_json_required_optional_unions():
    m = shapes.merge(
        [
            rec(js({"a": "int", "b": "str(<=8)", "c": {"array[2]": [{"d": "bool"}, {"d": "null", "e": "float"}]}})),
            rec(js({"a": "float", "c": {"array[0]": []}})),
            rec(js({"a": "int", "b": "str(<=64)"})),
        ]
    )
    s = m["request"]["json"]
    assert s["$schema"] == "https://json-schema.org/draft/2020-12/schema" and s["type"] == "object"
    assert s["required"] == ["a"]
    a, b, c = (s["properties"][k] for k in "abc")
    assert a["type"] == ["integer", "number"] and a["x-types"] == {"integer": 2, "number": 1}
    assert a["x-presence"] == {"seen": 3, "of": 3}
    assert b["type"] == "string" and b["x-presence"] == {"seen": 2, "of": 3} and b["x-length"] == {"<=8": 1, "<=64": 1}
    assert c["type"] == "array" and c["x-presence"] == {"seen": 2, "of": 3}
    item = c["items"]
    assert item["required"] == ["d"] and item["properties"]["d"]["type"] == ["boolean", "null"]
    assert item["properties"]["e"]["x-presence"] == {"seen": 1, "of": 2}
    assert m["request"]["samples"] == 3 and m["request"]["kinds"] == {"json": 3}


def test_sse_a_schema_per_event_type():
    full = corpus_shape("anthropic/claude-code/model-thinking", "response")
    without_ping = {**full, "events": {k: v for k, v in full["events"].items() if k != "ping"}}
    m = shapes.merge([rec(response=full), rec(response=full), rec(response=without_ping)])
    ev = m["response"]["events"]
    assert set(ev) == set(full["events"])
    assert ev["ping"]["samples"] == 2 and ev["message_start"]["samples"] == 3
    delta = ev["content_block_delta"]["schema"]
    # Its variants (thinking, signature, text, ...): "delta" always there, each kind's field sometimes.
    assert "delta" in delta["required"]
    dprops = delta["properties"]["delta"]["properties"]
    assert any(p["x-presence"]["seen"] < p["x-presence"]["of"] for p in dprops.values())


def test_protobuf_field_trees():
    stream = corpus_shape("anthropic/claude-desktop/rpc-timeline-turn", "response")
    m = shapes.merge([rec(response=stream)])
    msgs = m["response"]["messages"]
    assert set(msgs) == {"message", "end"} and m["response"]["framings"] == {"connect": 1}
    tree = msgs["message"]["schema"]
    assert tree["type"] == "message" and "1" in tree["fields"]
    assert msgs["end"]["schema"]["type"] == "object"  # Connect's end-of-stream is JSON
    # A bare message (Connect unary), and a wire-type union.
    send = corpus_shape("anthropic/claude-desktop/rpc-send", "request")
    m = shapes.merge(
        [
            rec(send),
            rec({"kind": "protobuf", "skeleton": {"1": "varint", "9": {"repeated": [{"1": "string(<=8)"}]}}}),
            rec({"kind": "protobuf", "skeleton": {"1": "string(<=64)"}}),
        ]
    )
    p = m["request"]["protobuf"]
    one = p["fields"]["1"]
    assert one["x-presence"] == {"seen": 3, "of": 3} and set(one["wire_types"]) >= {"varint", "string"}
    assert p["fields"]["9"]["repeated"] and p["fields"]["9"]["items"]["fields"]["1"]["wire_types"] == {"string": 1}
    assert "1" in p["required"] and "9" not in p["required"]


def test_websocket_message_types():
    req, resp = (corpus_shape("openai/codex/model-ws", h) for h in ("request", "response"))
    fewer = {**resp, "messages": {k: v for k, v in resp["messages"].items() if k != "response.completed"}}
    m = shapes.merge([rec(request=req, response=resp), rec(request=req, response=fewer)])
    msgs = m["response"]["messages"]
    assert msgs["response.completed"]["samples"] == 1 and msgs["response.completed"]["schema"]["type"] == "object"
    assert msgs["response.created"]["samples"] == 2
    assert m["request"]["messages"]["response.create"]["samples"] == 2
    assert m["response"]["kinds"] == {"ws": 2}


def test_truncation_is_counted():
    cut = corpus_shape("openai/codex/catalog-models-cut", "response")
    assert cut["truncated"] is True
    m = shapes.merge([rec(response=cut), rec(response=js({"models": {"array[0]": []}}))])
    assert m["response"]["truncated"] == 1


def test_never_a_value():
    """The merge reads type names only: whatever a skeleton's leaf says that isn't one is unknown."""
    m = shapes.merge([rec(js({"k": "some-person@example.com"}))])
    assert "some-person" not in json.dumps(m)


# ── the tool ─────────────────────────────────────────────────────────────────


def write_samples(root: pathlib.Path, hour: str, lines: list[dict]) -> None:
    d = root / "pre" / "schema-samples" / f"dt={hour[:10]}" / f"hour={hour[11:]}" / "instance=i"
    d.mkdir(parents=True, exist_ok=True)
    n = len(list(d.iterdir()))
    (d / f"{n}.ndjson.gz").write_bytes(gzip.compress("\n".join(json.dumps(x) for x in lines).encode()))


def test_shape_tool(tmp_path):
    write_samples(
        tmp_path,
        "2026-11-04T09",
        [
            rec(js({"a": "int"}), path="/v1/x/abc/y", shape="s1"),
            rec(js({"a": "int", "b": "bool"}), path="/v1/x/def/y?q=1", shape="s2", status=400),
            rec(js({"z": "int"}), path="/v1/x/abc/other"),
            rec(js({"z": "int"}), path="/v1/x/abc/y", method="GET"),
        ],
    )
    write_samples(tmp_path, "2026-11-04T10", [rec(js({"a": "int"}), path="/v1/x/ghi/y", shape="s1")])
    t = Tools("unused", LocalSource(tmp_path), "pre/")
    for template in ("/v1/x/{id}/y", "/v1/x/*/y", "/v1/x/**"):
        r = t.shape("h.example", "POST", template, "2026-11-04T09", "2026-11-04T10")
        want = 4 if template.endswith("**") else 3
        assert r["samples"] == want, template
    r = t.shape("h.example", "post", "/v1/x/{id}/y", "2026-11-04T09", "2026-11-04T10")
    assert r["samples"] == 3 and r["shapes"] == {"s1": 2, "s2": 1} and r["statuses"] == {"200": 2, "400": 1}
    assert r["request"]["json"]["required"] == ["a"] and r["truncated"] is False and r["notes"] == []
    assert r["window"] == {"since": "2026-11-04T09", "until": "2026-11-04T10"}
    assert r["catalog"] is None  # h.example isn't in the catalog


def test_shape_tool_limits(tmp_path, monkeypatch):
    write_samples(tmp_path, "2026-11-04T09", [rec(js({"a": "int"}))] * 5)
    t = Tools("unused", LocalSource(tmp_path), "pre/")
    monkeypatch.setattr(mcp_server, "SHAPE_SAMPLE_CAP", 3)
    r = t.shape("h.example", "POST", "/p", "2026-11-04T09", "2026-11-04T09")
    assert r["samples"] == 3 and r["truncated"] and "3 samples" in r["notes"][0]
    # A window over 8 days is cut to its last 8, and says so.
    r = t.shape("h.example", "POST", "/p", "2026-10-01T00", "2026-11-04T09")
    assert r["window"]["since"] == "2026-10-27T09" and r["truncated"] and "8 days" in " ".join(r["notes"])
    with pytest.raises(ValueError):
        t.shape("h.example", "POST", "/p", "2026-11-04T10", "2026-11-04T09")
    with pytest.raises(ValueError):
        t.shape("h.example", "POST", "no-slash", "2026-11-04T09", "")


def test_shape_names_the_catalog_entry(tmp_path):
    write_samples(
        tmp_path, "2026-11-04T09", [{**rec(js({"a": "int"}), path="/v1/messages"), "host": "api.anthropic.com"}]
    )
    r = Tools("unused", LocalSource(tmp_path), "pre/").shape(
        "api.anthropic.com", "POST", "/v1/messages", "2026-11-04T09", "2026-11-04T09"
    )
    assert r["catalog"]["id"] == "anthropic.messages" and r["samples"] == 1
