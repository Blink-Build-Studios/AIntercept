"""The MCP server's runtime tools (docs/MCP.md; #148, #170 part 1): the configuration in force and its
history, whether the pipeline is current, calls with a start and no end, the observers' and their Envoys'
counters from the object store, and the workloads. Each only reads, is bounded, and says why when it
can't answer."""

import datetime as dt
import http.server
import ipaddress
import json
import pathlib
import ssl
import threading

import psycopg
import pytest
from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.x509.oid import NameOID
from fastapi.testclient import TestClient

from aintercept_api import kube, mcp_server
from aintercept_api.mcp_server import Tools
from aintercept_api.objects import LocalSource, S3Source
from aintercept_api.pgstore import OLDEST
from tests.builders import ClaudeCode
from tests.conftest import PgDataset, pg_admin
from tests.test_mcp import DEV, INIT, FakeS3, call, fake_s3, mcp_app  # noqa: F401 (fixture)

S1 = "11111111-1111-4111-8111-111111111111"
NOW = dt.datetime(2026, 11, 4, 12, 0, tzinfo=dt.UTC)
NS = 1_000_000_000


def ns(t: dt.datetime) -> int:
    return int(t.timestamp()) * NS


@pytest.fixture
def pg(dataset):
    cc = ClaudeCode(dataset, S1)
    cc.call("2026-11-04T09:01:00")
    root = dataset.write()
    root.mkdir(parents=True, exist_ok=True)
    p = PgDataset(pg_admin(), root)
    yield p
    p.close()


def write(pg, *statements, params=None):
    """Seeds rows as the workers would (the API's own connections only read)."""
    with psycopg.connect(pg.dsn, autocommit=True) as conn:
        for s in statements:
            conn.execute(s, params)


def tools_for(pg, tmp_path, **kw):
    return Tools(pg.dsn, LocalSource(tmp_path), "", clock=lambda: NOW, **kw)


# ── config ────────────────────────────────────────────────────────────────────

VIEW = {
    "release": "0.6.10",
    "chart": "0.6.10",
    "revision": 4,
    "rendered_at": "2026-11-04T10:00:00Z",
    "recorded": {"interceptionMode": "content-free", "retention": {"days": 15}},
    "intercepted": {"allowlist": [{"host": "api.anthropic.com", "route": "dedicated"}]},
}


def test_config_reads_the_view(tmp_path):
    (tmp_path / "config.json").write_text(json.dumps(VIEW))
    (tmp_path / "coverage.json").write_text(json.dumps({"exposed": ["retention.days"], "excluded": {"cloud": "infra"}}))
    got = Tools("unused", None, "", config_view=tmp_path / "config.json").config()
    assert got["available"] is True and got["view"] == VIEW and got["not_exposed"] == {"cloud": "infra"}


@pytest.mark.parametrize("where", [None, "missing.json"])
def test_config_without_a_view_says_so(tmp_path, where):
    got = Tools("unused", None, "", config_view=tmp_path / where if where else None).config()
    assert got["available"] is False and "AINTERCEPT_CONFIG_VIEW" in got["note"]


def test_config_view_that_isnt_json_says_so(tmp_path):
    (tmp_path / "config.json").write_text("{nope")
    with pytest.raises(ValueError, match="config view"):
        Tools("unused", None, "", config_view=tmp_path / "config.json").config()


# ── config_history ────────────────────────────────────────────────────────────


def history_row(pg, at, view, images=("ghcr.io/example/aintercept:v0.6.10", "ghcr.io/example/aintercept-api:v0.6.10")):
    write(
        pg,
        """INSERT INTO config_history (at, hash, release, chart, revision, image_aintercept, image_api,
               migration_version, config) VALUES (%s, md5(%s), %s, %s, %s, %s, %s, 12, %s)""",
        params=(at, json.dumps(view), view["release"], view["chart"], view["revision"], *images, json.dumps(view)),
    )


def test_config_history_with_none_yet(pg, tmp_path):
    got = tools_for(pg, tmp_path).config_history("2026-11-01")
    assert got["entries"] == [] and any("no history yet" in n for n in got["notes"])


def test_config_history_diffs(pg, tmp_path):
    v1 = VIEW
    v2 = json.loads(json.dumps(VIEW))
    v2["revision"] = 5
    v2["recorded"]["retention"]["days"] = 30  # changed
    v2["recorded"]["interceptionMode"] = "full"
    v2["intercepted"]["allowlist"].append({"host": "new.example.com", "route": "catchall"})  # added
    v2["identity"] = {"keyHashSalt": {"configured": True}}  # added
    v3 = json.loads(json.dumps(v2))
    v3["revision"] = 6
    del v3["identity"]  # removed
    history_row(pg, "2026-11-01T09:00:00Z", v1)
    history_row(pg, "2026-11-02T09:00:00Z", v2)
    history_row(
        pg,
        "2026-11-03T09:00:00Z",
        v3,
        images=("ghcr.io/example/aintercept:v0.6.11", "ghcr.io/example/aintercept-api:v0.6.10"),
    )
    t = tools_for(pg, tmp_path)

    got = t.config_history("2026-10-30")
    e3, e2, e1 = got["entries"]  # newest first
    assert [e["revision"] for e in got["entries"]] == [6, 5, 4] and not got["truncated"]
    assert e1["first"] is True and e1["diff"] is None
    assert e2["diff"]["changed"] == {
        "recorded.retention.days": {"old": 15, "new": 30},
        "recorded.interceptionMode": {"old": "content-free", "new": "full"},
    }
    assert e2["diff"]["added"] == {
        "intercepted.allowlist[new.example.com]": {"host": "new.example.com", "route": "catchall"},
        "identity.keyHashSalt.configured": True,
    }
    assert e2["diff"]["removed"] == {}
    assert e3["diff"]["removed"] == {"identity.keyHashSalt.configured": True}
    assert e3["diff"]["changed"] == {
        "images.aintercept": {"old": "ghcr.io/example/aintercept:v0.6.10", "new": "ghcr.io/example/aintercept:v0.6.11"}
    }
    assert e3["images"]["aintercept"].endswith("v0.6.11") and e3["migration_version"] == 12
    assert e3["at"].startswith("2026-11-03T09:00:00")
    # The window starts before the first row: no history before it, and it says so.
    assert any("first recorded" in n and "2026-11-01" in n for n in got["notes"])

    # A window inside the history: the oldest entry still diffs against the row before it.
    got = t.config_history("2026-11-02T00", "2026-11-02T23")
    assert [e["revision"] for e in got["entries"]] == [5]
    assert got["entries"][0]["first"] is False and "recorded.retention.days" in got["entries"][0]["diff"]["changed"]
    assert not any("first recorded" in n for n in got["notes"])


def test_config_history_caps_entries(pg, tmp_path, monkeypatch):
    monkeypatch.setattr(mcp_server, "HISTORY_CAP", 2)
    for i in range(4):
        v = json.loads(json.dumps(VIEW))
        v["revision"] = i
        v["recorded"]["retention"]["days"] = i
        history_row(pg, f"2026-11-0{i + 1}T09:00:00Z", v)
    got = tools_for(pg, tmp_path).config_history("2026-10-30")
    assert [e["revision"] for e in got["entries"]] == [3, 2] and got["truncated"] is True
    assert got["entries"][-1]["diff"]["changed"] == {"recorded.retention.days": {"old": 1, "new": 2}}


def test_config_history_before_its_migration(pg, tmp_path):
    write(pg, "DROP TABLE config_history")
    got = tools_for(pg, tmp_path).config_history("2026-11-01")
    assert got["entries"] == [] and any("0012" in n for n in got["notes"])


@pytest.mark.parametrize(("since", "until"), [("yesterday", ""), ("2026-11-04", "2026-11-01"), ("2026-13-01", "")])
def test_config_history_checks_its_window(pg, tmp_path, since, until):
    with pytest.raises(ValueError):
        tools_for(pg, tmp_path).config_history(since, until)


# ── pipeline_status ───────────────────────────────────────────────────────────


def seed_pipeline(pg):
    minute = 60 * NS
    write(
        pg,
        "DELETE FROM ingest_files",
        "DELETE FROM dirty",
        "DELETE FROM ingest_pods",
        """INSERT INTO ingest_files (key, listed_at, loaded_at, quarantined_at, attempts) VALUES
             ('raw/2026-11-04/11/pod-a/1.ndjson.gz', '2026-11-04T11:00:00Z', '2026-11-04T11:00:05Z', NULL, 1),
             ('raw/2026-11-04/11/pod-a/2.ndjson.gz', '2026-11-04T11:58:00Z', NULL, NULL, 0),
             ('raw/2026-11-04/11/pod-b/3.ndjson.gz', '2026-11-04T11:59:00Z', NULL, NULL, 0),
             ('raw/2026-11-04/10/pod-b/0.ndjson.gz', '2026-11-04T10:00:00Z', NULL, '2026-11-04T10:30:00Z', 5)""",
        """INSERT INTO dirty (kind, key, since) VALUES ('session', 's1', '2026-11-04T11:50:00Z'),
             ('session', 's2', '2026-11-04T11:59:00Z'), ('cred_day', 'k1', '2026-11-04T11:40:00Z')""",
    )
    for row in (
        ("i-a", ns(NOW) - 2 * minute, "2026-11-04T11:59:30Z"),
        ("i-b", ns(NOW) - 30 * minute, "2026-11-04T11:30:00Z"),
    ):
        write(pg, "INSERT INTO ingest_pods (incarnation, last_ns, at) VALUES (%s, %s, %s)", params=row)
    for call_row in (
        ("open-young", "model", False, "api.anthropic.com", ns(NOW) - minute, None),
        ("open-stale", "model", False, "api.anthropic.com", ns(NOW) - 40 * minute, None),
        ("open-ws", "model", False, "chatgpt.com", ns(NOW) - 40 * minute, "websocket"),
        ("open-probe", "infra", True, "api.anthropic.com", ns(NOW) - 40 * minute, None),
    ):
        write(
            pg,
            """INSERT INTO calls (call_id, correlation_id, kind, stream, synthetic, host, start_ns, transport)
               VALUES (%s, %s, %s, true, %s, %s, %s, %s)""",
            params=(call_row[0], *call_row),
        )


def test_pipeline_status(pg, tmp_path):
    seed_pipeline(pg)
    (tmp_path / "config.json").write_text(json.dumps(VIEW))
    got = tools_for(pg, tmp_path, config_view=tmp_path / "config.json").pipeline_status()
    f = got["freshness"]
    assert f["newest_call_at"].startswith("2026-11-04T11:59") and 0 < f["newest_call_lag_seconds"] <= 120
    assert f["newest_load_at"].startswith("2026-11-04T11:59:30") and f["newest_load_lag_seconds"] == 30
    assert f["newest_record_at"].startswith("2026-11-04T11:58") and f["pods"] == 2
    i = got["ingest"]
    assert i["unloaded"] == 2 and i["quarantined"] == 1 and i["unloaded_capped"] is False
    assert i["newest_listed"]["key"] == "raw/2026-11-04/11/pod-b/3.ndjson.gz"
    assert (
        i["oldest_unloaded"]["key"] == "raw/2026-11-04/11/pod-a/2.ndjson.gz"
        and i["oldest_unloaded"]["age_seconds"] == 120
    )
    r = got["refresh"]
    assert r["dirty"] == {"session": 2, "cred_day": 1} and r["dirty_total"] == 3 and r["oldest_age_seconds"] == 1200
    assert got["schema"]["version"] >= 12 and got["schema"]["api_reads_from"] == OLDEST and got["schema"]["api_reads"]
    assert got["retention"]["days"] == 15 and got["retention"]["oldest_call_at"].startswith("2026-11-04")
    o = got["open_calls"]["by_kind"]["model"]
    # The probe (synthetic) isn't counted; the WebSocket turn is open but under its threshold.
    assert o["open"] == 3 and o["stale"] == 1 and "infra" not in got["open_calls"]["by_kind"]
    assert got["open_calls"]["thresholds_seconds"] == {"http": 900, "websocket": 7200}


def test_pipeline_status_on_an_empty_queue(pg, tmp_path):
    write(pg, "DELETE FROM ingest_files", "DELETE FROM dirty", "DELETE FROM ingest_pods")
    got = tools_for(pg, tmp_path).pipeline_status()
    assert got["ingest"]["unloaded"] == 0 and got["ingest"]["oldest_unloaded"] is None
    assert got["refresh"]["dirty_total"] == 0 and got["refresh"]["oldest_since"] is None
    assert got["retention"]["days"] is None  # no configuration view


def test_pipeline_status_reads_are_bounded(pg, tmp_path):
    """Each read is an index endpoint or a capped count (docs/PIPELINE.md §6): no plan scans calls,
    ingest_files or dirty whole."""
    with psycopg.connect(pg.dsn) as conn:
        conn.execute("SET enable_seqscan = off")
        for q in mcp_server.PIPELINE_READS.values():
            plan = "\n".join(
                r[0] for r in conn.execute("EXPLAIN " + q, {"now": ns(NOW), "http": 1, "ws": 1, "cap": 10})
            )
            for table in ("calls", "ingest_files"):
                assert f"Seq Scan on {table}" not in plan, (q, plan)


# ── open_calls ────────────────────────────────────────────────────────────────


def seed_calls(pg):
    m = 60 * NS
    rows = [
        # (id, host, path, raw pod, start minutes ago, duration minutes (None: open), swept, transport)
        ("a1", "api.anthropic.com", "/v1/messages?beta=true", "pod-a", 50, 1, False, None),
        ("a2", "api.anthropic.com", "/v1/messages", "pod-a", 40, 1, False, None),
        ("a3", "api.anthropic.com", "/v1/messages", "pod-b", 30, None, False, None),  # stale
        ("a4", "api.anthropic.com", "/v1/messages", "pod-b", 2, None, False, None),  # young
        ("a5", "api.anthropic.com", "/v1/messages", "pod-a", 55, 360, True, None),  # swept
        ("w1", "chatgpt.com", "/backend-api/codex/responses", "pod-a", 30, None, False, "websocket"),  # young for a WS
        (
            "x1",
            "chatgpt.com",
            "/backend-api/conversation/0123456789abcdef0123456789abcdef",
            "pod-a",
            20,
            2,
            False,
            None,
        ),
        ("old", "api.anthropic.com", "/v1/messages", "pod-a", 300, None, False, None),  # outside the window
    ]
    for cid, host, path, pod, ago, dur, swept, transport in rows:
        start = ns(NOW) - ago * m
        end = start + dur * m if dur is not None else None
        write(
            pg,
            """INSERT INTO calls (call_id, correlation_id, kind, stream, synthetic, host, path, start_ns, end_ns, swept,
                   transport, raw_key) VALUES (%s, %s, 'model', true, false, %s, %s, %s, %s, %s, %s, %s)""",
            params=(cid, cid, host, path, start, end, swept, transport, f"raw/2026-11-04/11/{pod}/1-000001.ndjson.gz"),
        )


def test_open_calls_grouped(pg, tmp_path):
    seed_calls(pg)
    got = tools_for(pg, tmp_path).open_calls("2026-11-04T11:00", "")
    assert got["thresholds_seconds"] == {"http": 900, "websocket": 7200} and got["how_to_read"]
    g = {(x["host"], x["path"]): x for x in got["groups"]}
    a = g[("api.anthropic.com", "/v1/messages")]
    assert (a["started"], a["ended"], a["swept"], a["open"], a["open_young"], a["open_stale"]) == (5, 2, 1, 2, 1, 1)
    assert a["mean_ms"] == 60_000 and a["open_by_age"] == {"1-5m": 1, "15m-1h": 1}
    assert a["leak_share"] == pytest.approx(2 / 5)
    # Little's law: started per second over the window times the mean duration.
    assert a["expected_in_flight"] == pytest.approx(5 / 3600 * 60, rel=1e-3)
    w = g[("chatgpt.com", "/backend-api/codex")]
    assert w["open_young"] == 1 and w["open_stale"] == 0
    assert ("chatgpt.com", "/backend-api/conversation") in g  # ids cut off by the two-segment prefix
    assert got["totals"]["started"] == 7 and got["totals"]["open"] == 3

    by_pod = tools_for(pg, tmp_path).open_calls("2026-11-04T11:00", "", group_by="pod")
    assert {x["pod"]: x["open"] for x in by_pod["groups"]} == {"pod-a": 1, "pod-b": 2}


def test_open_calls_caps_groups(pg, tmp_path):
    seed_calls(pg)
    got = tools_for(pg, tmp_path).open_calls("2026-11-04T11:00", "", group_by="host,path", limit=1)
    assert len(got["groups"]) == 1 and got["truncated"] is True and got["groups"][0]["open"] == 2


@pytest.mark.parametrize(
    ("since", "until", "group_by"),
    [
        ("2026-11-01T00:00", "2026-11-04T00:00", "host"),  # over 24 hours
        ("2026-11-04T11:00", "2026-11-04T10:00", "host"),  # until before since
        ("2026-11-04T11:00", "", "host,secret"),  # not a dimension
        ("nope", "", "host"),
    ],
)
def test_open_calls_checks_its_arguments(pg, tmp_path, since, until, group_by):
    with pytest.raises(ValueError):
        tools_for(pg, tmp_path).open_calls(since, until, group_by=group_by)


# ── observer_stats, envoy_stats ───────────────────────────────────────────────


def summary(pod, at, accepted, envoy=None, probe=None):
    return {
        "pod": pod,
        "at": at.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "interval_seconds": 60,
        "stats": {
            "accepted": accepted,
            "memory": {"held_bytes": 10, "utilization": 0.25},
            "writer": {"full": False, "oldest_spool_age_seconds": 3.0},
            "identity": {
                "by_resolver": {"anthropic-oauth": {"ok": accepted}},
                "recent_failures": [{"key_hint": "sk…1"}],
            },
        },
        "path_probe": probe or [{"host": "api.anthropic.com", "mode": "http", "ok": True, "status": 404}],
        "envoy": envoy
        if envoy is not None
        else {
            "stats": {
                "http.ingress_https.ext_proc.streams_started": accepted,
                "cluster.upstream_anthropic.upstream_rq_2xx": 2 * accepted,
            }
        },
    }


def put_summary(root, prefix, s):
    at = dt.datetime.strptime(s["at"], "%Y-%m-%dT%H:%M:%SZ")
    key = f"{prefix}observer-stats/{at:%Y-%m-%d/%H/%M%S}-{s['pod']}.json"
    (root / key).parent.mkdir(parents=True, exist_ok=True)
    (root / key).write_text(json.dumps(s))
    return key


def seed_summaries(root, prefix=""):
    m = dt.timedelta(minutes=1)
    for s in (
        summary("pod-a", NOW - 3 * m, 5),  # an older one of pod-a's
        summary("pod-a", NOW - m, 7),
        summary("pod-b", NOW - 2 * m, 3),
        summary("pod-c", NOW - 12 * m, 100, envoy={"error": "envoy admin: connection refused"}),  # stale
        summary("pod-d", NOW - 90 * m, 1),  # gone: past the hour looked back
        summary("pod-e", NOW + 5 * m, 1),  # after `at`
    ):
        put_summary(root, prefix, s)


def test_observer_stats(tmp_path):
    seed_summaries(tmp_path)
    got = Tools("unused", LocalSource(tmp_path), "", clock=lambda: NOW).observer_stats()
    pods = {p["pod"]: p for p in got["pods"]}
    assert set(pods) == {"pod-a", "pod-b", "pod-c"}
    assert pods["pod-a"]["stats"]["accepted"] == 7 and pods["pod-a"]["age_seconds"] == 60 and not pods["pod-a"]["stale"]
    assert pods["pod-c"]["stale"] is True and got["stale_pods"] == 1
    assert "envoy" not in pods["pod-a"] and pods["pod-a"]["path_probe"][0]["host"] == "api.anthropic.com"
    t = got["totals"]  # the fresh pods: counts summed, utilization and ages their maximum
    assert t["accepted"] == 10 and t["memory"]["held_bytes"] == 20 and t["memory"]["utilization"] == 0.25
    assert t["identity"]["by_resolver"]["anthropic-oauth"]["ok"] == 10
    assert t["writer"]["oldest_spool_age_seconds"] == 3.0 and t["writer"]["full"] == 0
    assert got["stale_after_seconds"] == 300

    # At a past time: the summaries nearest before it.
    past = Tools("unused", LocalSource(tmp_path), "", clock=lambda: NOW).observer_stats(at="2026-11-04T11:58")
    assert {p["pod"]: p["stats"]["accepted"] for p in past["pods"]} == {"pod-a": 5, "pod-b": 3, "pod-c": 100}


def test_observer_stats_across_the_hour(tmp_path):
    at = dt.datetime(2026, 11, 4, 12, 1, tzinfo=dt.UTC)
    put_summary(tmp_path, "", summary("pod-a", at - dt.timedelta(minutes=2), 4))  # 11:59, the hour before
    got = Tools("unused", LocalSource(tmp_path), "", clock=lambda: at).observer_stats()
    assert [p["pod"] for p in got["pods"]] == ["pod-a"] and not got["pods"][0]["stale"]


def test_observer_stats_with_none_says_so(tmp_path):
    got = Tools("unused", LocalSource(tmp_path), "", clock=lambda: NOW).observer_stats()
    assert got["pods"] == [] and any("no observer summaries" in n for n in got["notes"])


def test_observer_stats_caps_pods(tmp_path, monkeypatch):
    monkeypatch.setattr(mcp_server, "POD_CAP", 2)
    seed_summaries(tmp_path)
    got = Tools("unused", LocalSource(tmp_path), "", clock=lambda: NOW).observer_stats()
    assert len(got["pods"]) == 2 and got["truncated"] is True


def test_observer_stats_from_s3(fake_s3, monkeypatch, tmp_path):  # noqa: F811
    """Through the S3 API (the fake store): list the hour's keys, read the newest per pod."""
    seed_summaries(tmp_path, "p/")
    objects = {str(f.relative_to(tmp_path)): f.read_bytes() for f in tmp_path.rglob("*.json")}
    monkeypatch.setattr(FakeS3, "objects", objects)
    s3 = S3Source("bkt", "us-east-1", endpoint=fake_s3, access_key="ak", secret_key="sk")  # noqa: S106 (fake)
    got = Tools("unused", s3, "p/", clock=lambda: NOW).observer_stats()
    assert {p["pod"]: p["stale"] for p in got["pods"]} == {"pod-a": False, "pod-b": False, "pod-c": True}


def test_envoy_stats(tmp_path):
    seed_summaries(tmp_path)
    t = Tools("unused", LocalSource(tmp_path), "", clock=lambda: NOW)
    got = t.envoy_stats(prefix="cluster.")
    pods = {p["pod"]: p for p in got["pods"]}
    assert pods["pod-a"]["stats"] == {"cluster.upstream_anthropic.upstream_rq_2xx": 14}
    assert pods["pod-c"]["stale"] and pods["pod-c"]["error"] == "envoy admin: connection refused"
    assert got["totals"] == {"cluster.upstream_anthropic.upstream_rq_2xx": 20}  # the fresh pods
    one = t.envoy_stats(pod="pod-b")
    assert [p["pod"] for p in one["pods"]] == ["pod-b"] and len(one["pods"][0]["stats"]) == 2


def test_envoy_stats_caps_names(tmp_path, monkeypatch):
    monkeypatch.setattr(mcp_server, "ENVOY_STAT_CAP", 3)
    seed_summaries(tmp_path)
    got = Tools("unused", LocalSource(tmp_path), "", clock=lambda: NOW).envoy_stats()
    assert sum(len(p["stats"]) for p in got["pods"]) <= 3 and got["truncated"] is True


@pytest.mark.parametrize("at", ["yesterday", "2026-11-04T25:00"])
def test_observer_stats_checks_at(tmp_path, at):
    with pytest.raises(ValueError):
        Tools("unused", LocalSource(tmp_path), "", clock=lambda: NOW).observer_stats(at=at)


# ── workloads ─────────────────────────────────────────────────────────────────


def test_workloads_outside_kubernetes():
    assert kube.Kube.from_env({}) is None
    got = Tools("unused", None, "").workloads()
    assert got["available"] is False and "Kubernetes" in got["note"]


def self_signed(tmp_path):
    key = ec.generate_private_key(ec.SECP256R1())
    name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, "kubernetes.default.svc")])
    now = dt.datetime.now(dt.UTC)
    cert = (
        x509.CertificateBuilder()
        .subject_name(name)
        .issuer_name(name)
        .public_key(key.public_key())
        .serial_number(x509.random_serial_number())
        .not_valid_before(now - dt.timedelta(days=1))
        .not_valid_after(now + dt.timedelta(days=1))
        .add_extension(x509.SubjectAlternativeName([x509.IPAddress(ipaddress.ip_address("127.0.0.1"))]), critical=False)
        .add_extension(x509.BasicConstraints(ca=True, path_length=None), critical=True)
        .sign(key, hashes.SHA256())
    )
    crt, k = tmp_path / "ca.crt", tmp_path / "tls.key"
    crt.write_bytes(cert.public_bytes(serialization.Encoding.PEM))
    k.write_bytes(
        key.private_bytes(serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8, serialization.NoEncryption())
    )
    return crt, k


T = "2026-11-04T11:00:00Z"
PODS = {
    "items": [
        {
            "metadata": {"name": "envoy-7d9-abc", "labels": {"app": "envoy"}, "creationTimestamp": T},
            "status": {
                "phase": "Running",
                "containerStatuses": [
                    {
                        "name": "envoy",
                        "ready": True,
                        "restartCount": 0,
                        "image": "envoyproxy/envoy:v1",
                        "imageID": "docker.io/envoyproxy/envoy@sha256:aaa",
                        "state": {"running": {"startedAt": T}},
                    },
                    {
                        "name": "observer",
                        "ready": False,
                        "restartCount": 3,
                        "image": "ghcr.io/example/aintercept:v1",
                        "imageID": "ghcr.io/example/aintercept@sha256:bbb",
                        "state": {"waiting": {"reason": "CrashLoopBackOff"}},
                        "lastState": {
                            "terminated": {"reason": "OOMKilled", "exitCode": 137, "finishedAt": "2026-11-04T11:50:00Z"}
                        },
                    },
                ],
            },
            "spec": {
                "containers": [{"name": "observer", "env": [{"name": "OBSERVER_KEY_HASH_SALT", "value": "s3cr3t"}]}]
            },
        },
        {
            "metadata": {"name": "worker-5c-def", "labels": {"app": "worker"}, "creationTimestamp": T},
            "status": {"phase": "Running", "containerStatuses": [{"name": "worker", "ready": True, "restartCount": 0}]},
        },
    ]
}
DEPLOYMENTS = {
    "items": [
        {
            "metadata": {"name": "envoy", "generation": 4, "labels": {"helm.sh/chart": "aintercept-0.6.10"}},
            "spec": {"replicas": 2},
            "status": {
                "replicas": 2,
                "readyReplicas": 1,
                "updatedReplicas": 1,
                "availableReplicas": 1,
                "observedGeneration": 4,
            },
        },
        {"metadata": {"name": "worker", "generation": 1}, "spec": {"replicas": 1}, "status": {"readyReplicas": 1}},
    ]
}
REPLICASETS = {
    "items": [
        {
            "metadata": {
                "name": "envoy-7d9",
                "annotations": {"deployment.kubernetes.io/revision": "4"},
                "ownerReferences": [{"kind": "Deployment", "name": "envoy"}],
                "creationTimestamp": T,
            },
            "spec": {
                "template": {"spec": {"containers": [{"name": "observer", "image": "ghcr.io/example/aintercept:v1"}]}}
            },
            "status": {"replicas": 1, "readyReplicas": 0},
        },
        {
            "metadata": {
                "name": "envoy-6c8",
                "annotations": {"deployment.kubernetes.io/revision": "3"},
                "ownerReferences": [{"kind": "Deployment", "name": "envoy"}],
            },
            "spec": {
                "template": {"spec": {"containers": [{"name": "observer", "image": "ghcr.io/example/aintercept:v0"}]}}
            },
            "status": {"replicas": 0},
        },
    ]
}
EVENTS = {
    "items": [
        {
            "type": "Warning",
            "reason": "BackOff",
            "message": "Back-off restarting failed container observer",
            "count": 4,
            "lastTimestamp": "2026-11-04T11:55:00Z",
            "involvedObject": {"kind": "Pod", "name": "envoy-7d9-abc"},
        },
        {
            "type": "Warning",
            "reason": "Old",
            "message": "long ago",
            "lastTimestamp": "2026-11-03T11:55:00Z",
            "involvedObject": {"kind": "Pod", "name": "x"},
        },
    ]
}


class FakeKube(http.server.BaseHTTPRequestHandler):
    seen: list[tuple[str, str, str]] = []
    status = 200

    def do_GET(self):  # noqa: N802
        FakeKube.seen.append((self.command, self.path, self.headers.get("Authorization", "")))
        path = self.path.split("?")[0]
        body = {
            "/api/v1/namespaces/ns1/pods": PODS,
            "/apis/apps/v1/namespaces/ns1/deployments": DEPLOYMENTS,
            "/apis/apps/v1/namespaces/ns1/statefulsets": {"items": []},
            "/apis/apps/v1/namespaces/ns1/replicasets": REPLICASETS,
            "/api/v1/namespaces/ns1/events": EVENTS,
        }.get(path)
        status = FakeKube.status if body is not None else 404
        data = json.dumps(body if status == 200 else {"kind": "Status", "message": "forbidden: secret-ish detail"})
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data.encode())

    def log_message(self, *a):
        pass


@pytest.fixture
def fake_kube(tmp_path):
    crt, key = self_signed(tmp_path)
    srv = http.server.HTTPServer(("127.0.0.1", 0), FakeKube)
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    ctx.load_cert_chain(crt, key)
    srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    FakeKube.seen, FakeKube.status = [], 200
    sa = tmp_path / "sa"
    sa.mkdir()
    (sa / "token").write_text("sa-token-value")
    (sa / "namespace").write_text("ns1")
    (sa / "ca.crt").write_bytes(crt.read_bytes())
    env = {"KUBERNETES_SERVICE_HOST": "127.0.0.1", "KUBERNETES_SERVICE_PORT": str(srv.server_port)}
    yield kube.Kube.from_env(env, sa)
    srv.shutdown()


def test_workloads(fake_kube, tmp_path):
    (tmp_path / "config.json").write_text(json.dumps(VIEW))
    t = Tools("unused", None, "", config_view=tmp_path / "config.json", kube=fake_kube, clock=lambda: NOW)
    got = t.workloads()
    assert got["available"] is True and got["namespace"] == "ns1"
    assert got["versions"] == {"release": "0.6.10", "chart": "0.6.10", "revision": 4}
    c = {x["name"]: x for x in got["components"]}
    envoy = c["envoy"]
    assert envoy["kind"] == "Deployment" and envoy["desired"] == 2 and envoy["ready"] == 1 and envoy["updated"] == 1
    assert [r["revision"] for r in envoy["rollout"]] == [4]  # replica sets with pods only
    assert envoy["rollout"][0]["images"] == ["ghcr.io/example/aintercept:v1"]
    (pod,) = envoy["pods"]
    assert (
        pod["name"] == "envoy-7d9-abc" and pod["ready"] == "1/2" and pod["restarts"] == 3 and pod["age_seconds"] == 3600
    )
    obs = {x["name"]: x for x in pod["containers"]}["observer"]
    assert obs["last_termination"] == {"reason": "OOMKilled", "exit_code": 137, "finished_at": "2026-11-04T11:50:00Z"}
    assert obs["digest"] == "sha256:bbb" and obs["state"] == "waiting: CrashLoopBackOff"
    assert c["worker"]["pods"][0]["ready"] == "1/1"
    assert [w["reason"] for w in got["warnings"]] == ["BackOff"]  # within the last 60 minutes
    assert "s3cr3t" not in json.dumps(got)  # a pod's spec (its env) never reaches the result
    # Only reads, with the ServiceAccount's token, on the Role's resources.
    assert {m for m, _, _ in FakeKube.seen} == {"GET"}
    assert {a for _, _, a in FakeKube.seen} == {"Bearer sa-token-value"}
    for _, path, _ in FakeKube.seen:
        assert path.split("?")[0].rsplit("/", 1)[1] in {"pods", "deployments", "statefulsets", "replicasets", "events"}


def test_workloads_forbidden_says_why(fake_kube):
    FakeKube.status = 403
    with pytest.raises(kube.KubeError) as e:
        Tools("unused", None, "", kube=fake_kube, clock=lambda: NOW).workloads()
    said = mcp_server.explain(e.value) or ""
    assert said.startswith("kubernetes: HTTP 403") and "api.mcp.enabled" in said and "secret-ish" not in said


def test_kube_from_env_needs_its_files(tmp_path):
    env = {"KUBERNETES_SERVICE_HOST": "10.0.0.1", "KUBERNETES_SERVICE_PORT": "443"}
    assert kube.Kube.from_env(env, tmp_path / "none") is None  # no token mounted (automount off)


# ── over MCP ──────────────────────────────────────────────────────────────────

RUNTIME_TOOLS = {
    "config",
    "config_history",
    "pipeline_status",
    "observer_stats",
    "envoy_stats",
    "open_calls",
    "workloads",
    "envoy_log",
    "trace_call",
}


def test_the_runtime_tools_over_mcp(pg, monkeypatch, tmp_path):
    store = pg.store()
    try:
        env = {"AINTERCEPT_MCP_ENABLED": "true", "AINTERCEPT_MCP_DEV_TOKEN": DEV}
        with TestClient(mcp_app(store, env)) as c:
            auth = {"Authorization": "Bearer " + DEV}
            assert (
                c.post("/mcp", headers={"Accept": "application/json, text/event-stream", **auth}, json=INIT).status_code
                == 200
            )
            names = {t["name"] for t in call(c, auth, "tools/list").json()["result"]["tools"]}
            assert RUNTIME_TOOLS <= names
            for name in ("config", "workloads", "pipeline_status"):
                out = call(c, auth, "tools/call", {"name": name, "arguments": {}}).json()["result"]
                assert not out.get("isError"), (name, out)
            bad = call(c, auth, "tools/call", {"name": "open_calls", "arguments": {"group_by": "nope"}}).json()[
                "result"
            ]
            assert bad["isError"] and "group_by" in bad["content"][0]["text"]
            bad = call(c, auth, "tools/call", {"name": "trace_call", "arguments": {}}).json()["result"]
            assert bad["isError"] and "call_id" in bad["content"][0]["text"]
    finally:
        store.close()


def test_the_docs_name_the_runtime_tools():
    doc = (pathlib.Path(__file__).resolve().parents[2] / "docs" / "MCP.md").read_text()
    table = doc.split("## The tools", 1)[1]
    for name in RUNTIME_TOOLS:
        assert f"| `{name}` |" in table, name
