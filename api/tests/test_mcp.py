"""The MCP server (aintercept_api.mcp_server, docs/MCP.md): its read-only tools over a dataset in
Postgres and its raw files, and /mcp itself: off by default, behind the identity check (or a
development token), never both or neither."""

import base64
import gzip
import http.server
import json
import pathlib
import re
import threading
import urllib.parse

import botocore.exceptions
import psycopg
import pytest
from fastapi.testclient import TestClient

from aintercept_api import mcp_server
from aintercept_api.app import create_app
from aintercept_api.auth import AuthConfig, Verifier
from aintercept_api.mcp_server import Tools
from aintercept_api.objects import LocalSource, S3Source
from tests.builders import ClaudeCode
from tests.conftest import FROZEN_NOW, FROZEN_QUERY_ID, PgDataset, pg_admin
from tests.test_ui_and_auth import AUDIENCE, HEADER, ISSUER, FakeJWKS, keys, token  # noqa: F401 (fixture)

S1 = "11111111-1111-4111-8111-111111111111"
DEV = "d" * 40


@pytest.fixture
def pg(dataset):
    cc = ClaudeCode(dataset, S1)
    cc.call("2026-11-04T09:01:00")
    cc.call("2026-11-04T09:02:00")
    root = dataset.write()
    root.mkdir(parents=True, exist_ok=True)
    p = PgDataset(pg_admin(), root)
    yield p
    p.close()


@pytest.fixture
def tools(pg):
    return Tools(pg.dsn, LocalSource(pg.raw), "")


# ── sql, schema ───────────────────────────────────────────────────────────────


def test_sql_reads(tools):
    r = tools.sql("SELECT count(*) AS n, min(host) AS host FROM calls WHERE host LIKE '%anthropic%'")
    assert r["columns"] == ["n", "host"] and r["rows"][0][0] >= 2 and r["rows"][0][1] == "api.anthropic.com"
    assert r["truncated"] is False


def test_sql_caps_rows(tools):
    r = tools.sql("SELECT g FROM generate_series(1, 1000) g")
    assert len(r["rows"]) == mcp_server.ROW_CAP and r["truncated"] and "truncated" in r["note"]
    assert len(tools.sql("SELECT g FROM generate_series(1, 1000) g", row_cap=7)["rows"]) == 7
    assert len(tools.sql("SELECT g FROM generate_series(1, 1000) g", row_cap=10**9)["rows"]) == mcp_server.ROW_CAP


@pytest.mark.parametrize(
    "query",
    [
        "INSERT INTO ingest_pods (incarnation) VALUES ('mcp')",
        "UPDATE calls SET status = 0",
        "DELETE FROM calls",
        "CREATE TABLE mcp_was_here (x int)",
        "DROP TABLE calls",
        "SELECT 1; DELETE FROM calls",  # more than one statement
        "COMMIT",
    ],
)
def test_sql_never_writes(tools, pg, query):
    before = tools.sql("SELECT count(*) FROM calls")["rows"][0][0]
    with pytest.raises(psycopg.Error):
        r = tools.sql(query)
        if query == "COMMIT":  # ends nothing: the next statement is still refused a write
            assert r["rows"] == []
            tools.sql("DELETE FROM calls")
    assert tools.sql("SELECT count(*) FROM calls")["rows"][0][0] == before
    assert tools.sql("SELECT to_regclass('mcp_was_here')")["rows"][0][0] is None


def test_sql_times_out(tools, monkeypatch):
    monkeypatch.setattr(mcp_server, "STATEMENT_TIMEOUT_MS", 200)
    with pytest.raises(psycopg.errors.QueryCanceled):
        tools.sql("SELECT pg_sleep(5)")


def test_sql_values_are_json(tools):
    r = tools.sql("SELECT now() AS t, '{\"a\":1}'::jsonb AS j, '\\x0102'::bytea AS b, 1.5::numeric AS n")
    json.dumps(r)  # serializable
    t, j, b, n = r["rows"][0]
    assert isinstance(t, str) and j == {"a": 1} and b == base64.b64encode(b"\x01\x02").decode() and n == "1.5"


def test_schema(tools):
    tables = {t["table"]: t for t in tools.schema()["tables"]}
    cols = {c["name"]: c for c in tables["calls"]["columns"]}
    assert {"call_id", "host", "path", "kind", "raw_key", "raw_offset", "raw_len"} <= cols.keys()
    assert cols["call_id"]["nullable"] is False and cols["call_id"]["type"] == "text"


# The tables an investigation starts from: every column has a comment, since `schema` is how an agent
# on a deployment learns what a column means (docs/PIPELINE.md and the migrations aren't there). It
# holds every table this file's and the skill's queries read (test_the_commented_tables_cover_the_queries).
COMMENTED = {
    "calls",
    "credentials",
    "credential_lookups",
    "accounts",
    "account_devices",
    "sessions",
    "session_accounts",
    "session_credentials",
    "session_edges",
    "account_days",
    "cred_minutes",
    "cred_hours",
    "cred_days",
    "counted_calls",
    "ingest_pods",
    "config_history",
}


def test_schema_comments(tools):
    """Every table has a comment, and every column of the tables an investigation starts from, so a new
    one can't land without saying what it is."""
    tables = {t["table"]: t for t in tools.schema()["tables"]}
    assert COMMENTED <= tables.keys()
    assert [t for t, v in tables.items() if not (v["comment"] or "").strip()] == []
    missing = [
        f"{t}.{c['name']}" for t in sorted(COMMENTED) for c in tables[t]["columns"] if not (c["comment"] or "").strip()
    ]
    assert missing == []


def test_the_commented_tables_cover_the_queries(tools):
    """The schema's tables this file's and the coverage-review skill's queries use are all in COMMENTED."""
    sources = [pathlib.Path(__file__).read_text(), *skill_queries()]
    used = {t for s in sources for t in re.findall(r"\b(?:FROM|JOIN|INTO|UPDATE)\s+([a-z_]+)\b", s)}
    used &= {t["table"] for t in tools.schema()["tables"]}
    assert {"calls", "ingest_pods", "credentials", "counted_calls"} <= used
    assert used <= COMMENTED, used - COMMENTED


def test_schema_says_how_to_window_calls(tools, pg):
    """A time window on calls needs `NOT synthetic` to use an index (#157): the start_ns B-tree indexes are
    partial, and the unconditional one is BRIN, which rows loaded out of order defeat. calls, start_ns and
    synthetic say so, and the index they name exists."""
    calls = next(t for t in tools.schema()["tables"] if t["table"] == "calls")
    cols = {c["name"]: c["comment"] for c in calls["columns"]}
    for said in (calls["comment"], cols["start_ns"], cols["synthetic"]):
        assert "NOT synthetic" in said
    assert "nanoseconds" in cols["start_ns"] and "bigint" in cols["start_ns"]  # a numeric bound uses no index
    defs = [r[0] for r in tools.sql("SELECT indexdef FROM pg_indexes WHERE tablename = 'calls'")["rows"]]
    assert any(d.endswith("btree (start_ns) WHERE (NOT synthetic)") for d in defs), defs


def test_schema_isnt_cut_at_the_row_cap(tools, monkeypatch):
    """schema returns every column however many there are: the sql tool's row cap is for results."""
    monkeypatch.setattr(mcp_server, "ROW_CAP", 10)
    got = sum(len(t["columns"]) for t in tools.schema()["tables"])
    n = tools.sql(
        """SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
           JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
           WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v', 'm')"""
    )["rows"][0][0]
    assert n > 10 and got == n


def test_the_instructions_say_how_to_window_calls():
    """The server's instructions, which a client reads before any tool, name the NOT synthetic rule (#157)."""
    for said in ("NOT synthetic", "start_ns", "bigint"):
        assert said in mcp_server.INSTRUCTIONS, said


# ── the raw files ─────────────────────────────────────────────────────────────


def test_raw_list_and_read(tools):
    key, offset, length, corr = tools.sql(
        "SELECT raw_key, raw_offset, raw_len, correlation_id FROM calls WHERE raw_key IS NOT NULL LIMIT 1"
    )["rows"][0]
    day, hour = key.split("/")[1:3]
    listed = tools.raw_list(day)
    assert key in [f["key"] for f in listed["files"]] and listed["next_after"] == listed["files"][-1]["key"]
    assert key in [f["key"] for f in tools.raw_list(day, hour)["files"]]
    assert tools.raw_list(day, after=listed["next_after"])["files"] == []

    whole = tools.raw_read(key)
    assert whole["records"] and all(isinstance(r, dict) for r in whole["records"])
    mine = tools.raw_read(key, correlation_id=corr)
    assert mine["records"] and all(corr in json.dumps(r) for r in mine["records"])
    member = tools.raw_read(key, offset=offset, length=length)  # the call's own gzip member
    assert member["records"] and all(corr in json.dumps(r) for r in member["records"])

    page = tools.raw_read(key, limit=1)
    assert len(page["records"]) == 1 and page["more"] is (len(whole["records"]) > 1)
    if page["more"]:
        assert tools.raw_read(key, skip=page["next_skip"], limit=1)["records"] == whole["records"][1:2]


@pytest.mark.parametrize("bad", [{"day": "2026-13-01"}, {"day": "yesterday"}, {"day": "2026-11-04", "hour": "9"}])
def test_raw_list_checks_its_arguments(tools, bad):
    with pytest.raises(ValueError):
        tools.raw_list(**bad)


def test_raw_read_only_reads_raw_files(tools):
    for key in ("schema-samples/x.ndjson.gz", "../etc/passwd", "secrets/k"):
        with pytest.raises(ValueError, match="raw file"):
            tools.raw_read(key)


def test_raw_read_decodes_recorded_bodies(tmp_path):
    body = gzip.compress(b'{"usage":{"input_tokens":5}}')
    rows = [
        {
            "correlation_id": "c1",
            "phase": "response_body_chunk",
            "body_b64": base64.b64encode(body).decode(),
            "headers": {"content-encoding": "gzip"},
        },
        {"correlation_id": "c1", "phase": "request_body_chunk", "body_b64": base64.b64encode(b"\x00\xff\xfe").decode()},
        {"correlation_id": "c2", "phase": "complete"},
    ]
    name = "raw/2026-11-04/09/pod/1-000001.ndjson.gz"
    (tmp_path / name).parent.mkdir(parents=True)
    (tmp_path / name).write_bytes(gzip.compress("\n".join(json.dumps(r) for r in rows).encode()))
    got = Tools("unused", LocalSource(tmp_path), "").raw_read(name, correlation_id="c1")["records"]
    assert got[0]["body_text"] == '{"usage":{"input_tokens":5}}' and "body_b64" not in got[0]
    assert "body_b64" in got[1] and "body_note" in got[1]  # binary: left as is
    assert len(got) == 2


class FakeS3(http.server.BaseHTTPRequestHandler):
    """ListObjectsV2, HeadObject, GetObject and PutObject, as S3 answers them (the namespace, a page of
    keys), and at /creds a container credentials endpoint (EKS Pod Identity's answer). Records each
    request: its headers, and its method and path as ":method" and ":path". head_sizes overrides the
    size a HEAD reports (an object that changes between the HEAD and the GET); put_status fails PUTs."""

    objects = {
        "p/raw/2026-11-04/09/a.ndjson.gz": b"A",
        "p/raw/2026-11-04/09/b.ndjson.gz": b"BB",
        "p/raw/2026-11-05/00/c.ndjson.gz": b"C",
    }
    head_sizes: dict[str, int] = {}
    put_status = 200
    seen: list[dict[str, str]] = []

    def _seen(self):
        FakeS3.seen.append(
            {":method": self.command, ":path": self.path} | {k.lower(): v for k, v in self.headers.items()}
        )

    def _key(self):
        return urllib.parse.unquote(urllib.parse.urlparse(self.path).path.split("/", 2)[2])

    def do_HEAD(self):  # noqa: N802
        self._seen()
        key = self._key()
        if key not in self.objects:
            self.send_response(404)
            self.end_headers()
            return
        self.send_response(200)
        self.send_header("Content-Length", str(self.head_sizes.get(key, len(self.objects[key]))))
        self.end_headers()

    def do_PUT(self):  # noqa: N802
        self._seen()
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        if self.put_status == 200:
            self.objects[self._key()] = body
        self.send_response(self.put_status)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_GET(self):  # noqa: N802
        url = urllib.parse.urlparse(self.path)
        q = dict(urllib.parse.parse_qsl(url.query))
        self._seen()
        if url.path == "/creds":
            body = json.dumps(
                {
                    "AccessKeyId": "ASIAPOD",
                    "SecretAccessKey": "pod-secret",
                    "Token": "pod-session-token",
                    "Expiration": "2099-01-01T00:00:00Z",
                }
            ).encode()
        elif q.get("list-type") == "2":
            keys = sorted(k for k in self.objects if k.startswith(q["prefix"]) and k > q.get("start-after", ""))
            keys = keys[: int(q["max-keys"])]
            items = "".join(f"<Contents><Key>{k}</Key><Size>{len(self.objects[k])}</Size></Contents>" for k in keys)
            body = (
                f'<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">{items}</ListBucketResult>'.encode()
            )
        else:
            body = self.objects[urllib.parse.unquote(url.path.split("/", 2)[2])]
            if "range" in FakeS3.seen[-1]:
                lo, hi = FakeS3.seen[-1]["range"].removeprefix("bytes=").split("-")
                body = body[int(lo) : int(hi) + 1]
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass


@pytest.fixture
def fake_s3(monkeypatch, tmp_path):
    """The fake S3, and an environment with no AWS credentials or config of the caller's."""
    for var in [v for v in __import__("os").environ if v.startswith("AWS_")]:
        monkeypatch.delenv(var)
    monkeypatch.setenv("AWS_CONFIG_FILE", str(tmp_path / "none"))
    monkeypatch.setenv("AWS_SHARED_CREDENTIALS_FILE", str(tmp_path / "none"))
    monkeypatch.setenv("AWS_EC2_METADATA_DISABLED", "true")
    srv = http.server.HTTPServer(("127.0.0.1", 0), FakeS3)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    FakeS3.seen = []
    yield f"http://127.0.0.1:{srv.server_port}"
    srv.shutdown()


def test_s3_source_lists_and_gets(fake_s3):
    s3 = S3Source("bkt", "us-east-1", endpoint=fake_s3, access_key="ak", secret_key="sk")  # noqa: S106 (fake)
    assert s3.list_keys("p/raw/2026-11-04/") == [
        ("p/raw/2026-11-04/09/a.ndjson.gz", 1),
        ("p/raw/2026-11-04/09/b.ndjson.gz", 2),
    ]
    assert s3.list_keys("p/raw/2026-11-04/", after="p/raw/2026-11-04/09/a.ndjson.gz") == [
        ("p/raw/2026-11-04/09/b.ndjson.gz", 2)
    ]
    assert s3.list_keys("p/raw/", limit=1) == [("p/raw/2026-11-04/09/a.ndjson.gz", 1)]
    assert s3.get("p/raw/2026-11-04/09/b.ndjson.gz") == b"BB"
    assert s3.get_range("p/raw/2026-11-04/09/b.ndjson.gz", 1, 1) == b"B"
    assert Tools("unused", s3, "p/").raw_list("2026-11-05")["files"] == [
        {"key": "p/raw/2026-11-05/00/c.ndjson.gz", "bytes": 1}
    ]
    assert all(h["authorization"].startswith("AWS4-HMAC-SHA256 Credential=ak/") for h in FakeS3.seen)


def test_s3_source_uses_the_sdks_credentials(fake_s3, monkeypatch, tmp_path):
    """No keys given: the SDK's chain finds them. Here, EKS Pod Identity's container credentials
    endpoint and its token file; the temporary credentials' session token goes with each request."""
    tok = tmp_path / "eks-pod-identity-token"
    tok.write_text("pod-jwt")
    monkeypatch.setenv("AWS_CONTAINER_CREDENTIALS_FULL_URI", fake_s3 + "/creds")
    monkeypatch.setenv("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE", str(tok))
    s3 = S3Source("bkt", "us-east-1", endpoint=fake_s3)
    assert s3.get("p/raw/2026-11-05/00/c.ndjson.gz") == b"C"
    creds, req = FakeS3.seen[0], FakeS3.seen[-1]
    assert creds["authorization"] == "pod-jwt"
    assert req["authorization"].startswith("AWS4-HMAC-SHA256 Credential=ASIAPOD/")
    assert req["x-amz-security-token"] == "pod-session-token"


def test_s3_source_with_no_credentials_says_so(fake_s3):
    s3 = S3Source("bkt", "us-east-1", endpoint=fake_s3)
    with pytest.raises(botocore.exceptions.NoCredentialsError) as e:
        s3.list_keys("p/")
    assert mcp_server.explain(e.value) == "object store credentials: Unable to locate credentials"


def test_tools_need_an_object_store(pg):
    t = Tools(pg.dsn, None, "")
    with pytest.raises(ValueError, match="object store"):
        t.raw_list("2026-11-04")


# ── schema samples, catalog ───────────────────────────────────────────────────


def sample(host, path, reason="no_model,no_usage"):
    return {
        "host": host,
        "method": "GET",
        "path": path,
        "status": 200,
        "schema_fingerprint": {"reason": reason, "response": {"kind": "json", "skeleton": {"a": "int"}}},
    }


def test_schema_samples(tmp_path):
    for hour, lines in (
        ("09", [sample("api.anthropic.com", "/v1/new"), sample("chatgpt.com", "/x")]),
        ("10", [sample("api.anthropic.com", "/v1/other", "new_client_event")]),
    ):
        d = tmp_path / "pre" / "schema-samples" / "dt=2026-11-04" / f"hour={hour}" / "instance=i"
        d.mkdir(parents=True)
        (d / "1.ndjson.gz").write_bytes(gzip.compress("\n".join(json.dumps(x) for x in lines).encode()))
    t = Tools("unused", LocalSource(tmp_path), "pre/")
    got = t.schema_samples("2026-11-04T09", "2026-11-04T10")
    assert [s["path"] for s in got["samples"]] == ["/v1/new", "/x", "/v1/other"] and got["files_read"] == 2
    assert [s["path"] for s in t.schema_samples("2026-11-04T09", "2026-11-04T10", host="chatgpt.com")["samples"]] == [
        "/x"
    ]
    assert [
        s["path"] for s in t.schema_samples("2026-11-04T09", "2026-11-04T10", reason="client_event")["samples"]
    ] == ["/v1/other"]
    assert len(t.schema_samples("2026-11-04T09", "2026-11-04T10", limit=1)["samples"]) == 1
    assert t.schema_samples("2026-11-04T09", "2026-11-04T09", path_contains="other")["samples"] == []
    for since, until in (("2026-11-04T10", "2026-11-04T09"), ("2026-11-01T00", "2026-11-10T00"), ("nope", "")):
        with pytest.raises(ValueError):
            t.schema_samples(since, until)


def test_catalog():
    c = Tools("unused", None, "").catalog()
    ids = {e["id"] for e in c["endpoints"]}
    assert "anthropic.messages" in ids and "model" in c["channels"]


# ── what a failed tool call says ─────────────────────────────────────────────


def s3_error(status, code):
    return botocore.exceptions.ClientError(
        {"Error": {"Code": code, "Message": "m"}, "ResponseMetadata": {"HTTPStatusCode": status}},  # type: ignore[typeddict-item]
        "GetObject",
    )


@pytest.mark.parametrize(
    ("exc", "said"),
    [
        (s3_error(400, "AuthorizationHeaderMalformed"), "object store: HTTP 400 AuthorizationHeaderMalformed"),
        (s3_error(403, "AccessDenied"), "object store: HTTP 403 AccessDenied"),
        (s3_error(404, "NoSuchKey"), "object store: HTTP 404 NoSuchKey"),
        (
            botocore.exceptions.EndpointConnectionError(endpoint_url="https://s3.example"),
            'object store: Could not connect to the endpoint URL: "https://s3.example"',
        ),
        (botocore.exceptions.NoCredentialsError(), "object store credentials: Unable to locate credentials"),
        (FileNotFoundError("/data/raw/k"), "no such object"),
        (ValueError("day must be YYYY-MM-DD"), "day must be YYYY-MM-DD"),
        (RuntimeError("boom"), None),  # unexpected: the SDK's generic error, details in the log
    ],
)
def test_explain(exc, said):
    assert mcp_server.explain(exc) == said


def test_explain_postgres(tools):
    for query, said in (
        ("SELECT * FROM no_such_table", 'postgres 42P01: relation "no_such_table" does not exist'),
        ("SELECT pg_sleep(10)", "query canceled after"),
    ):
        try:
            if "sleep" in query:
                with psycopg.connect(tools.dsn) as conn:
                    conn.execute("SET statement_timeout = 50")
                    conn.execute(query)
            else:
                tools.sql(query)
        except psycopg.Error as e:
            assert (mcp_server.explain(e) or "").startswith(said)
            if "sleep" in query:  # the hint names the fix a calls time window needs (#157)
                assert "NOT synthetic" in (mcp_server.explain(e) or "") and "start_ns" in (mcp_server.explain(e) or "")
        else:
            pytest.fail(query)


class Failing(LocalSource):
    def list_keys(self, prefix, after="", limit=1000):
        raise s3_error(400, "AuthorizationHeaderMalformed")


def test_a_failed_tool_says_why_over_mcp(pg, tmp_path, monkeypatch):
    store = pg.store()
    monkeypatch.setattr(store, "source", Failing(tmp_path), raising=False)
    try:
        with TestClient(mcp_app(store, {"AINTERCEPT_MCP_ENABLED": "true", "AINTERCEPT_MCP_DEV_TOKEN": DEV})) as c:
            auth = {"Authorization": "Bearer " + DEV}
            out = call(c, auth, "tools/call", {"name": "raw_list", "arguments": {"day": "2026-11-04"}}).json()["result"]
            assert out["isError"] is True
            assert out["content"][0]["text"] == (
                "Error executing tool raw_list: object store: HTTP 400 AuthorizationHeaderMalformed"
            )
    finally:
        store.close()


# ── /mcp ──────────────────────────────────────────────────────────────────────

INIT = {
    "jsonrpc": "2.0",
    "id": 1,
    "method": "initialize",
    "params": {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": "test", "version": "1"}},
}
ACCEPT = {"Accept": "application/json, text/event-stream"}


# Auditing is on unless a deployment acknowledges it off. These tests' stores are the shared datasets' raw
# files (conftest's templates), which a trail mustn't be written into: test_mcp_audit.py audits, on copies.
NO_AUDIT = {"AINTERCEPT_MCP_AUDIT_ENABLED": "false", "AINTERCEPT_MCP_AUDIT_ACKNOWLEDGE_NO_AUDIT": "true"}


def mcp_app(store, env, **kwargs):
    if "AINTERCEPT_MCP_AUDIT_ENABLED" not in env:
        env = NO_AUDIT | env
    return create_app(store=store, clock=lambda: FROZEN_NOW, query_id=lambda: FROZEN_QUERY_ID, mcp_env=env, **kwargs)


def call(c, headers, method, params=None, id_=2):
    r = c.post(
        "/mcp",
        headers={**ACCEPT, **headers},
        json={"jsonrpc": "2.0", "id": id_, "method": method, "params": params or {}},
    )
    return r


def test_mcp_is_off_by_default(pg):
    store = pg.store()
    try:
        with TestClient(mcp_app(store, {})) as c:
            assert c.post("/mcp", headers=ACCEPT, json=INIT).status_code in (404, 405)
    finally:
        store.close()


def test_mcp_with_a_dev_token(pg):
    store = pg.store()
    try:
        with TestClient(mcp_app(store, {"AINTERCEPT_MCP_ENABLED": "true", "AINTERCEPT_MCP_DEV_TOKEN": DEV})) as c:
            assert c.post("/mcp", headers=ACCEPT, json=INIT).status_code == 401
            assert (
                c.post("/mcp", headers={**ACCEPT, "Authorization": "Bearer " + "x" * 40}, json=INIT).status_code == 401
            )
            auth = {"Authorization": "Bearer " + DEV}
            r = c.post("/mcp", headers={**ACCEPT, **auth}, json=INIT)
            assert r.status_code == 200 and r.json()["result"]["serverInfo"]["name"] == "aintercept"
            names = {t["name"] for t in call(c, auth, "tools/list").json()["result"]["tools"]}
            assert names == {"sql", "schema", "raw_list", "raw_read", "schema_samples", "shape", "catalog"} | {
                "config",
                "config_history",
                "pipeline_status",
                "open_calls",
                "observer_stats",
                "envoy_stats",
                "workloads",
                "envoy_log",
                "trace_call",
            }
            res = call(c, auth, "tools/call", {"name": "sql", "arguments": {"query": "SELECT 41 + 1 AS answer"}})
            out = res.json()["result"]
            assert not out.get("isError") and out["structuredContent"]["rows"] == [[42]]
            bad = call(c, auth, "tools/call", {"name": "sql", "arguments": {"query": "DELETE FROM calls"}})
            assert bad.json()["result"]["isError"] is True
            # The caller reads why (Postgres's SQLSTATE and message), not "Error executing tool sql".
            assert bad.json()["result"]["content"][0]["text"].startswith(
                "Error executing tool sql: postgres 25006: cannot execute DELETE"
            )
    finally:
        store.close()


def test_mcp_behind_the_identity_check(pg, keys):  # noqa: F811
    store = pg.store()
    cfg = AuthConfig(
        header=HEADER, jwks_url="https://unused.example/certs", audience=f"ui-aud,{AUDIENCE}", issuer=ISSUER
    )
    try:
        app = mcp_app(store, {"AINTERCEPT_MCP_ENABLED": "1"}, auth=Verifier(cfg, jwks=FakeJWKS(keys[0])))
        with TestClient(app) as c:
            assert c.post("/mcp", headers=ACCEPT, json=INIT).status_code == 401
            assert c.post("/mcp", headers={**ACCEPT, HEADER: token(keys[1])}, json=INIT).status_code == 401
            assert c.post("/mcp", headers={**ACCEPT, HEADER: token(keys[0], aud="other")}, json=INIT).status_code == 401
            # The /mcp app's audience, beside the UI's.
            r = c.post("/mcp", headers={**ACCEPT, HEADER: token(keys[0])}, json=INIT)
            assert r.status_code == 200 and r.json()["result"]["serverInfo"]["name"] == "aintercept"
            assert c.get("/api/v1/status", headers={HEADER: token(keys[0], aud="ui-aud")}).status_code == 200
    finally:
        store.close()


@pytest.mark.parametrize(
    ("env", "auth", "match"),
    [
        ({"AINTERCEPT_MCP_ENABLED": "1"}, False, "needs identity verification"),
        ({"AINTERCEPT_MCP_ENABLED": "1", "AINTERCEPT_MCP_DEV_TOKEN": DEV}, True, "unset it"),
        ({"AINTERCEPT_MCP_ENABLED": "1", "AINTERCEPT_MCP_DEV_TOKEN": "short"}, False, "at least 32"),
    ],
)
def test_mcp_refuses_to_start(pg, keys, env, auth, match):  # noqa: F811
    store = pg.store()
    cfg = AuthConfig(header=HEADER, jwks_url="https://unused.example/certs", audience=AUDIENCE, issuer=ISSUER)
    try:
        with pytest.raises(ValueError, match=match):
            mcp_app(store, env, auth=Verifier(cfg, jwks=FakeJWKS(keys[0])) if auth else None)
    finally:
        store.close()


def test_mcp_docs_name_every_tool():
    doc = (pathlib.Path(__file__).resolve().parents[2] / "docs" / "MCP.md").read_text()
    for name in (
        "sql",
        "schema",
        "raw_list",
        "raw_read",
        "schema_samples",
        "shape",
        "catalog",
        "config",
        "config_history",
        "pipeline_status",
        "open_calls",
        "observer_stats",
        "envoy_stats",
        "workloads",
        "envoy_log",
        "trace_call",
    ):
        assert f"`{name}`" in doc, name


# ── the coverage-review skill's queries ───────────────────────────────────────

SKILL = pathlib.Path(__file__).resolve().parents[2] / ".claude" / "skills" / "coverage-review"
NORMALIZED_PATH = "regexp_replace(split_part(path, '?', 1), '[0-9a-f-]{20,}|[A-Za-z0-9_-]{24,}', '{id}', 'g')"


def skill_queries() -> list[str]:
    text = (SKILL / "references" / "checks.md").read_text()
    return re.findall(r"```sql\n(.*?)```", text, re.S)


def test_the_skills_queries_run(tools):
    """Every SQL block in the skill's checks runs on this schema through the sql tool, so a schema
    change that breaks one fails here, not in someone's daily run. A query on a table this build
    doesn't have (a check that says "only if") is skipped."""
    queries = skill_queries()
    assert len(queries) >= 5
    tables = {t["table"] for t in tools.schema()["tables"]}
    now = tools.sql("SELECT (extract(epoch from now())*1e9)::bigint")["rows"][0][0]
    ran = 0
    for q in queries:
        sql = q.replace("<normalized path>", NORMALIZED_PATH).replace("$NOW", str(now)).rstrip().rstrip(";")
        used = set(re.findall(r"\b(?:FROM|JOIN)\s+(\w+)", sql))
        if not used <= tables | {"recent", "before"}:
            continue
        r = tools.sql(sql)
        assert r["columns"], q
        ran += 1
    assert ran >= 5


def test_the_skill_is_complete():
    """The skill's files exist and its rules name what never leaves the machine."""
    skill = (SKILL / "SKILL.md").read_text()
    assert skill.startswith("---\nname: coverage-review\n")
    for f in ("checks.md", "issue-template.md", "catalog-pr.md"):
        assert (SKILL / "references" / f).is_file(), f
        assert f"references/{f}" in skill, f
    rules = skill.split("## Rules", 1)[1]
    for rule in (
        "Read-only on the deployment",
        "No real identifiers",
        "No content",
        "decides every outcome",
        "Nothing merges",
    ):
        assert rule in rules, rule
    assert "never edit the Rules section" in skill
    # A run that can't see what it needs says so, finds where the data is, and can file to expose it.
    assert "### Data gaps" in skill and "**Expose it**" in skill
    assert "Look for gaps in the source" in skill and "mcp_server.py" in skill
    assert "## The data-gap form" in (SKILL / "references" / "issue-template.md").read_text()
    assert ".cache/coverage-review" in skill and ".cache/" in (SKILL.parents[2] / ".gitignore").read_text()


def test_the_skill_checks_the_pipeline_and_the_config_first():
    """Before comparing days the skill reads pipeline_status (a quiet day and a stalled pipeline look the
    same) and config_history (a deploy in the window explains a change) (#148)."""
    skill = (SKILL / "SKILL.md").read_text()
    step = skill.split("## 1. Find what changed", 1)[1].split("## 2.", 1)[0]
    before = step.split("references/checks.md", 1)[0]
    for tool in ("`pipeline_status`", "`config_history`", "`config`"):
        assert tool in before, tool
    assert "configuration" in before and "deploy" in before


# ── limits: concurrent Postgres connections, an object's size (#141) ─────────


def wait_for(cond, timeout=10.0):
    import time

    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if cond():
            return True
        time.sleep(0.02)
    return False


def sleeping(dsn):
    """How many MCP connections are running pg_sleep now."""
    with psycopg.connect(dsn, autocommit=True) as conn:
        return conn.execute(
            "SELECT count(*) FROM pg_stat_activity WHERE application_name LIKE 'aintercept-mcp%'"
            " AND query LIKE '%pg_sleep%' AND state = 'active'"
        ).fetchall()[0][0]


def test_sql_is_capped_per_pod(pg, monkeypatch):
    """N calls run at once; the N+1th waits briefly for a slot, then is refused as busy. Once a slot is
    free, calls run again."""
    monkeypatch.setattr(mcp_server, "SQL_WAIT_S", 0.3)
    t = Tools(pg.dsn, LocalSource(pg.raw), "", sql_concurrency=2)
    errors = []

    def slow():
        try:
            t.sql("SELECT pg_sleep(2)")
        except Exception as e:  # noqa: BLE001 (reported below)
            errors.append(e)

    runs = [threading.Thread(target=slow) for _ in range(2)]
    for r in runs:
        r.start()
    assert wait_for(lambda: sleeping(pg.dsn) == 2)
    with pytest.raises(mcp_server.Busy, match="busy: this API pod is already running 2 MCP queries"):
        t.sql("SELECT 1")
    with pytest.raises(mcp_server.Busy):  # every tool's Postgres connection takes a slot
        t.schema()
    for r in runs:
        r.join()
    assert errors == []
    assert t.sql("SELECT 1")["rows"] == [[1]]


def test_a_busy_sql_call_over_mcp_and_the_api_still_answers(pg, monkeypatch, tmp_path):
    """Over /mcp with a cap of 1: while one call runs, the next is refused with a readable "busy" error,
    and the API's own routes still answer."""
    monkeypatch.setattr(mcp_server, "SQL_WAIT_S", 0.3)
    store = pg.store()
    env = {
        "AINTERCEPT_MCP_ENABLED": "true",
        "AINTERCEPT_MCP_DEV_TOKEN": DEV,
        "AINTERCEPT_MCP_SQL_CONCURRENCY": "1",
        "AINTERCEPT_MCP_AUDIT_SPOOL": str(tmp_path / "spool"),
    }
    auth = {"Authorization": "Bearer " + DEV}
    try:
        with TestClient(mcp_app(store, env)) as c:
            first = threading.Thread(
                target=call, args=(c, auth, "tools/call", {"name": "sql", "arguments": {"query": "SELECT pg_sleep(2)"}})
            )
            first.start()
            assert wait_for(lambda: sleeping(pg.dsn) == 1)
            out = call(c, auth, "tools/call", {"name": "sql", "arguments": {"query": "SELECT 1"}}).json()["result"]
            assert (
                out["isError"] is True
                and "busy: this API pod is already running 1 MCP queries" in (out["content"][0]["text"])
            )
            assert c.get("/api/v1/people").status_code == 200
            first.join()
            out = call(c, auth, "tools/call", {"name": "sql", "arguments": {"query": "SELECT 1"}}).json()["result"]
            assert not out.get("isError") and out["structuredContent"]["rows"] == [[1]]
    finally:
        store.close()


@pytest.mark.parametrize("bad", ["0", "-1", "four", "1.5"])
def test_the_sql_cap_is_a_whole_number(pg, bad, tmp_path):
    store = pg.store()
    env = {"AINTERCEPT_MCP_ENABLED": "1", "AINTERCEPT_MCP_DEV_TOKEN": DEV, "AINTERCEPT_MCP_SQL_CONCURRENCY": bad}
    try:
        with pytest.raises(ValueError, match="AINTERCEPT_MCP_SQL_CONCURRENCY"):
            mcp_app(store, env | {"AINTERCEPT_MCP_AUDIT_SPOOL": str(tmp_path)})
    finally:
        store.close()


BIG = "p/raw/2026-11-04/09/big.ndjson.gz"


def requests_for(key):
    """The fake S3's requests for one object: their methods, in order."""
    return [h[":method"] for h in FakeS3.seen if urllib.parse.unquote(h[":path"]).split("?")[0].endswith("/" + key)]


def test_raw_read_refuses_a_large_object_without_reading_it(fake_s3, monkeypatch):
    """Over the limit: refused after a HEAD, before any GET."""
    monkeypatch.setattr(FakeS3, "objects", {BIG: gzip.compress(b'{"a":1}\n' * 50)})
    monkeypatch.setattr(mcp_server, "OBJECT_BYTES", 20)
    s3 = S3Source("bkt", "us-east-1", endpoint=fake_s3, access_key="ak", secret_key="sk")  # noqa: S106 (fake)
    with pytest.raises(mcp_server.Refused, match="object over 20 bytes"):
        Tools("unused", s3, "p/").raw_read(BIG)
    assert requests_for(BIG) == ["HEAD"]


def test_raw_read_reads_through_a_bounded_stream(fake_s3, monkeypatch):
    """An object that grows between its HEAD and its GET can't overrun the limit: the read stops past it."""
    monkeypatch.setattr(FakeS3, "objects", {BIG: b"x" * 500})
    monkeypatch.setattr(FakeS3, "head_sizes", {BIG: 10})
    monkeypatch.setattr(mcp_server, "OBJECT_BYTES", 20)
    s3 = S3Source("bkt", "us-east-1", endpoint=fake_s3, access_key="ak", secret_key="sk")  # noqa: S106 (fake)
    with pytest.raises(ValueError, match="over 20 bytes"):
        Tools("unused", s3, "p/").raw_read(BIG)
    assert requests_for(BIG) == ["HEAD", "GET"]


def test_raw_read_refuses_a_long_range_without_reading_it(fake_s3, monkeypatch):
    monkeypatch.setattr(FakeS3, "objects", {BIG: b"x" * 500})
    monkeypatch.setattr(mcp_server, "OBJECT_BYTES", 20)
    s3 = S3Source("bkt", "us-east-1", endpoint=fake_s3, access_key="ak", secret_key="sk")  # noqa: S106 (fake)
    with pytest.raises(mcp_server.Refused, match="length over 20 bytes"):
        Tools("unused", s3, "p/").raw_read(BIG, offset=0, length=21)
    assert requests_for(BIG) == []


def test_a_bounded_read_asks_for_one_byte_past_the_limit(tmp_path):
    """LocalSource and S3Source read max_bytes + 1 at most: enough to tell an object of exactly the limit
    from a larger one."""
    from aintercept_api import objects

    asked = []

    def read(n):
        asked.append(n)
        return b"y" * min(n if n is not None else 100, 100)

    assert objects._bounded(read, "k", 100) == b"y" * 100
    with pytest.raises(objects.TooLarge):
        objects._bounded(read, "k", 99)
    assert asked == [101, 100]
    (tmp_path / "f").write_bytes(b"z" * 30)
    assert LocalSource(tmp_path).get("f", 30) == b"z" * 30 and LocalSource(tmp_path).size("f") == 30
    with pytest.raises(objects.TooLarge):
        LocalSource(tmp_path).get("f", 29)
