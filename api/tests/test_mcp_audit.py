"""The MCP audit trail (#142, docs/MCP.md "Audit"): one record per tool call, success or failure, in the
object store under audit/mcp/ (through a local spool, flushed at shutdown) and on stdout; never result
data; Postgres' application_name names the call; and no MCP tool can read the trail."""

import asyncio
import base64
import datetime as dt
import gzip
import json
import logging
import pathlib
import shutil
import threading

import psycopg
import pytest
from fastapi.testclient import TestClient

from aintercept_api import audit, mcp_server
from aintercept_api.auth import AuthConfig, Verifier
from aintercept_api.mcp_server import Tools
from aintercept_api.objects import LocalSource, S3Source
from aintercept_api.pgstore import PgStore
from tests.builders import ClaudeCode
from tests.conftest import FROZEN_QUERY_ID, PgDataset, pg_admin
from tests.test_mcp import DEV, FakeS3, call, fake_s3, mcp_app, wait_for  # noqa: F401 (fixture)
from tests.test_ui_and_auth import AUDIENCE, HEADER, ISSUER, FakeJWKS, keys, token  # noqa: F401 (fixture)

S1 = "11111111-1111-4111-8111-111111111111"
AUTH = {"Authorization": "Bearer " + DEV}
FIELDS = {
    "at",
    "duration_ms",
    "identity",
    "identity_claims",
    "session",
    "client",
    "tool",
    "arguments",
    "arguments_truncated",
    "outcome",
    "result_size",
    "objects_read",
    "objects_read_count",
}
SENTINEL = "SENTINEL_7F3A"  # in rows, raw records, bodies and samples; never in a record


@pytest.fixture
def pg(dataset):
    cc = ClaudeCode(dataset, S1)
    cc.call("2026-11-04T09:01:00")
    root = dataset.write()
    root.mkdir(parents=True, exist_ok=True)
    p = PgDataset(pg_admin(), root)
    yield p
    p.close()


@pytest.fixture
def root(pg, tmp_path):
    """The object store these tests write to: a copy of the dataset's raw files (pg.raw is shared)."""
    return pathlib.Path(shutil.copytree(pg.raw, tmp_path / "store"))


def store_on(pg, root):
    return PgStore(pg.dsn, source=LocalSource(root))


AUDITED = {"AINTERCEPT_MCP_ENABLED": "true", "AINTERCEPT_MCP_DEV_TOKEN": DEV, "AINTERCEPT_MCP_AUDIT_ENABLED": "true"}


@pytest.fixture
def run(pg, root, tmp_path):
    """Runs tool calls over /mcp (a dev token) and returns what each answered; trail() is the records the
    object store got (the app's shutdown flushes the spool)."""
    stores = []

    def go(calls, env=None, store=None):
        store = store or store_on(pg, root)
        stores.append(store)
        e = AUDITED | {"AINTERCEPT_MCP_AUDIT_SPOOL": str(tmp_path / "spool")} | (env or {})
        app = mcp_app(store, e)
        out = []
        with TestClient(app) as c:
            for name, args in calls:
                r = call(c, AUTH, "tools/call", {"name": name, "arguments": args})
                out.append(r.json().get("result") or r.json())
        return out, app

    yield go
    for s in stores:
        s.close()


def trail(root):
    """Every record under audit/mcp/, in order."""
    out = []
    for f in sorted((root / "audit" / "mcp").rglob("*.ndjson.gz")):
        out += [json.loads(line) for line in gzip.decompress(f.read_bytes()).decode().splitlines()]
    return out


def stdout_lines(caplog):
    return [getattr(r, "fields", {}) for r in caplog.records if r.getMessage() == "mcp tool call"]


def raw_key(pg):
    return Tools(pg.dsn, LocalSource(pg.raw), "").sql("SELECT raw_key FROM calls WHERE raw_key IS NOT NULL LIMIT 1")[
        "rows"
    ][0][0]


def test_every_tool_call_is_one_record(pg, root, run, monkeypatch, caplog):
    """Each tool, and the failures the issue names: a refused write, a timeout, a refused key, a refused
    window, an unknown tool and arguments that don't validate. One record each, with every field."""
    monkeypatch.setattr(mcp_server, "STATEMENT_TIMEOUT_MS", 300)
    key = raw_key(pg)
    calls = [
        ("sql", {"query": "SELECT 41 + 1"}),
        ("schema", {}),
        ("raw_list", {"day": key.split("/")[1]}),
        ("raw_read", {"key": key, "limit": 2}),
        ("schema_samples", {"since": "2026-11-04T09", "until": "2026-11-04T10"}),
        (
            "shape",
            {
                "host": "api.anthropic.com",
                "method": "POST",
                "path_template": "/v1/messages",
                "since": "2026-11-04T09",
                "until": "2026-11-04T10",
            },
        ),
        ("catalog", {}),
        ("config", {}),
        ("config_history", {}),
        ("pipeline_status", {}),
        ("open_calls", {"since": "2026-11-04T09:00", "until": "2026-11-04T10:00"}),
        ("observer_stats", {}),
        ("envoy_stats", {}),
        ("workloads", {}),
        ("envoy_log", {"since": "2026-11-04T09:00", "until": "2026-11-04T10:00"}),
        ("trace_call", {"call_id": "no-such-call"}),
        # The failures.
        ("sql", {"query": "DELETE FROM calls"}),
        ("sql", {"query": "SELECT pg_sleep(3)"}),
        ("raw_read", {"key": "schema-samples/x.ndjson.gz"}),
        ("schema_samples", {"since": "2026-11-01T00", "until": "2026-11-10T00"}),
        ("no_such_tool", {}),
        ("sql", {"query": "SELECT 1", "row_cap": "many"}),
    ]
    with caplog.at_level(logging.INFO, logger="aintercept_api"):
        answers, _ = run(calls)
    got = trail(root)
    assert [r["tool"] for r in got] == [name for name, _ in calls]
    assert len(stdout_lines(caplog)) == len(calls)
    for r, (name, args), answer in zip(got, calls, answers, strict=True):
        assert set(r) == FIELDS, name
        assert r["identity"] == "dev-token" and r["session"]["query_id"] == FROZEN_QUERY_ID
        assert r["session"]["request_id"] == 2 and r["client"]["user_agent"] == "testclient"
        assert r["arguments"] == {k: v for k, v in args.items()}, name
        assert dt.datetime.fromisoformat(r["at"]).tzinfo is not None and r["duration_ms"] >= 0
        assert (r["outcome"]["status"] == "ok") is (not answer.get("isError")), (name, r["outcome"], answer)
    outcomes = [r["outcome"] for r in got[-6:]]
    assert outcomes[0] == {"status": "error", "error": "ReadOnlySqlTransaction", "sqlstate": "25006"}
    assert outcomes[1] == {"status": "timeout", "error": "QueryCanceled", "sqlstate": "57014"}
    assert outcomes[2]["status"] == "refused" and "raw file" in outcomes[2]["message"]
    assert outcomes[3]["status"] == "refused" and "at most 8 days" in outcomes[3]["message"]
    assert outcomes[4] == {"status": "error", "error": "ToolError", "message": "Unknown tool: no_such_tool"}
    assert outcomes[5]["status"] == "error" and outcomes[5]["error"] == "ValidationError"
    sizes = {r["tool"]: r["result_size"] for r in got if r["outcome"]["status"] == "ok"}
    assert sizes["sql"]["rows"] == 1 and sizes["sql"]["truncated"] is False and sizes["sql"]["bytes"] > 0
    assert sizes["raw_read"]["records"] == 2 and sizes["raw_read"]["more"] is True
    assert sizes["raw_list"]["files"] >= 1 and sizes["schema_samples"]["files_read"] == 0
    read = next(r for r in got if r["tool"] == "raw_read")
    assert read["objects_read"] == [key] and read["objects_read_count"] == 1


def test_the_identity_is_the_verified_assertion(pg, root, keys, tmp_path):  # noqa: F811
    cfg = AuthConfig(header=HEADER, jwks_url="https://unused.example/certs", audience=AUDIENCE, issuer=ISSUER)
    store = store_on(pg, root)
    env = {"AINTERCEPT_MCP_AUDIT_ENABLED": "true", "AINTERCEPT_MCP_ENABLED": "1"}
    env["AINTERCEPT_MCP_AUDIT_SPOOL"] = str(tmp_path / "spool")
    try:
        with TestClient(mcp_app(store, env, auth=Verifier(cfg, jwks=FakeJWKS(keys[0])))) as c:
            tok = token(keys[0], identity_nonce="n-1")
            out = call(c, {HEADER: tok, "User-Agent": "claude-code/9"}, "tools/call", {"name": "catalog"})
            assert not out.json()["result"].get("isError")
    finally:
        store.close()
    (r,) = trail(root)
    assert r["identity"] == "ana@example.com" and r["client"]["user_agent"] == "claude-code/9"
    assert r["identity_claims"] == {"iss": ISSUER, "aud": AUDIENCE, "sub": "u1", "identity_nonce": "n-1"}


def test_the_sql_statement_is_capped(pg, root, run):
    query = "SELECT 1 -- " + "x" * (audit.ARG_BYTES * 2)
    run([("sql", {"query": query}), ("sql", {"query": "SELECT 2"})])
    long, short = trail(root)
    assert long["arguments"]["query"] == query[: audit.ARG_BYTES] and long["arguments_truncated"] == ["query"]
    assert short["arguments"]["query"] == "SELECT 2" and short["arguments_truncated"] == []


def test_no_result_data_in_any_record(pg, root, run, caplog):
    """A sentinel in a row, a row's value in an error, a raw record, a recorded body and a schema sample:
    every call returns it, and no record (stored or on stdout) holds it."""
    body = base64.b64encode(f'{{"text":"{SENTINEL}"}}'.encode()).decode()
    rows = [{"correlation_id": "c1", "phase": "response_body_chunk", "body_b64": body, "note": SENTINEL}]
    raw = root / "raw/2026-11-04/09/pod/1-000001.ndjson.gz"
    raw.parent.mkdir(parents=True, exist_ok=True)
    raw.write_bytes(gzip.compress("\n".join(json.dumps(r) for r in rows).encode()))
    sample = {"host": "h", "method": "GET", "path": "/p", "schema_fingerprint": {"skeleton": {SENTINEL: "str"}}}
    samples = root / "schema-samples/dt=2026-11-04/hour=09/instance=i/1.ndjson.gz"
    samples.parent.mkdir(parents=True, exist_ok=True)
    samples.write_bytes(gzip.compress(json.dumps(sample).encode()))
    lower = SENTINEL.lower()  # the query names it in lower case; the result and the error carry it in upper
    calls = [
        ("sql", {"query": f"SELECT upper('{lower}') AS s"}),
        ("sql", {"query": f"SELECT upper('{lower}')::int"}),
        ("raw_read", {"key": "raw/2026-11-04/09/pod/1-000001.ndjson.gz"}),
        ("schema_samples", {"since": "2026-11-04T09", "until": "2026-11-04T09"}),
    ]
    with caplog.at_level(logging.INFO, logger="aintercept_api"):
        answers, _ = run(calls)
    assert all(SENTINEL in json.dumps(a) for a in answers), answers  # each call did return it
    records = trail(root)
    assert len(records) == len(calls)
    for r in [*records, *stdout_lines(caplog)]:
        assert SENTINEL not in json.dumps(r, default=str), r
    assert records[1]["outcome"] == {"status": "error", "error": "InvalidTextRepresentation", "sqlstate": "22P02"}


def test_postgres_names_the_call(pg, root, run):
    """Each Postgres connection of a call is named aintercept-mcp:<query id>, the record's query id."""
    answers, _ = run([("sql", {"query": "SELECT current_setting('application_name')"})])
    assert answers[0]["structuredContent"]["rows"] == [[f"aintercept-mcp:{FROZEN_QUERY_ID}"]]
    assert trail(root)[0]["session"]["query_id"] == FROZEN_QUERY_ID


def test_application_name_is_in_pg_stat_activity(pg, root, tmp_path):
    """Visible to Postgres while the statement runs, so its log (log_line_prefix %a) names the call."""
    store = store_on(pg, root)
    env = {
        "AINTERCEPT_MCP_AUDIT_ENABLED": "true",
        "AINTERCEPT_MCP_ENABLED": "1",
        "AINTERCEPT_MCP_DEV_TOKEN": DEV,
        "AINTERCEPT_MCP_AUDIT_SPOOL": str(tmp_path / "spool"),
    }
    name = f"aintercept-mcp:{FROZEN_QUERY_ID}"

    def seen():
        with psycopg.connect(pg.dsn, autocommit=True) as conn:
            q = "SELECT count(*) FROM pg_stat_activity WHERE application_name = %s AND query LIKE '%%pg_sleep%%'"
            return conn.execute(q, (name,)).fetchall()[0][0] == 1

    try:
        with TestClient(mcp_app(store, env)) as c:
            slow = threading.Thread(
                target=call,
                args=(c, AUTH, "tools/call", {"name": "sql", "arguments": {"query": "SELECT pg_sleep(1.5)"}}),
            )
            slow.start()
            assert wait_for(seen)
            slow.join()
    finally:
        store.close()


def test_a_sink_failure_doesnt_fail_the_call(pg, root, run, tmp_path, caplog):
    """The store refusing the trail: the call succeeds, the failure is counted and alarmed, and the
    record waits in the spool. A spool that can't be written: the same, and the record is lost."""
    store = store_on(pg, root)

    def refuse(key, data):
        raise OSError("AccessDenied")

    store.source.put = refuse
    with caplog.at_level(logging.INFO, logger="aintercept_api"):
        answers, app = run([("sql", {"query": "SELECT 1"})], store=store)
    assert not answers[0].get("isError")
    sink = app.state.mcp_audit
    assert sink.stats["upload_failures"] >= 1 and sink.stats["records"] == 1
    assert len(sink.pending()) == 1 and trail(root) == []
    assert any("ALARM mcp audit: the object store refused" in r.getMessage() for r in caplog.records)


def broken_spool(app):
    """Replaces the spool directory with a file: nothing can be spooled."""
    app.state.mcp_audit.flush()  # no file open: the next record needs a new one
    spool = app.state.mcp_audit.spool
    shutil.rmtree(spool)
    spool.write_text("not a directory")


def test_a_spool_failure_is_counted_and_fails_open_by_default(pg, root, tmp_path, caplog):
    store = store_on(pg, root)
    env = AUDITED | {"AINTERCEPT_MCP_AUDIT_SPOOL": str(tmp_path / "spool")}
    try:
        app = mcp_app(store, env)
        with caplog.at_level(logging.INFO, logger="aintercept_api"), TestClient(app) as c:
            broken_spool(app)
            out = call(c, AUTH, "tools/call", {"name": "sql", "arguments": {"query": "SELECT 1"}}).json()["result"]
            assert not out.get("isError") and out["structuredContent"]["rows"] == [[1]]
        assert app.state.mcp_audit.stats["spool_failures"] == 1
        alarm = "ALARM mcp audit: a tool call's record couldn't be spooled"
        assert any(alarm in r.getMessage() for r in caplog.records)
        assert stdout_lines(caplog)[0]["spooled"] is False  # the stdout line still went out
    finally:
        store.close()


def test_fail_closed_errors_the_call(pg, root, tmp_path):
    store = store_on(pg, root)
    env = {
        "AINTERCEPT_MCP_AUDIT_ENABLED": "true",
        "AINTERCEPT_MCP_ENABLED": "1",
        "AINTERCEPT_MCP_DEV_TOKEN": DEV,
        "AINTERCEPT_MCP_AUDIT_SPOOL": str(tmp_path / "spool"),
        "AINTERCEPT_MCP_AUDIT_FAIL_CLOSED": "true",
    }
    try:
        app = mcp_app(store, env)
        with TestClient(app) as c:
            ok = call(c, AUTH, "tools/call", {"name": "sql", "arguments": {"query": "SELECT 1"}}).json()["result"]
            assert not ok.get("isError")
            broken_spool(app)
            out = call(c, AUTH, "tools/call", {"name": "sql", "arguments": {"query": "SELECT 1"}}).json()["result"]
            assert out["isError"] is True and "audit record couldn't be written" in out["content"][0]["text"]
            assert "structuredContent" not in out or not out["structuredContent"]  # no result without a record
    finally:
        store.close()


def test_the_trail_isnt_readable_through_mcp(pg, root, run):
    """No tool reads, lists or sizes audit/: raw_read refuses its keys however they're spelled, and the
    tools' view of the store never lists them."""
    run([("catalog", {})])
    (stored,) = [f.relative_to(root).as_posix() for f in (root / "audit").rglob("*.ndjson.gz")]
    t = Tools(pg.dsn, LocalSource(root), "")
    src = t.source
    assert src is not None
    for key in (stored, "raw/../" + stored, "raw/2026-11-04/../../" + stored, "raw//../" + stored):
        with pytest.raises(mcp_server.Refused):
            t.raw_read(key)
    for key in (stored, "raw/../" + stored, "/" + stored, "x/../" + stored):
        for read in (src.get, src.size, lambda k: src.get_range(k, 0, 1)):
            with pytest.raises(mcp_server.Refused, match="audit trail"):
                read(key)
    with pytest.raises(mcp_server.Refused):
        src.list_keys("audit/")
    assert all(not k.startswith("audit/") for k, _ in src.list_keys("")) and src.list_keys("")
    with pytest.raises(mcp_server.Refused):
        src.put("raw/x", b"")
    listed = run([("raw_list", {"day": raw_key(pg).split("/")[1]})])[0][0]["structuredContent"]["files"]
    assert listed and all(f["key"].startswith("raw/") for f in listed)


def test_auditing_off_needs_an_acknowledgement(pg, root, run, caplog):
    with pytest.raises(ValueError, match="AINTERCEPT_MCP_AUDIT_ACKNOWLEDGE_NO_AUDIT"):
        run([], env={"AINTERCEPT_MCP_AUDIT_ENABLED": "false"})
    with caplog.at_level(logging.INFO, logger="aintercept_api"):
        answers, app = run(
            [("sql", {"query": "SELECT 1"})],
            env={"AINTERCEPT_MCP_AUDIT_ENABLED": "false", "AINTERCEPT_MCP_AUDIT_ACKNOWLEDGE_NO_AUDIT": "true"},
        )
    assert not answers[0].get("isError") and app.state.mcp_audit is None
    assert not (root / "audit").exists() and stdout_lines(caplog) == []
    assert any("NOT audited" in r.getMessage() and r.levelno == logging.WARNING for r in caplog.records)


def test_the_trail_needs_an_object_store(pg, root, run):
    store = store_on(pg, root)
    store.source = None
    with pytest.raises(ValueError, match="audit trail goes to the object store"):
        run([], store=store)


# ── the sink ──────────────────────────────────────────────────────────────────

T0 = int(dt.datetime(2026, 11, 4, 9, 30, tzinfo=dt.UTC).timestamp()) * 10**9


def test_the_sink_batches_to_s3_and_spools_while_it_fails(fake_s3, monkeypatch, tmp_path):  # noqa: F811
    """Records go up as one object per flush, under <prefix>audit/mcp/<date>/<hour>/<pod>-<seq>.ndjson.gz;
    while the store refuses them they wait in the spool, and go up once it takes them."""
    monkeypatch.setattr(FakeS3, "objects", {})
    s3 = S3Source("bkt", "us-east-1", endpoint=fake_s3, access_key="ak", secret_key="sk")  # noqa: S106 (fake)
    sink = audit.AuditSink(s3, "p/", tmp_path / "spool", pod="api-7f9c/0", clock=lambda: T0)
    assert sink.write({"tool": "sql", "n": 1}) and sink.write({"tool": "schema", "n": 2})
    assert sink.flush()
    (key,) = FakeS3.objects
    assert key == f"p/audit/mcp/2026-11-04/09/api-7f9c_0-{T0}-000001.ndjson.gz"
    assert [json.loads(x)["n"] for x in gzip.decompress(FakeS3.objects[key]).splitlines()] == [1, 2]
    assert [h[":method"] for h in FakeS3.seen] == ["PUT"]

    monkeypatch.setattr(FakeS3, "put_status", 403)
    sink.write({"tool": "sql", "n": 3})
    assert sink.flush() is False and len(sink.pending()) == 1 and sink.stats["upload_failures"] == 1
    sink.write({"tool": "sql", "n": 4})
    assert sink.flush() is False and len(sink.pending()) == 2
    monkeypatch.setattr(FakeS3, "put_status", 200)
    assert sink.flush() and sink.pending() == [] and len(FakeS3.objects) == 3
    assert sink.stats == {"records": 4, "spool_failures": 0, "objects": 3, "upload_failures": 2}


def test_the_sink_flushes_on_close_and_takes_up_a_previous_containers_spool(tmp_path):
    store = LocalSource(tmp_path / "store")
    spool = tmp_path / "spool"
    spool.mkdir()
    (spool / f"{T0:019d}-000009.ndjson.part").write_text('{"tool":"left"}\n')  # a container that died writing
    sink = audit.AuditSink(store, "", spool, pod="api-0", flush_seconds=3600, clock=lambda: T0 + 1)
    sink.start()
    sink.write({"tool": "new"})
    sink.close()
    assert [r["tool"] for r in trail(tmp_path / "store")] == ["left", "new"]
    assert list(spool.iterdir()) == []


def test_the_sink_seals_a_big_batch(tmp_path, monkeypatch):
    monkeypatch.setattr(audit, "SEAL_BYTES", 100)
    sink = audit.AuditSink(LocalSource(tmp_path / "store"), "", tmp_path / "spool", pod="api-0")
    for i in range(3):
        sink.write({"tool": "sql", "pad": "x" * 80, "i": i})
    assert len(sink.pending()) == 3


@pytest.mark.parametrize(
    ("error", "want"),
    [
        (None, {"status": "ok"}),
        (asyncio.CancelledError(), {"status": "cancelled", "error": "CancelledError"}),
        (RuntimeError(f"a value: {SENTINEL}"), {"status": "error", "error": "RuntimeError"}),
        (mcp_server.Busy("busy: retry"), {"status": "refused", "error": "Busy", "message": "busy: retry"}),
    ],
)
def test_outcomes(error, want):
    assert mcp_server._outcome(error) == want


def test_arguments_are_kept_as_given_and_bounded():
    args, cut = audit.arguments({"a": 1, "b": None, "c": {"x": [1]}, "d": "y" * (audit.ARG_BYTES + 1)})
    assert args == {"a": 1, "b": None, "c": '{"x": [1]}', "d": "y" * audit.ARG_BYTES} and cut == ["d"]
    many, cut = audit.arguments({f"k{i}": i for i in range(audit.ARG_KEYS + 3)})
    assert len(many) == audit.ARG_KEYS and cut == ["(+3 arguments)"]


def test_the_uploads_go_on_after_a_failed_pass(tmp_path, monkeypatch, caplog):
    """A pass that fails unexpectedly is alarmed, and the next one runs."""
    sink = audit.AuditSink(LocalSource(tmp_path / "store"), "", tmp_path / "spool", pod="api-0", flush_seconds=0.01)
    passes = []
    real = sink.flush

    def flaky():
        passes.append(1)
        if len(passes) == 1:
            raise PermissionError("spool")
        return real()

    monkeypatch.setattr(sink, "flush", flaky)
    with caplog.at_level(logging.INFO, logger="aintercept_api"):
        sink.start()
        assert wait_for(lambda: len(passes) >= 3)
        sink.close()
    assert sink.stats["upload_failures"] == 1
    assert any("ALARM mcp audit: an upload pass failed" in r.getMessage() for r in caplog.records)
