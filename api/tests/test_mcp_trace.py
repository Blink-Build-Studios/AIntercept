"""The MCP server's envoy_log and trace_call (docs/MCP.md; #170 part 2): Envoy's access-log lines from
the object store, and one call across every stage, from Envoy's line to its calls row. Each only reads,
is bounded, and keeps to its allowlists."""

import datetime as dt
import gzip
import json
import pathlib

import psycopg
import pytest

from aintercept_api import mcp_server
from aintercept_api.mcp_server import Tools
from aintercept_api.objects import LocalSource
from tests.test_mcp_runtime import NOW, NS, ns, pg, tools_for, write  # noqa: F401 (fixture)

POD_A = "envoy-7d9f-aaaaa"
POD_B = "envoy-7d9f-bbbbb"
ID_A = "0b7f2c4e-9a51-4d8e-b3c6-2f1e8d9a7c55"
MS = 1_000_000


def log_line(at: dt.datetime, **kw):
    line = {
        "start_time": at.isoformat().replace("+00:00", "Z"),
        "method": "POST",
        "path": "/v1/messages",
        "protocol": "HTTP/2",
        "status": 200,
        "response_flags": "-",
        "bytes_received": 4120,
        "bytes_sent": 80211,
        "duration_ms": 1500,
        "upstream_service_time": "812",
        "x_forwarded_for": "",
        "downstream_remote_address": "192.0.2.10",
        "user_agent": "claude-cli/2.1.3 (external, cli)",
        "x_request_id": "",
        "authority": "api.anthropic.com",
        "upstream_host": "198.51.100.9:443",
        "envoy_id": "",
        "listener": "ingress_https",
        "pod": POD_A,
    }
    line.update(kw)
    return line


def put_log(root: pathlib.Path, prefix: str, pod: str, at: dt.datetime, lines) -> str:
    """One envoy-log object, as the observer names it: <MMSSmmm>-<pod>.ndjson.gz under its hour."""
    key = f"{prefix}envoy-log/{at:%Y-%m-%d/%H}/{at:%M%S}{at.microsecond // 1000:03d}-{pod}.ndjson.gz"
    p = root / key
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_bytes(gzip.compress("".join(json.dumps(x) + "\n" for x in lines).encode()))
    return key


def seed_logs(root: pathlib.Path, prefix: str = "") -> None:
    t = NOW - dt.timedelta(minutes=10)
    put_log(
        root,
        prefix,
        POD_A,
        t,
        [
            log_line(t - dt.timedelta(seconds=40), envoy_id=ID_A),
            log_line(
                t - dt.timedelta(seconds=30),
                authority="chatgpt.com",
                path="/backend-api/codex/responses",
                protocol="HTTP/1.1",
                status=400,
                response_flags="-",
                method="GET",
                envoy_id="1c8a3d5f-0b62-4e9f-a4d7-3a2f9e0b8d66",
            ),
            # A line with a field outside the allowlist, and a query string: neither is returned.
            log_line(
                t - dt.timedelta(seconds=20),
                status=503,
                response_flags="UC,URX",
                path="/v1/messages?key=sk-not-a-real-key",
                authorization="Bearer sk-ant-not-real",
            ),
        ],
    )
    t2 = NOW - dt.timedelta(minutes=3)
    put_log(root, prefix, POD_B, t2, [log_line(t2 - dt.timedelta(seconds=5), pod=POD_B, status=304, bytes_sent=0)])
    old = NOW - dt.timedelta(hours=2)
    put_log(root, prefix, POD_A, old, [log_line(old - dt.timedelta(seconds=5), path="/old")])


def logs(tmp_path, **kw):
    return Tools("", LocalSource(tmp_path), "", clock=lambda: NOW).envoy_log(**kw)  # no Postgres: no call lookup


# ── envoy_log ─────────────────────────────────────────────────────────────────


def test_envoy_log_reads_the_window_newest_first(tmp_path):
    seed_logs(tmp_path)
    got = logs(tmp_path, since="2026-11-04T11:30")
    assert [x["status"] for x in got["lines"]] == [304, 503, 400, 200]  # newest first; the 2-hour-old one out
    assert got["truncated"] is False and got["objects_read"] == 2
    first = got["lines"][-1]
    assert first["envoy_id"] == ID_A and first["pod"] == POD_A and first["listener"] == "ingress_https"
    # The allowlist: the access log's fields, plus the call when one is found.
    assert set(first) <= set(mcp_server.ENVOY_LOG_FIELDS) | {"call_id"}
    leaked = json.dumps(got)
    assert "authorization" not in leaked and "sk-ant-not-real" not in leaked and "sk-not-a-real-key" not in leaked
    assert got["lines"][1]["path"] == "/v1/messages"  # the query string cut, whatever the object held


def test_envoy_log_defaults_to_the_last_15_minutes(tmp_path):
    seed_logs(tmp_path)
    got = logs(tmp_path)
    assert got["window"]["since"] == "2026-11-04T11:45:00+00:00" and len(got["lines"]) == 4


@pytest.mark.parametrize(
    ("kw", "statuses"),
    [
        ({"host": "ChatGPT.com"}, [400]),
        ({"path_prefix": "/backend-api/"}, [400]),
        ({"status": "4xx"}, [400]),
        ({"status": "304,503"}, [304, 503]),
        ({"response_flags": "UC"}, [503]),
        ({"response_flags": "any"}, [503]),
        ({"protocol": "http/1.1"}, [400]),
        ({"pod": POD_B}, [304]),
        ({"listener": "ingress_override"}, []),
    ],
)
def test_envoy_log_filters(tmp_path, kw, statuses):
    seed_logs(tmp_path)
    assert [x["status"] for x in logs(tmp_path, since="2026-11-04T11:30", **kw)["lines"]] == statuses


def test_envoy_log_caps_lines(tmp_path):
    seed_logs(tmp_path)
    got = logs(tmp_path, since="2026-11-04T11:30", limit=2)
    assert len(got["lines"]) == 2 and got["truncated"] is True


def test_envoy_log_caps_objects_and_bytes(tmp_path, monkeypatch):
    seed_logs(tmp_path)
    monkeypatch.setattr(mcp_server, "LOG_OBJECTS", 1)
    got = logs(tmp_path, since="2026-11-04T11:30")
    assert got["objects_read"] == 1 and got["truncated"] is True and any("objects" in n for n in got["notes"])
    monkeypatch.setattr(mcp_server, "LOG_OBJECTS", 100)
    monkeypatch.setattr(mcp_server, "LOG_BYTES", 10)
    got = logs(tmp_path, since="2026-11-04T11:30")
    assert got["truncated"] is True and any("bytes" in n for n in got["notes"])


def test_envoy_log_with_none_says_so(tmp_path):
    got = logs(tmp_path)
    assert got["lines"] == [] and any("envoy-log/" in n for n in got["notes"])


@pytest.mark.parametrize(
    "kw",
    [
        {"since": "2026-11-04T00:00", "until": "2026-11-04T12:00"},  # over 6 hours
        {"since": "2026-11-04T11:00", "until": "2026-11-04T10:00"},  # until before since
        {"status": "2xy"},
        {"since": "soon"},
    ],
)
def test_envoy_log_checks_its_arguments(tmp_path, kw):
    with pytest.raises(ValueError):
        logs(tmp_path, **kw)


def test_envoy_log_names_each_lines_call(pg, tmp_path):  # noqa: F811
    seed_logs(tmp_path)
    write(
        pg,
        """INSERT INTO calls (call_id, correlation_id, kind, stream, synthetic, host, start_ns, envoy_id)
           VALUES ('c-a', 'c-a', 'model', true, false, 'api.anthropic.com', %s, %s)""",
        params=(ns(NOW - dt.timedelta(minutes=10, seconds=40)), ID_A),
    )
    got = tools_for(pg, tmp_path).envoy_log(since="2026-11-04T11:30")
    by_id = {x["envoy_id"]: x.get("call_id") for x in got["lines"]}
    assert by_id[ID_A] == "c-a" and by_id[""] is None  # a line with no recorded call says so


# ── trace_call ────────────────────────────────────────────────────────────────

CORR = f"{POD_A}-42-a1b2c3d4e5f6"
START = NOW - dt.timedelta(minutes=10, seconds=41)
TRAIL = "H@0 B2/4120!@12-40 h200@812 b57/80211!@815-5200 C@5210"


def record(kind, trail, **call):
    c = {
        "CallID": CORR,
        "CorrelationID": CORR,
        "StartNS": ns(START),
        "Host": "api.anthropic.com",
        "Method": "POST",
        "Path": "/v1/messages",
        "Status": 200 if kind == "call_end" else 0,
        "EnvoyID": ID_A,
        "Trail": trail,
        "DetailJSON": '{"said":"secret words"}',
        "ClientJSON": '{"x-claude-code-session-id":"s"}',
        "KeyHash": "kh-not-shown",
        "IP": "203.0.113.7",
    }
    c.update(call)
    return {
        "record": {"Version": 1, "RecordID": f"inc-{kind}", "Kind": kind, "Instance": POD_A, "CallID": CORR, "Call": c}
    }


def member(lines) -> bytes:
    return gzip.compress("".join(json.dumps(x) + "\n" for x in lines).encode())


def seed_raw(root: pathlib.Path) -> tuple[str, int, int]:
    """The pod's raw files: the call's start in a loose member of the file open at its start, its end
    with its rows in a member of the next file."""
    d = root / "raw" / "2026-11-04" / "11" / POD_A
    d.mkdir(parents=True, exist_ok=True)
    first = member([{"record": {"Kind": "account", "CallID": ""}}]) + member(
        [record("call_start", "H@0 B2/4120!@12-40")]
    )
    (d / f"{ns(START) - 5 * NS:019d}-000001.ndjson.gz").write_bytes(first)
    rows = [
        {"correlation_id": CORR, "phase": "request_headers", "headers": {"authorization": "[REDACTED]"}},
        {"correlation_id": CORR, "phase": "complete", "body_b64": "c2VjcmV0"},
    ]
    end_member = member([record("call_end", TRAIL, EndNS=ns(START) + 5210 * MS), *rows])
    head = member([{"record": {"Kind": "account", "CallID": ""}}])
    key = f"raw/2026-11-04/11/{POD_A}/{ns(START) + 20 * NS:019d}-000002.ndjson.gz"
    (root / key).write_bytes(head + end_member)
    # A later file the search must not need.
    (d / f"{ns(START) + 600 * NS:019d}-000003.ndjson.gz").write_bytes(member([{"record": {"Kind": "account"}}]))
    return key, len(head), len(end_member)


def seed_call(pg, *, end=True, swept=False, raw=None, trail=TRAIL, envoy_id=ID_A, transport=None):  # noqa: F811
    key, off, length = raw or (None, None, None)
    write(
        pg,
        """INSERT INTO calls (call_id, correlation_id, kind, stream, synthetic, host, method, path, status, start_ns,
               response_start_ns, end_ns, swept, raw_key, raw_offset, raw_len, envoy_id, trail, transport,
               key_hash, ip)
           VALUES (%s, %s, 'model', true, false, 'api.anthropic.com', 'POST', '/v1/messages', %s, %s, %s, %s, %s,
               %s, %s, %s, %s, %s, %s, 'kh-not-shown', '203.0.113.7')""",
        params=(
            CORR,
            CORR,
            200 if end else None,
            ns(START),
            ns(START) + 812 * MS if end else None,
            ns(START) + 5210 * MS if end else None,
            swept,
            key,
            off,
            length,
            envoy_id,
            trail if end else "H@0 B2/4120!@12-40",
            transport,
        ),
    )


def test_trace_call_of_an_ended_call(pg, tmp_path):  # noqa: F811
    seed_logs(tmp_path)
    raw = seed_raw(tmp_path)
    seed_call(pg, raw=raw)
    got = tools_for(pg, tmp_path).trace_call(call_id=CORR)
    assert got["state"] == "ended" and got["pod"] == POD_A
    assert got["call"]["envoy_id"] == ID_A and got["call"]["status"] == 200
    assert "key_hash" not in got["call"] and "ip" not in got["call"]
    # The trail, as stored and decoded.
    assert got["trail"]["raw"] == TRAIL
    phases = got["trail"]["phases"]
    assert phases[0] == {"phase": "request_headers", "at_ms": 0, "end_of_stream": False}
    assert phases[1] == {
        "phase": "request_body",
        "chunks": 2,
        "bytes": 4120,
        "at_ms": 12,
        "last_ms": 40,
        "end_of_stream": True,
    }
    assert phases[2] == {"phase": "response_headers", "status": 200, "at_ms": 812, "end_of_stream": False}
    assert phases[-1] == {"phase": "complete", "at_ms": 5210}
    # Its raw file, its member's records (allowlisted) and rows (counted by phase, never shown).
    assert got["raw"]["member"] == {"key": raw[0], "offset": raw[1], "length": raw[2]}
    end = got["records"]["call_end"]
    assert end["Kind"] == "call_end" and end["Call"]["Trail"] == TRAIL and end["Call"]["EnvoyID"] == ID_A
    assert got["raw"]["rows_by_phase"] == {"request_headers": 1, "complete": 1}
    start = got["records"]["call_start"]
    assert start["Kind"] == "call_start" and start["Call"]["Trail"] == "H@0 B2/4120!@12-40"
    assert got["raw"]["call_start"]["key"].endswith("-000001.ndjson.gz") and got["raw"]["call_start"]["offset"] > 0
    # Envoy's line for it.
    assert [x["envoy_id"] for x in got["envoy"]["lines"]] == [ID_A]
    leaked = json.dumps(got)
    for secret in ("secret words", "kh-not-shown", "c2VjcmV0", "[REDACTED]", "x-claude-code-session-id", "203.0.113.7"):
        assert secret not in leaked, secret


def test_trace_call_of_an_open_call(pg, tmp_path):  # noqa: F811
    """No end, so no member: the pod from its correlation id, its start found in that pod's files,
    and Envoy's line (the bodiless-response bug: Envoy served it, the observer never ended it)."""
    seed_logs(tmp_path)
    seed_raw(tmp_path)
    seed_call(pg, end=False)
    got = tools_for(pg, tmp_path).trace_call(correlation_id=CORR)
    assert got["state"] == "open" and got["stale"] is False and got["pod"] == POD_A
    assert got["raw"]["member"] is None and got["records"]["call_end"] is None
    assert got["records"]["call_start"]["Kind"] == "call_start"
    assert [p["phase"] for p in got["trail"]["phases"]] == ["request_headers", "request_body"]
    assert got["envoy"]["lines"][0]["status"] == 200


def test_trace_call_of_a_swept_call(pg, tmp_path):  # noqa: F811
    seed_call(pg, swept=True)
    got = tools_for(pg, tmp_path).trace_call(call_id=CORR)
    assert got["state"] == "swept"


def test_trace_call_without_an_envoy_id_says_so(pg, tmp_path):  # noqa: F811
    seed_call(pg, envoy_id=None)
    got = tools_for(pg, tmp_path).trace_call(call_id=CORR)
    assert got["envoy"]["lines"] == [] and any("envoy_id" in n for n in got["notes"])


def test_trace_call_of_a_websocket_lists_its_turns(pg, tmp_path):  # noqa: F811
    seed_call(pg, transport="websocket")
    for turn in (1, 2):
        write(
            pg,
            """INSERT INTO calls (call_id, correlation_id, kind, stream, synthetic, host, start_ns, ws_turn, transport)
               VALUES (%s, %s, 'model', true, false, 'chatgpt.com', %s, %s, 'websocket')""",
            params=(f"{CORR}#{turn}", CORR, ns(START) + turn * NS, turn),
        )
    got = tools_for(pg, tmp_path).trace_call(correlation_id=CORR)
    assert [t["call_id"] for t in got["turns"]] == [f"{CORR}#1", f"{CORR}#2"]


@pytest.mark.parametrize("kw", [{}, {"call_id": "a", "correlation_id": "b"}, {"call_id": "no-such-call"}])
def test_trace_call_checks_its_arguments(pg, tmp_path, kw):  # noqa: F811
    with pytest.raises(ValueError):
        tools_for(pg, tmp_path).trace_call(**kw)


def test_trace_call_reads_are_bounded(pg, tmp_path, monkeypatch):  # noqa: F811
    """The start's search reads at most START_FILES files; Envoy's lines, LOG_OBJECTS objects."""
    seed_logs(tmp_path)
    seed_raw(tmp_path)
    seed_call(pg, end=False)
    monkeypatch.setattr(mcp_server, "START_FILES", 0)
    monkeypatch.setattr(mcp_server, "LOG_OBJECTS", 0)
    got = tools_for(pg, tmp_path).trace_call(call_id=CORR)
    assert got["records"]["call_start"] is None and got["envoy"]["lines"] == []
    assert any("call_start" in n for n in got["notes"]) and got["envoy"]["truncated"] is True


@pytest.mark.parametrize(
    ("token", "want"),
    [
        ("H!@0", {"phase": "request_headers", "at_ms": 0, "end_of_stream": True}),
        ("h304!@30", {"phase": "response_headers", "status": 304, "at_ms": 30, "end_of_stream": True}),
        ("b1/90@5", {"phase": "response_body", "chunks": 1, "bytes": 90, "at_ms": 5, "end_of_stream": False}),
        ("T3@1-9", {"phase": "websocket_turns", "turns": 3, "at_ms": 1, "last_ms": 9}),
        ("D@3000", {"phase": "disconnect", "at_ms": 3000}),
        ("D:client_reset@40", {"phase": "disconnect", "end": "client_reset", "at_ms": 40}),
        ("C:timeout@30001", {"phase": "complete", "end": "timeout", "at_ms": 30001}),
        ("W@7", {"phase": "websocket_closed", "at_ms": 7}),
        ("+4", {"more": 4}),
        ("?x", {"unparsed": "?x"}),
    ],
)
def test_trail_tokens(token, want):
    assert mcp_server.decode_trail(token) == [want]


def test_trace_reads_are_bounded(pg):  # noqa: F811
    """envoy_log's call lookup reads a start_ns range through an index, never the whole of calls."""
    with psycopg.connect(pg.dsn) as conn:
        conn.execute("SET enable_seqscan = off")
        plan = "\n".join(
            r[0]
            for r in conn.execute(
                "EXPLAIN " + mcp_server.NAME_CALLS, {"ids": [ID_A], "lo": ns(NOW) - 3600 * NS, "hi": ns(NOW)}
            )
        )
        assert "Seq Scan on calls" not in plan, plan
