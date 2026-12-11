"""The MCP server (docs/MCP.md): read-only tools over what a deployment has logged, for agents that look
for what changed and what isn't covered yet (.claude/skills/coverage-review). Off unless
AINTERCEPT_MCP_ENABLED.

Every tool reads; none writes. Who may call them is the API's own check, the identity-aware proxy's
signed assertion on every request (auth.py). A deployment behind Cloudflare Access serves MCP clients
through Access's managed OAuth, which forwards the same assertion. With no proxy, a development token
(AINTERCEPT_MCP_DEV_TOKEN) stands in for it; the app refuses to serve MCP with neither.

Every tool call is audited (audit.py): who ran which tool with what, and how much came back, never what.
A pod runs at most AINTERCEPT_MCP_SQL_CONCURRENCY of the tools' Postgres connections at once.
"""

from __future__ import annotations

import asyncio
import base64
import contextlib
import datetime as dt
import functools
import gzip
import hmac
import json
import logging
import pathlib
import posixpath
import re
import threading
import time
import zlib
from collections.abc import Callable, Iterator, Mapping, Sequence
from typing import Any

import botocore.exceptions
import psycopg
from mcp.server.mcpserver import Context, MCPServer
from mcp.server.mcpserver.exceptions import ToolError
from mcp.types import CallToolResult
from psycopg import sql as pgsql
from starlette.types import ASGIApp, Receive, Scope, Send

from aintercept_api import audit, person, shapes
from aintercept_api.kube import Kube, KubeError
from aintercept_api.objects import Source, TooLarge

log = logging.getLogger("aintercept_api.audit")

# Limits on what one tool call can take and return.
ROW_CAP = 500  # rows a sql call returns (more: truncated, and it says so)
SCHEMA_CAP = 100_000  # columns schema returns: all of them
STATEMENT_TIMEOUT_MS = 15_000  # one sql statement's time
LINE_CAP = 200  # raw lines a raw_read returns
LINE_BYTES = 64 * 1024  # one raw line's characters (longer: cut, and it says so)
OBJECT_BYTES = 64 * 1024 * 1024  # an object raw_read or schema_samples decompresses (more: refused)
SAMPLE_CAP = 500  # samples a schema_samples call returns
LIST_CAP = 1000  # keys a raw_list call returns
SHAPE_SAMPLE_CAP = 5000  # samples a shape call reads (more: truncated, and it says so)
WINDOW_DAYS = 8  # the longest window schema_samples and shape read
HISTORY_CAP = 200  # config_history entries a call returns (more: truncated)
HISTORY_DAYS = 30  # config_history's default window
COUNT_CAP = 100_000  # rows pipeline_status counts in one queue (more: capped, and it says so)
GROUP_CAP = 200  # groups an open_calls call returns (more: truncated)
OPEN_WINDOW_HOURS = 24  # the longest window open_calls reads
HTTP_STALE_S = 15 * 60  # an HTTP call open this long isn't in flight: no model call takes 15 minutes
WS_STALE_S = 2 * 60 * 60  # a WebSocket turn open this long isn't either
POD_CAP = 50  # observer pods observer_stats and envoy_stats return (more: truncated)
STALE_S = 5 * 60  # a pod with no summary this long (or three of its intervals) is stale
SUMMARY_BYTES = 4 * 1024 * 1024  # one observer summary's size (more: skipped, and it says so)
LIST_PAGES = 10  # key listings per hour observer_stats reads (1,000 keys each)
ENVOY_STAT_CAP = 5000  # Envoy stats envoy_stats returns across pods (more: truncated)
EVENT_CAP = 50  # warning events workloads returns
LOG_DEFAULT_MINUTES = 15  # envoy_log's default window
LOG_WINDOW_HOURS = 6  # the longest window envoy_log reads
LOG_SLACK_MINUTES = 3  # how long after a line's request ended its object can be written (every 60 s, and the spool)
LOG_OBJECTS = 300  # envoy-log objects one call reads (more: truncated, and it says so)
LOG_BYTES = 64 * 1024 * 1024  # what one call decompresses from them
START_FILES = 3  # raw files trace_call reads looking for a call's call_start
START_AFTER_S = 60  # how long after a call's start its call_start's file can begin
TURN_CAP = 200  # a WebSocket connection's turns trace_call lists
SQL_CONCURRENCY = 4  # the tools' Postgres connections one API pod runs at once (AINTERCEPT_MCP_SQL_CONCURRENCY)
SQL_WAIT_S = 2.0  # how long a call waits for one of them before it's refused as busy
COMPONENTS = ("envoy", "worker", "api", "certsvc", "postgres")

CATALOG = pathlib.Path(__file__).with_name("endpoints.json")

INSTRUCTIONS = """Read-only access to an AIntercept deployment's logged traffic: Postgres (`sql`, `schema`),
the observers' raw files (`raw_list`, `raw_read`), the structure-only samples of traffic it doesn't
recognize (`schema_samples`, and `shape`: an endpoint's samples merged into a schema definition) and
the endpoint catalog (`catalog`). How the deployment is configured and whether its data is current:
`config` (the settings in force), `config_history` (what changed, when), `pipeline_status` (freshness,
queues, schema, retention), `open_calls` (calls with a start and no end), `observer_stats` and
`envoy_stats` (each proxy pod's counters), `workloads` (pods, restarts, images, rollouts). Envoy's view
of each request: `envoy_log` (its access-log lines, with each request's `envoy_id` and call), and one call
across every stage: `trace_call` (Envoy's line, the observer's trail, the records, the raw file, the row). Before
comparing two days, read `pipeline_status` and `config_history`: a quiet day and a stalled pipeline look
the same, and a deploy in between explains a change. Start with `schema`: its table and column comments say what each
one means, which tables are facts and which are rollups, and which columns are indexed. Times are Unix
nanoseconds (start_ns, end_ns). Calls are `calls` rows; a call's wire records are its raw file's
lines (`calls.raw_key`, `raw_offset`, `raw_len`; `raw_read` with `correlation_id`). A time window on
`calls` needs `NOT synthetic` beside its `start_ns` range (`WHERE start_ns >= … AND NOT synthetic`):
the B-tree indexes on start_ns alone are partial, and without it the query scans the table and times
out. Bound it with bigints (`(extract(epoch FROM now() - interval '1 hour') * 1e9)::bigint`): a
numeric or float bound uses no index. For totals over a long window, read the rollups (`cred_days`,
`cred_hours`, `account_days`, `sessions`) rather than `calls`. A `busy` error means this API pod is
running all the queries it allows at once: retry in a few seconds. Every call is audited (who, which
tool, its arguments, how much came back). Results can include identifiers and, where the deployment
records bodies, conversation content: keep them out of anything you publish."""


class Refused(ValueError):
    """A call the tools refuse by rule (a limit, a key outside raw/): the audit's `refused` outcome."""


class Busy(Refused):
    """Every Postgres slot of this pod's stayed taken while the call waited (SQL_CONCURRENCY)."""


class Tools:
    """The tools' implementations, apart from the MCP plumbing so they test directly."""

    def __init__(
        self,
        dsn: str,
        source: Source | None,
        prefix: str,
        *,
        config_view: pathlib.Path | None = None,
        kube: Kube | None = None,
        clock: Callable[[], dt.datetime] | None = None,
        sql_concurrency: int = SQL_CONCURRENCY,
    ) -> None:
        self.dsn, self.prefix = dsn, prefix
        # The tools never see the audit trail, and every object they read is noted on the call's record.
        self.source: Source | None = Guarded(source, prefix) if source is not None else None
        self.config_view, self.kube = config_view, kube
        self.clock = clock or (lambda: dt.datetime.now(dt.UTC))
        self.sql_concurrency = max(int(sql_concurrency), 1)
        self._slots = threading.BoundedSemaphore(self.sql_concurrency)

    @contextlib.contextmanager
    def _connect(self) -> Iterator[psycopg.Connection[Any]]:
        """A connection of the call's own, named for it (application_name aintercept-mcp:<query id>, so
        Postgres' log joins the audit record), once one of the pod's SQL_CONCURRENCY slots is free. A
        call that waits SQL_WAIT_S for one is refused (Busy): a client looping calls can't take every
        connection the database has from the API's pool and the workers."""
        if not self._slots.acquire(timeout=SQL_WAIT_S):
            raise Busy(
                f"busy: this API pod is already running {self.sql_concurrency} MCP queries; retry in a few seconds"
            )
        try:
            call = audit.CALL.get()
            name = f"aintercept-mcp:{call.query_id}" if call and call.query_id else "aintercept-mcp"
            with psycopg.connect(self.dsn, autocommit=True, application_name=name) as conn:
                yield conn
        finally:
            self._slots.release()

    # --- Postgres ------------------------------------------------------------------------------

    def sql(self, query: str, row_cap: int = ROW_CAP) -> dict[str, Any]:
        """One statement, in a READ ONLY transaction that's rolled back, with a statement timeout and
        a row cap, on a connection of its own (closed after: its settings never reach the API's
        pool). Postgres refuses more than one statement (it's prepared) and any write (read only, and
        the API's login can only read). Times are Unix nanoseconds. A time window on calls needs
        `NOT synthetic` beside its start_ns range to use an index (`schema` says which columns are
        indexed)."""
        return self._query(query, min(max(int(row_cap), 1), ROW_CAP))

    def _query(self, query: str, cap: int) -> dict[str, Any]:
        """sql's run, at most cap rows."""
        with self._connect() as conn:
            conn.execute("BEGIN TRANSACTION READ ONLY ISOLATION LEVEL REPEATABLE READ")
            try:
                conn.execute(f"SET LOCAL statement_timeout = {STATEMENT_TIMEOUT_MS}")
                cur = conn.cursor()
                cur.execute(query, prepare=True)
                if cur.description is None:
                    return {"columns": [], "rows": [], "truncated": False, "status": cur.statusmessage}
                cols = [d.name for d in cur.description]
                rows = cur.fetchmany(cap + 1)
                truncated = len(rows) > cap
                return {
                    "columns": cols,
                    "rows": [[_jsonable(v) for v in r] for r in rows[:cap]],
                    "truncated": truncated,
                    "note": f"truncated at {cap} rows: aggregate, filter or page (LIMIT/OFFSET)" if truncated else "",
                }
            finally:
                conn.execute("ROLLBACK")

    def schema(self) -> dict[str, Any]:
        """The public schema's tables: each one's comment and columns (name, type, nullable, comment).
        The comments say what a table holds (a fact, or a rollup and what it answers), what a column
        means, and which columns are indexed."""
        q = """SELECT c.relname, obj_description(c.oid, 'pg_class'), a.attname, format_type(a.atttypid, a.atttypmod),
                      NOT a.attnotnull, col_description(c.oid, a.attnum)
               FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
               JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
               WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v', 'm')
               ORDER BY c.relname, a.attnum"""
        tables: dict[str, dict[str, Any]] = {}
        for t, tcomment, col, typ, nullable, ccomment in self._query(q, SCHEMA_CAP)["rows"]:
            entry = tables.setdefault(t, {"table": t, "comment": tcomment, "columns": []})
            entry["columns"].append({"name": col, "type": typ, "nullable": nullable, "comment": ccomment})
        return {"tables": list(tables.values())}

    # --- the object store ----------------------------------------------------------------------

    def _need_source(self) -> Source:
        if self.source is None:
            raise ValueError("this deployment's API has no object store configured")
        return self.source

    def raw_list(self, day: str, hour: str = "", after: str = "", limit: int = LIST_CAP) -> dict[str, Any]:
        """The raw files of a UTC day (YYYY-MM-DD), or one hour of it (HH): keys and sizes, in key
        order, a page at a time (after: the last key of the previous page)."""
        _check_day(day)
        if hour and not re.fullmatch(r"\d{2}", hour):
            raise ValueError("hour is two digits, 00-23")
        prefix = f"{self.prefix}raw/{day}/" + (f"{hour}/" if hour else "")
        keys = self._need_source().list_keys(prefix, after, min(max(int(limit), 1), LIST_CAP))
        return {
            "prefix": prefix,
            "files": [{"key": k, "bytes": n} for k, n in keys],
            "next_after": keys[-1][0] if keys else "",
        }

    def raw_read(
        self,
        key: str,
        correlation_id: str = "",
        offset: int = 0,
        length: int = 0,
        skip: int = 0,
        limit: int = LINE_CAP,
    ) -> dict[str, Any]:
        """One raw file's records (NDJSON lines): the whole file, or the byte range a call's member
        takes (offset, length: calls.raw_offset, raw_len), optionally only one correlation id's lines.
        A recorded body (body_b64) is decoded beside it (body_text) when it's text: as sent, or
        gzip/deflate-decoded when the line says so."""
        if not key.startswith(f"{self.prefix}raw/") or posixpath.normpath(key) != key:
            raise Refused(f"key must be a raw file (under {self.prefix}raw/)")
        src = self._need_source()
        if length:
            if int(length) > OBJECT_BYTES:
                raise Refused(f"length over {OBJECT_BYTES} bytes: read a call's range (calls.raw_len)")
            data = src.get_range(key, int(offset), int(length))
        else:
            # Its size first (nothing read), then a bounded read: an object that grows meanwhile can't overrun it.
            if src.size(key) > OBJECT_BYTES:
                raise Refused(f"object over {OBJECT_BYTES} bytes: read a call's range (offset, length) instead")
            data = src.get(key, OBJECT_BYTES)
        lines: list[Any] = []
        skipped, more = 0, False
        for line in _ndjson(data):
            if correlation_id and f'"{correlation_id}"' not in line:
                continue
            if skipped < skip:
                skipped += 1
                continue
            if len(lines) >= min(max(int(limit), 1), LINE_CAP):
                more = True
                break
            lines.append(_decorate(line))
        return {"key": key, "records": lines, "more": more, "next_skip": skip + len(lines) if more else None}

    def schema_samples(
        self,
        since: str,
        until: str = "",
        host: str = "",
        path_contains: str = "",
        reason: str = "",
        limit: int = SAMPLE_CAP,
    ) -> dict[str, Any]:
        """The observers' structure-only samples of traffic they didn't fully recognize
        (docs/SCHEMA_REPORT.md), from the UTC hour `since` (YYYY-MM-DDTHH) to `until` (default: now),
        optionally by host, a path substring and a reason substring. Values are never in a sample:
        keys and types only."""
        start, end = _window(since, until)
        if end - start > dt.timedelta(days=WINDOW_DAYS):
            raise Refused(f"at most {WINDOW_DAYS} days per call: split the window")
        cap = min(max(int(limit), 1), SAMPLE_CAP)
        out: list[dict[str, Any]] = []
        reads = self._samples(start, end)
        for s in reads:
            fp = s.get("schema_fingerprint") or {}
            if host and s.get("host") != host:
                continue
            if path_contains and path_contains not in (s.get("path") or ""):
                continue
            if reason and reason not in (fp.get("reason") or ""):
                continue
            out.append(s)
            if len(out) >= cap:
                break
        return {"samples": out, "files_read": reads.files, "truncated": len(out) >= cap}

    def shape(self, host: str, method: str, path_template: str, since: str, until: str = "") -> dict[str, Any]:
        """An endpoint's schema samples from the UTC hour `since` (YYYY-MM-DDTHH) to `until` (default:
        now), merged into a schema definition (docs/MCP.md, "shape"): JSON Schema 2020-12 for JSON
        bodies, a field tree by number for protobuf, a schema per type for SSE events and WebSocket or
        gRPC/Connect messages, each property's types and presence (seen in n of m) counted. The
        endpoint is a host, a method and a path template: "*" or "{name}" is one segment, a final "**"
        the rest. Also: the samples read, their statuses, reasons and shape hashes, how many bodies
        were cut, and the endpoint's catalog entry. Structure only: keys, field numbers and types.
        At most 8 days (a longer window is cut to its last 8) and 5,000 samples; past either the
        result says truncated, and why."""
        if not path_template.startswith("/"):
            raise ValueError("path_template is a path: it starts with /")
        start, end = _window(since, until)
        notes: list[str] = []
        if end - start > dt.timedelta(days=WINDOW_DAYS):
            start = end - dt.timedelta(days=WINDOW_DAYS)
            notes.append(f"the window is cut to its last {WINDOW_DAYS} days (from {start:%Y-%m-%dT%H})")
        tmpl = _segments(path_template)
        m = method.upper()
        picked: list[dict[str, Any]] = []
        statuses: dict[str, int] = {}
        reasons: dict[str, int] = {}
        hashes: dict[str, int] = {}
        catalog_ids: dict[str, int] = {}
        full = False
        for s in self._samples(start, end):
            if s.get("host") != host or str(s.get("method") or "").upper() != m:
                continue
            if not _template_match(tmpl, _segments(str(s.get("path") or ""))):
                continue
            if len(picked) >= SHAPE_SAMPLE_CAP:
                full = True
                break
            picked.append(s)
            fp = s.get("schema_fingerprint") or {}
            for counts, key in (
                (statuses, str(s.get("status"))),
                (reasons, fp.get("reason")),
                (hashes, fp.get("shape")),
                (catalog_ids, fp.get("catalog_id")),
            ):
                if key:
                    counts[key] = counts.get(key, 0) + 1
        if full:
            notes.append(f"stopped at {SHAPE_SAMPLE_CAP} samples: narrow the window for the rest")
        example = re.sub(r"\{[^/]*\}|\*\*?", "x", path_template)
        return {
            "endpoint": {"host": host, "method": m, "path_template": path_template},
            "window": {"since": f"{start:%Y-%m-%dT%H}", "until": f"{end:%Y-%m-%dT%H}"},
            "samples": len(picked),
            "truncated": bool(notes),
            "notes": notes,
            "statuses": statuses,
            "reasons": reasons,
            "shapes": hashes,
            "catalog_ids": catalog_ids,
            "catalog": person.entry_of(host, m, example),
            **shapes.merge(picked),
        }

    def _samples(self, start: dt.datetime, end: dt.datetime) -> _SampleReader:
        return _SampleReader(self._need_source(), self.prefix, start, end)

    # --- how the deployment is configured, and whether its data is current (#148, #170) --------

    def _read(
        self, queries: Sequence[tuple[str | pgsql.SQL | pgsql.Composed, Mapping[str, Any]]]
    ) -> list[list[tuple[Any, ...]]]:
        """Each query's rows, in one READ ONLY transaction that's rolled back, with sql's statement
        timeout, on a connection of its own (closed after)."""
        with self._connect() as conn:
            conn.execute("BEGIN TRANSACTION READ ONLY ISOLATION LEVEL REPEATABLE READ")
            try:
                conn.execute(f"SET LOCAL statement_timeout = {STATEMENT_TIMEOUT_MS}")
                return [conn.execute(q, p).fetchall() for q, p in queries]
            finally:
                conn.execute("ROLLBACK")

    def _view(self) -> tuple[dict[str, Any] | None, str]:
        """The configuration view (the chart's config.json), or None and why not."""
        if self.config_view is None:
            return None, (
                "no configuration view: AINTERCEPT_CONFIG_VIEW is unset (the chart sets it; elsewhere, point it at "
                "a config.json the chart rendered)"
            )
        try:
            doc = json.loads(self.config_view.read_text())
        except FileNotFoundError:
            return None, "no configuration view at AINTERCEPT_CONFIG_VIEW's path (the chart mounts its ConfigMap there)"
        except ValueError as e:
            raise ValueError("config view: not JSON") from e
        if not isinstance(doc, dict):
            raise ValueError("config view: not a JSON object")
        return doc, ""

    def config(self) -> dict[str, Any]:
        """The deployment's configuration in force (the chart's view, docs/MCP.md): what is intercepted
        (each allowlisted host's route, probe and enforce scope; removed built-in providers; override
        mode), what is recorded (interception mode, body buffer, sampling, raw files, limits,
        retention), how identity is resolved, what the Interceptor does, and the pipeline's settings,
        with release, chart, revision and rendered_at. Effective values, never a secret (a secret's
        presence is a boolean). not_exposed lists the chart settings left out by design, and why."""
        doc, note = self._view()
        if doc is None or self.config_view is None:
            return {"available": False, "note": note}
        excluded: Any = None
        try:  # the chart's coverage.json beside it: what the view leaves out, and why
            excluded = json.loads(self.config_view.with_name("coverage.json").read_text()).get("excluded")
        except (OSError, ValueError, AttributeError):
            pass
        return {"available": True, "view": doc, "not_exposed": excluded}

    def config_history(self, since: str = "", until: str = "") -> dict[str, Any]:
        """The deploys that changed the configuration view or the images, from `since` to `until` (UTC
        YYYY-MM-DD, YYYY-MM-DDTHH or YYYY-MM-DDTHH:MM; `until` takes in its whole day, hour or minute;
        default the last 30 days), newest first. Each entry: at, release, chart, revision, the images
        (aintercept, api), the schema version, and its diff against the deploy before (added, removed
        and changed settings by path, with old and new values; never a secret). A worker writes a row
        at start when the settings or an image changed (config_history). At most 200 entries."""
        now = self.clock()
        hi = _end_of(until) if until else now
        lo = _when(since) if since else hi - dt.timedelta(days=HISTORY_DAYS)
        if hi < lo:
            raise ValueError("until is before since")
        window = {"since": lo.isoformat(), "until": hi.isoformat()}
        cols = "id, at, release, chart, revision, image_aintercept, image_api, migration_version, config"
        ((exists,),) = self._read([("SELECT to_regclass('config_history') IS NOT NULL", {})])[0]
        if not exists:
            note = (
                "no history yet: the database predates migration 0012, which adds config_history (the workers add it)"
            )
            return {"window": window, "entries": [], "truncated": False, "notes": [note]}
        rows, first = self._read(
            [
                (
                    f"SELECT {cols} FROM config_history WHERE at >= %(lo)s AND at < %(hi)s"  # noqa: S608 (constant)
                    " ORDER BY at DESC, id DESC LIMIT %(cap)s",
                    {"lo": lo, "hi": hi, "cap": HISTORY_CAP + 1},
                ),
                ("SELECT min(at) FROM config_history", {}),
            ]
        )
        truncated = len(rows) > HISTORY_CAP
        before: tuple[Any, ...] | None = None
        if truncated:
            rows, before = rows[:HISTORY_CAP], rows[HISTORY_CAP]
        elif rows:
            prev = self._read(
                [
                    (
                        f"SELECT {cols} FROM config_history WHERE (at, id) < (%(at)s, %(id)s)"  # noqa: S608 (constant)
                        " ORDER BY at DESC, id DESC LIMIT 1",
                        {"at": rows[-1][1], "id": rows[-1][0]},
                    )
                ]
            )[0]
            before = prev[0] if prev else None
        entries = []
        for i, r in enumerate(rows):
            older = rows[i + 1] if i + 1 < len(rows) else before
            entries.append(
                {
                    "at": r[1].isoformat(),
                    "release": r[2],
                    "chart": r[3],
                    "revision": r[4],
                    "images": {"aintercept": r[5], "api": r[6]},
                    "migration_version": r[7],
                    "first": older is None,
                    "diff": None if older is None else _diff(_settings(older), _settings(r)),
                }
            )
        notes = []
        first_at = first[0][0]
        if first_at is None:
            notes.append(
                "no history yet: the workers write the first row at their next start with a configuration view"
            )
        elif first_at > lo:
            notes.append(
                f"the first recorded configuration is at {first_at.isoformat()}: config_history starts with the first "
                "deploy of the release that added it, so before that there's no history"
            )
        if truncated:
            notes.append(f"stopped at {HISTORY_CAP} entries: narrow the window for the rest")
        return {"window": window, "entries": entries, "truncated": truncated, "notes": notes}

    def pipeline_status(self) -> dict[str, Any]:
        """Is the data current? A quiet day and a stalled pipeline look the same in the data; this tells
        them apart. Freshness (the newest call, the newest raw file loaded and the newest record, and
        their lag), the ingest queue (raw files listed but not loaded, the oldest of them, quarantined
        ones), the refresh queue (dirty rollup rows by kind and the oldest one's age: a growing age is
        a stuck refresh), the schema version and whether this API reads it, retention (the oldest call
        held, retention.days), and the calls with a start and no end by kind (stale: open past 15
        minutes, 2 hours for a WebSocket turn: not in flight). Index reads and capped counts only."""
        now = self.clock()
        now_ns = int(now.timestamp() * 1e9)
        params = {"now": now_ns, "http": HTTP_STALE_S * 10**9, "ws": WS_STALE_S * 10**9, "cap": COUNT_CAP + 1}
        names = list(PIPELINE_READS)
        got = dict(zip(names, self._read([(PIPELINE_READS[n], params) for n in names]), strict=True))
        view, _ = self._view()

        def at_ns(v: int | None) -> str | None:
            return dt.datetime.fromtimestamp(v / 1e9, dt.UTC).isoformat() if v is not None else None

        def ago(v: dt.datetime | int | None) -> float | None:
            if v is None:
                return None
            t = v if isinstance(v, dt.datetime) else dt.datetime.fromtimestamp(v / 1e9, dt.UTC)
            return round((now - t).total_seconds(), 3)

        newest, oldest = got["newest_call"][0][0], got["oldest_call"][0][0]
        load_at, record_ns, pods = got["pods"][0]
        listed = got["newest_listed"][0] if got["newest_listed"] else None
        unloaded = got["oldest_unloaded"][0] if got["oldest_unloaded"] else None
        n_unloaded = got["unloaded"][0][0]
        dirty = {k: n for k, n in got["dirty"]}
        dirty_oldest = got["dirty_oldest"][0][0]
        version = got["schema"][0][0]
        from aintercept_api.pgstore import OLDEST

        open_rows = got["open"]
        days = ((view or {}).get("recorded") or {}).get("retention", {}).get("days") if view else None
        return {
            "now": now.isoformat(),
            "freshness": {
                "newest_call_at": at_ns(newest),
                "newest_call_lag_seconds": ago(newest),
                "newest_load_at": load_at.isoformat() if load_at else None,
                "newest_load_lag_seconds": ago(load_at),
                "newest_record_at": at_ns(record_ns),
                "pods": pods,
            },
            "ingest": {
                "newest_listed": {"key": listed[0], "listed_at": listed[1].isoformat() if listed[1] else None}
                if listed
                else None,
                "oldest_unloaded": {
                    "key": unloaded[0],
                    "listed_at": unloaded[1].isoformat() if unloaded[1] else None,
                    "age_seconds": ago(unloaded[1]),
                }
                if unloaded
                else None,
                "unloaded": min(n_unloaded, COUNT_CAP),
                "unloaded_capped": n_unloaded > COUNT_CAP,
                "quarantined": got["quarantined"][0][0],
            },
            "refresh": {
                "dirty": {k: min(n, COUNT_CAP) for k, n in dirty.items()},
                "dirty_total": min(sum(dirty.values()), COUNT_CAP),
                "capped": sum(dirty.values()) > COUNT_CAP,
                "oldest_since": dirty_oldest.isoformat() if dirty_oldest else None,
                "oldest_age_seconds": ago(dirty_oldest),
            },
            "schema": {
                "version": version,
                "api_reads_from": OLDEST,
                "api_reads": version is not None and version >= OLDEST,
            },
            "retention": {"oldest_call_at": at_ns(oldest), "days": days},
            "open_calls": {
                "by_kind": {k: {"open": n, "stale": stale, "oldest_at": at_ns(o)} for k, n, stale, o in open_rows},
                "thresholds_seconds": {"http": HTTP_STALE_S, "websocket": WS_STALE_S},
                "capped": sum(r[1] for r in open_rows) > COUNT_CAP,
            },
        }

    def open_calls(
        self, since: str = "", until: str = "", group_by: str = "host,kind,path", limit: int = GROUP_CAP
    ) -> dict[str, Any]:
        """Calls with a start and no end, the pipeline's leak detector: the calls that started from
        `since` to `until` (UTC YYYY-MM-DDTHH:MM, or a date or hour; default the last hour; at most 24
        hours), not probes, grouped by `group_by` (comma-separated: host, kind, path (its first two
        segments, ids cut), pod (the observer that recorded its start)). Per group: started, ended,
        swept (closed by the open-call sweep: no end ever came), open, open_young (open under the
        threshold: maybe in flight), open_stale (open past it: 15 minutes for HTTP, 2 hours for a
        WebSocket turn), open_by_age, mean_ms of the ended ones, expected_in_flight (Little's law:
        calls started per second times their mean duration, what's open at any moment if nothing
        leaks) and leak_share ((open_stale + swept) / started). At most 200 groups, most open first."""
        now = self.clock()
        hi = _when(until) if until else now
        lo = _when(since) if since else hi - dt.timedelta(hours=1)
        if hi <= lo:
            raise ValueError("until is before since")
        if hi - lo > dt.timedelta(hours=OPEN_WINDOW_HOURS):
            raise Refused(f"at most {OPEN_WINDOW_HOURS} hours per call: split the window")
        dims = [d.strip() for d in group_by.split(",") if d.strip()]
        if not dims or len(set(dims)) != len(dims) or not set(dims) <= OPEN_DIMS.keys():
            raise ValueError(f"group_by is a comma-separated list of {', '.join(OPEN_DIMS)}")
        cap = min(max(int(limit), 1), GROUP_CAP)
        params = {
            "lo": int(lo.timestamp() * 1e9),
            "hi": int(hi.timestamp() * 1e9),
            "now": int(now.timestamp() * 1e9),
            "http": HTTP_STALE_S * 10**9,
            "ws": WS_STALE_S * 10**9,
            "cap": cap + 1,
        }
        select = pgsql.SQL(", ").join(pgsql.SQL(OPEN_DIMS[d] + " AS " + d) for d in dims)
        names = pgsql.SQL(", ").join(pgsql.Identifier(d) for d in dims)
        n = len(dims)  # most open first, then most started: the counts' positions after the dimensions
        order = pgsql.SQL(f"{n + 4} DESC, {n + 1} DESC, " + ", ".join(str(i + 1) for i in range(n)))
        grouped = pgsql.SQL(OPEN_GROUPS).format(select=select, names=names, order=order)
        totals = pgsql.SQL(OPEN_TOTALS)
        rows, (total,) = self._read([(grouped, params), (totals, params)])
        window_s = (hi - lo).total_seconds()
        groups = [
            dict(zip(dims, r[: len(dims)], strict=True)) | _open_counts(r[len(dims) :], window_s) for r in rows[:cap]
        ]
        return {
            "window": {"since": lo.isoformat(), "until": hi.isoformat()},
            "group_by": dims,
            "thresholds_seconds": {"http": HTTP_STALE_S, "websocket": WS_STALE_S},
            "groups": groups,
            "totals": _open_counts(total, window_s),
            "truncated": len(rows) > cap,
            "how_to_read": (
                "open_stale and swept calls never ended: a leak (a call the observer or the pipeline lost the end "
                "of). open_young above expected_in_flight means more calls are open than the traffic keeps in "
                "flight: ends arriving late, or being lost. A call's pod is the observer that recorded its start."
            ),
        }

    def observer_stats(self, at: str = "") -> dict[str, Any]:
        """Each observer pod's latest counters (its /stats, written to the object store every 60 s under
        observer-stats/): identity (outcomes by resolver, org only, credentials no resolver takes,
        recent failures: hint, client, route, status; never a token), the Interceptor (delivered,
        decided, failed, unparsed and why, answers not applied), recording (dropped records, the
        spool, the memory budget) and the path probe (each host's ok, mode and last status). `at`
        (UTC YYYY-MM-DDTHH:MM, default now) reads the summaries nearest before it, from the hour before.
        A pod with no summary for 5 minutes (or three of its intervals) is marked stale, not dropped.
        totals: the fresh pods' counts summed (ages and utilization their maximum). At most 50 pods."""
        when = _when(at) if at else self.clock()
        found, notes = self._summaries(when)
        pods: list[dict[str, Any]] = []
        totals: dict[str, Any] = {}
        for p in found:
            entry = {k: p[k] for k in ("pod", "at", "age_seconds", "stale", "interval_seconds")}
            if "error" in p:
                entry["error"] = p["error"]
            else:
                entry["stats"] = p["doc"].get("stats")
                entry["path_probe"] = p["doc"].get("path_probe")
                if not p["stale"]:
                    _accumulate(totals, p["doc"].get("stats") or {})
            pods.append(entry)
        return {
            "at": when.isoformat(),
            "pods": pods,
            "totals": totals,
            "stale_pods": sum(1 for p in pods if p["stale"]),
            "stale_after_seconds": STALE_S,
            "truncated": any("stopped at" in n for n in notes),
            "notes": notes,
        }

    def envoy_stats(self, prefix: str = "", at: str = "", pod: str = "") -> dict[str, Any]:
        """Each proxy pod's Envoy counters and gauges, as its observer read them from its own Envoy's
        admin endpoint (inside the pod) and wrote them to the object store every 60 s: only ext_proc.*
        (the observer's streams), each cluster's upstream_rq_* and upstream_cx_* (status classes,
        timeouts, resets, connect failures), and each listener's downstream_rq_* and downstream_cx_*
        (resets and timeouts: Envoy's response flags, counted). Filtered by a name `prefix` (e.g.
        "cluster.upstream_anthropic." or "http.ingress_https.ext_proc."), one `pod`, at `at` as
        observer_stats. totals sums the fresh pods. At most 50 pods and 5,000 stats."""
        when = _when(at) if at else self.clock()
        found, notes = self._summaries(when)
        pods: list[dict[str, Any]] = []
        totals: dict[str, float] = {}
        budget, cut = ENVOY_STAT_CAP, False
        for p in found:
            if pod and p["pod"] != pod:
                continue
            entry = {k: p[k] for k in ("pod", "at", "age_seconds", "stale")}
            envoy = (p.get("doc") or {}).get("envoy") or {}
            if p.get("error") or envoy.get("error"):
                entry["error"] = p.get("error") or envoy.get("error")
            stats = {k: v for k, v in sorted((envoy.get("stats") or {}).items()) if k.startswith(prefix)}
            if len(stats) > budget:
                stats, cut = dict(list(stats.items())[:budget]), True
            budget -= len(stats)
            entry["stats"] = stats
            if not p["stale"]:
                for k, v in stats.items():
                    if isinstance(v, int | float):
                        totals[k] = totals.get(k, 0) + v
            pods.append(entry)
        if cut:
            notes.append(f"stopped at {ENVOY_STAT_CAP} stats: narrow the prefix or name a pod")
        return {
            "at": when.isoformat(),
            "prefix": prefix,
            "pods": pods,
            "totals": totals,
            "truncated": cut or any("stopped at" in n for n in notes),
            "notes": notes,
        }

    def _summaries(self, when: dt.datetime) -> tuple[list[dict[str, Any]], list[str]]:
        """The newest observer summary per pod at or before `when`, from the hour before it: the keys
        <prefix>observer-stats/<date>/<hour>/<MMSS>-<pod>.json of when's hour up to it, and of the hour
        before after it. Each read; at most POD_CAP pods."""
        src = self._need_source()
        when = when.astimezone(dt.UTC).replace(microsecond=0)
        newest: dict[str, tuple[dt.datetime, str]] = {}
        notes: list[str] = []
        this_hour = when.replace(minute=0, second=0)
        for hour in (this_hour, this_hour - dt.timedelta(hours=1)):
            prefix = f"{self.prefix}observer-stats/{hour:%Y-%m-%d/%H}/"
            after = ""
            for _ in range(LIST_PAGES):
                page = src.list_keys(prefix, after, 1000)
                if not page:
                    break
                for key, _size in page:
                    m = SUMMARY_KEY.fullmatch(key[len(prefix) :])
                    if not m:
                        continue
                    t = hour.replace(minute=int(m[1][:2]), second=int(m[1][2:]))
                    if when - dt.timedelta(hours=1) < t <= when and (m[2] not in newest or newest[m[2]][0] < t):
                        newest[m[2]] = (t, key)
                after = page[-1][0]
            else:
                notes.append(f"stopped listing {prefix} at {LIST_PAGES * 1000} keys")
        pods = sorted(newest)
        if len(pods) > POD_CAP:
            notes.append(f"stopped at {POD_CAP} pods: name one with `pod` (envoy_stats)")
            pods = pods[:POD_CAP]
        if not pods:
            notes.append(
                f"no observer summaries in the hour before {when.isoformat()}: each observer writes one every 60 s "
                "under observer-stats/ (from the release that added them)"
            )
        out = []
        for name in pods:
            t, key = newest[name]
            entry: dict[str, Any] = {"pod": name, "at": t.isoformat(), "age_seconds": (when - t).total_seconds()}
            try:
                data = src.get(key, SUMMARY_BYTES)
                doc = json.loads(data)
                if not isinstance(doc, dict):
                    raise ValueError("not a JSON object")
                entry["doc"] = doc
            except ValueError as e:
                entry["error"], doc = f"summary unreadable: {e}", {}
            interval = doc.get("interval_seconds")
            entry["interval_seconds"] = interval
            limit = max(STALE_S, 3 * interval) if isinstance(interval, int | float) else STALE_S
            entry["stale"] = entry["age_seconds"] > limit
            out.append(entry)
        return out, notes

    def workloads(self, events_minutes: int = 60) -> dict[str, Any]:
        """Each component's pods (envoy with its observer, worker, api, certsvc, postgres): ready
        containers, restarts, each container's state, last termination (reason, e.g. OOMKilled; exit
        code; when), image and digest, and age; each Deployment's or StatefulSet's desired, ready and
        updated replicas and its rollout (the replica sets with pods: revision, images); the chart and
        app versions in force (config); and the namespace's warning events from the last
        `events_minutes` (at most 50). Read through the chart's read-only Role (get and list on pods,
        events, deployments, replicasets, statefulsets: api.mcp.enabled renders it). Never a pod's
        spec, env or logs. Outside Kubernetes it says it's unavailable."""
        if self.kube is None:
            return {
                "available": False,
                "note": (
                    "not running in Kubernetes with a ServiceAccount token: the chart mounts the API's, with its "
                    "read-only Role, when api.mcp.enabled is on"
                ),
            }
        k, now = self.kube, self.clock()
        selector = "app in (" + ",".join(COMPONENTS) + ")"
        pods = k.list("pods", limit="500", labelSelector=selector)
        deployments = k.list("deployments", limit="100")
        statefulsets = k.list("statefulsets", limit="100")
        replicasets = k.list("replicasets", limit="500")
        events = k.list("events", limit="500", fieldSelector="type=Warning")
        view, _ = self._view()
        components: dict[str, dict[str, Any]] = {}
        for kind, items in (("Deployment", deployments), ("StatefulSet", statefulsets)):
            for d in items:
                name = _get(d, "metadata", "name")
                if name not in COMPONENTS:
                    continue
                st = d.get("status") or {}
                components[name] = {
                    "name": name,
                    "kind": kind,
                    "desired": _get(d, "spec", "replicas"),
                    "ready": st.get("readyReplicas", 0),
                    "updated": st.get("updatedReplicas", 0),
                    "available": st.get("availableReplicas", 0),
                    "generation": _get(d, "metadata", "generation"),
                    "observed_generation": st.get("observedGeneration"),
                    "rollout": [],
                    "pods": [],
                }
        for rs in replicasets:
            owner = next(
                (o.get("name") for o in _get(rs, "metadata", "ownerReferences") or [] if o.get("kind") == "Deployment"),
                None,
            )
            if owner not in components or not (_get(rs, "status", "replicas") or 0):
                continue
            rev = (_get(rs, "metadata", "annotations") or {}).get("deployment.kubernetes.io/revision")
            components[owner]["rollout"].append(
                {
                    "revision": int(rev) if rev and rev.isdigit() else rev,
                    "images": [c.get("image") for c in _get(rs, "spec", "template", "spec", "containers") or []],
                    "replicas": _get(rs, "status", "replicas") or 0,
                    "ready": _get(rs, "status", "readyReplicas") or 0,
                }
            )
        for c in components.values():
            c["rollout"].sort(key=lambda r: str(r["revision"]).zfill(12), reverse=True)
        for p in pods:
            app = (_get(p, "metadata", "labels") or {}).get("app")
            if app not in COMPONENTS:
                continue
            comp = components.setdefault(app, {"name": app, "kind": None, "rollout": [], "pods": []})
            comp["pods"].append(_pod(p, now))
        warnings = []
        since = now - dt.timedelta(minutes=max(int(events_minutes), 1))
        for e in events:
            t = _time(e.get("lastTimestamp") or e.get("eventTime") or _get(e, "metadata", "creationTimestamp"))
            if e.get("type") != "Warning" or t is None or t < since:
                continue
            obj = e.get("involvedObject") or {}
            warnings.append(
                {
                    "at": t.isoformat(),
                    "reason": e.get("reason"),
                    "object": f"{obj.get('kind')}/{obj.get('name')}",
                    "count": e.get("count"),
                    "message": str(e.get("message") or "")[:300],
                }
            )
        warnings.sort(key=lambda w: str(w["at"]), reverse=True)
        return {
            "available": True,
            "namespace": k.namespace,
            "versions": {key: view.get(key) for key in ("release", "chart", "revision")} if view else None,
            "components": [components[n] for n in COMPONENTS if n in components],
            "warnings": warnings[:EVENT_CAP],
        }

    # --- what's covered ------------------------------------------------------------------------

    # --- Envoy's view, and one call across every stage (#170) ------------------------------------

    def envoy_log(
        self,
        since: str = "",
        until: str = "",
        host: str = "",
        path_prefix: str = "",
        status: str = "",
        response_flags: str = "",
        protocol: str = "",
        pod: str = "",
        listener: str = "",
        limit: int = ROW_CAP,
    ) -> dict[str, Any]:
        """Envoy's access-log lines, newest first: each proxy pod's observer writes them to the object
        store under envoy-log/ (every 60 s). The lines Envoy logged (at each request's end) from `since`
        to `until` (UTC YYYY-MM-DDTHH:MM, a date or an hour; default the last 15 minutes; at most 6
        hours), filtered by `host` (the :authority, exact), `path_prefix`, `status` (comma-separated
        codes or classes: "502,4xx"; 0: no response), `response_flags` (comma-separated codes such as
        "UC,URX", or "any"), `protocol` ("HTTP/1.1", "HTTP/2"), `pod` and `listener` (ingress_https,
        the transparent listener; ingress_override). Each line has the access log's fields only (start
        time, method, path without its query string, protocol, status, response flags, bytes received
        and sent, duration, the upstream's service time, x-forwarded-for, the downstream address, user
        agent, the client's own x-request-id, authority, upstream host), the id Envoy gave the request
        (envoy_id), listener and pod, and call_id: its calls row, found by envoy_id (none: the observer
        recorded no call for it). At most 500 lines, 300 objects and 64 MB read, then `truncated`."""
        now = self.clock()
        hi = _when(until) if until else now
        lo = _when(since) if since else hi - dt.timedelta(minutes=LOG_DEFAULT_MINUTES)
        if hi <= lo:
            raise ValueError("until is before since")
        if hi - lo > dt.timedelta(hours=LOG_WINDOW_HOURS):
            raise Refused(f"at most {LOG_WINDOW_HOURS} hours per call: split the window")
        statuses = _status_filter(status)
        flags = {f.strip().upper() for f in response_flags.split(",") if f.strip()}
        cap = min(max(int(limit), 1), ROW_CAP)

        def keep(line: dict[str, Any]) -> bool:
            end = _line_end(line)
            if end is None or not lo <= end < hi:
                return False
            if host and str(line.get("authority", "")).lower() != host.lower():
                return False
            if path_prefix and not str(line.get("path", "")).startswith(path_prefix):
                return False
            if protocol and str(line.get("protocol", "")).lower() != protocol.lower():
                return False
            if pod and line.get("pod") != pod:
                return False
            if listener and line.get("listener") != listener:
                return False
            if statuses is not None and not statuses(line.get("status")):
                return False
            if flags:
                have = {f for f in str(line.get("response_flags", "-")).split(",") if f and f != "-"}
                if not (have and ("ANY" in flags or have & flags)):
                    return False
            return True

        scan = self._envoy_lines(lo, hi + dt.timedelta(minutes=LOG_SLACK_MINUTES), pod, keep, cap)
        lines = scan["lines"]  # newest first
        notes = scan["notes"]
        if not lines and not scan["objects_read"]:
            notes.append(
                f"no access-log objects under {self.prefix}envoy-log/ for this window: each proxy pod's observer "
                "writes them every 60 s (from the release that added them), and the bucket's lifecycle expires "
                "them with the raw files"
            )
        self._name_calls(lines, notes)
        return {
            "window": {"since": lo.isoformat(), "until": hi.isoformat()},
            "lines": lines,
            "objects_read": scan["objects_read"],
            "bytes_read": scan["bytes_read"],
            "truncated": scan["truncated"],
            "notes": notes,
        }

    def _envoy_lines(
        self,
        lo: dt.datetime,
        hi: dt.datetime,
        pod: str,
        keep: Callable[[dict[str, Any]], bool],
        cap: int,
    ) -> dict[str, Any]:
        """The kept lines of the envoy-log objects written from lo to hi (by their key's time), of one pod or
        all, newest object first: at most cap lines, LOG_OBJECTS objects and LOG_BYTES decompressed. Each
        line cut to the allowlist."""
        src = self._need_source()
        keys: list[tuple[dt.datetime, str, int]] = []
        notes: list[str] = []
        hour = lo.replace(minute=0, second=0, microsecond=0)
        while hour < hi:
            prefix = f"{self.prefix}envoy-log/{hour:%Y-%m-%d/%H}/"
            after = ""
            for _ in range(LIST_PAGES):
                page = src.list_keys(prefix, after, 1000)
                if not page:
                    break
                for key, size in page:
                    m = LOG_KEY.fullmatch(key[len(prefix) :])
                    if not m or (pod and m[2] != pod):
                        continue
                    mmss = m[1]
                    t = hour.replace(minute=int(mmss[:2]), second=int(mmss[2:4]), microsecond=int(mmss[4:]) * 1000)
                    if lo <= t < hi:
                        keys.append((t, key, size))
                after = page[-1][0]
            else:
                notes.append(f"stopped listing {prefix} at {LIST_PAGES * 1000} keys: name a pod or narrow the window")
            hour += dt.timedelta(hours=1)
        keys.sort(reverse=True)
        lines: list[dict[str, Any]] = []
        read = nbytes = 0
        truncated = False
        for _t, key, _size in keys:
            if len(lines) >= cap:
                truncated = True
                break
            if read >= LOG_OBJECTS:
                truncated = True
                notes.append(f"stopped at {LOG_OBJECTS} objects: name a pod or narrow the window")
                break
            if nbytes >= LOG_BYTES:
                truncated = True
                notes.append(f"stopped at {LOG_BYTES} bytes read: name a pod or narrow the window")
                break
            try:
                data = src.get(key, OBJECT_BYTES)
                text = _ndjson(data)
            except ValueError as e:
                notes.append(f"{key}: unreadable ({e})")
                continue
            read += 1
            nbytes += sum(len(x) + 1 for x in text)
            for raw in text:
                try:
                    obj = json.loads(raw)
                except ValueError:
                    continue
                if not isinstance(obj, dict):
                    continue
                line = _log_line(obj)
                if keep(line):
                    lines.append(line)
        lines.sort(key=lambda x: _line_end(x) or lo, reverse=True)
        if len(lines) > cap:
            lines, truncated = lines[:cap], True
        return {"lines": lines, "objects_read": read, "bytes_read": nbytes, "truncated": truncated, "notes": notes}

    def _name_calls(self, lines: list[dict[str, Any]], notes: list[str]) -> None:
        """Each line's call_id: the calls row with its envoy_id, looked up within its time (calls.envoy_id
        isn't indexed; the start_ns range uses the BRIN index)."""
        ids = sorted({x["envoy_id"] for x in lines if x.get("envoy_id")})
        for x in lines:
            x["call_id"] = None
        if not ids or not self.dsn:
            return
        starts = [s for x in lines if (s := _time(x.get("start_time"))) is not None]
        params = {
            "ids": ids,
            "lo": int((min(starts) - dt.timedelta(minutes=1)).timestamp() * 1e9),
            "hi": int((max(starts) + dt.timedelta(minutes=1)).timestamp() * 1e9),
        }
        try:
            (rows,) = self._read([(NAME_CALLS, params)])
        except psycopg.errors.UndefinedColumn:
            notes.append("this database is before migration 0013: calls have no envoy_id yet")
            return
        by_id = {e: c for e, c in rows}
        for x in lines:
            x["call_id"] = by_id.get(x.get("envoy_id") or "")

    def trace_call(self, call_id: str = "", correlation_id: str = "") -> dict[str, Any]:
        """One call across every stage (`call_id`, or `correlation_id`: a WebSocket connection's, with its
        turns). Its calls row and whether it's open (stale past 15 minutes, 2 hours for a WebSocket),
        ended or swept; the observer's trail of it (calls.trail decoded: each phase, ms since its first
        row, end-of-stream flags, statuses, chunk counts and sizes; never a body or header value); the
        records the assembler wrote for it (call_start and call_end, identity and timing fields only:
        no bodies, header values, credentials' hashes or addresses), its raw file, member offset and
        length, and its rows counted by phase (raw_read with offset and length shows them); the
        call_start's own file and offset (searched in the observer pod's raw files around its start: at
        most 3 files); and Envoy's access-log line(s) for it, found by its envoy_id in its pod's
        envoy-log objects from its start to its end (an hour on, if open) plus 3 minutes: at most 300
        objects and 64 MB."""
        if bool(call_id) == bool(correlation_id):
            raise ValueError("name one of call_id or correlation_id")
        cid = call_id or correlation_id
        notes: list[str] = []
        row, turns = self._trace_row(cid, bool(correlation_id), notes)
        if row is None:
            raise ValueError(f"no call {cid!r} in calls (retention, or not loaded yet: pipeline_status)")
        now = self.clock()
        now_ns = int(now.timestamp() * 1e9)
        start_ns, end_ns = row.get("start_ns"), row.get("end_ns")
        state = "swept" if row.get("swept") else "ended" if end_ns is not None else "open"
        out: dict[str, Any] = {"call": row, "state": state}
        if state == "open" and start_ns is not None:
            limit = WS_STALE_S if row.get("transport") == "websocket" else HTTP_STALE_S
            out["age_seconds"] = round((now_ns - start_ns) / 1e9, 3)
            out["stale"] = out["age_seconds"] > limit
        pod = _pod_of(row)
        out["pod"] = pod
        out["trail"] = {"raw": row.get("trail"), "phases": decode_trail(row.get("trail") or "")}
        if not row.get("trail"):
            notes.append("no trail: calls stored before migration 0013 have none")
        records: dict[str, Any] = {"call_start": None, "call_end": None}
        raw: dict[str, Any] = {"member": None, "rows_by_phase": {}, "call_start": None}
        if row.get("raw_key") and row.get("raw_len"):
            raw["member"] = {"key": row["raw_key"], "offset": row["raw_offset"], "length": row["raw_len"]}
            data = self._need_source().get_range(row["raw_key"], int(row["raw_offset"]), int(row["raw_len"]))
            for line in _ndjson(data):
                self._member_line(line, row["call_id"], records, raw["rows_by_phase"])
        else:
            notes.append("no raw member: a call's rows are written with its end, so an open or swept call has none")
        if records["call_start"] is None and start_ns is not None and pod:
            found = self._find_start(pod, row["call_id"], int(start_ns))
            if found is not None:
                raw["call_start"] = {"key": found[0], "offset": found[1], "length": found[2]}
                records["call_start"] = found[3]
            else:
                notes.append(
                    f"no call_start record found in {pod}'s raw files around the start (at most {START_FILES} "
                    "files read): written in a file past them, expired, or never written"
                )
        out["records"], out["raw"] = records, raw
        out["envoy"] = {"lines": [], "objects_read": 0, "truncated": False}
        envoy_id = row.get("envoy_id")
        if not envoy_id:
            notes.append(
                "no envoy_id on the call (from before migration 0013, or an Envoy config without the id): "
                "envoy_log by time and path finds its line"
            )
        elif start_ns is not None and self.source is not None:
            lo = dt.datetime.fromtimestamp(start_ns / 1e9, dt.UTC) - dt.timedelta(minutes=1)
            last = end_ns if end_ns is not None else min(now_ns, start_ns + 3600 * 10**9)
            hi = dt.datetime.fromtimestamp(last / 1e9, dt.UTC) + dt.timedelta(minutes=LOG_SLACK_MINUTES)
            scan = self._envoy_lines(lo, hi, pod, lambda x: x.get("envoy_id") == envoy_id, 10)
            out["envoy"] = {k: scan[k] for k in ("lines", "objects_read", "truncated")}
            notes.extend(scan["notes"])
            if not scan["lines"] and not scan["truncated"]:
                notes.append(
                    "no access-log line with its envoy_id yet: Envoy logs a request when it ends, and the observer "
                    "writes the lines every 60 s"
                )
        if turns:
            out["turns"] = turns
        out["notes"] = notes
        out["how_to_read"] = (
            "Stages in order: Envoy's line (what Envoy served: status, flags, bytes, duration), the trail (what "
            "the observer saw, phase by phase), the records (what the assembler wrote), the calls row. A call "
            "Envoy logged with a status whose trail lacks h…/C, or whose row is open, lost its end in the observer "
            "or the pipeline. A response headers token with ! (end of stream) is a bodiless answer (204, 304)."
        )
        return out

    def _trace_row(self, cid: str, by_corr: bool, notes: list[str]) -> tuple[dict[str, Any] | None, list[Any]]:
        """The call's row (and a connection's turns): TRACE_COLUMNS, without envoy_id and trail on a database
        before migration 0013."""
        turn_ids = [f"{cid}#{n}" for n in range(1, TURN_CAP + 1)] if by_corr else []
        for cols in (TRACE_COLUMNS, [c for c in TRACE_COLUMNS if c not in ("envoy_id", "trail")]):
            q = pgsql.SQL("SELECT {} FROM calls WHERE call_id = %(id)s").format(
                pgsql.SQL(", ").join(pgsql.Identifier(c) for c in cols)
            )
            tq = (
                "SELECT call_id, ws_turn, start_ns, end_ns, status, swept FROM calls WHERE call_id = ANY(%(ids)s)"
                " ORDER BY ws_turn, call_id"
            )
            try:
                rows, trows = self._read([(q, {"id": cid}), (tq, {"ids": turn_ids})])
            except psycopg.errors.UndefinedColumn:
                notes.append("this database is before migration 0013: calls have no envoy_id or trail yet")
                continue
            row = {c: _jsonable(v) for c, v in zip(cols, rows[0], strict=True)} if rows else None
            turns = [
                dict(zip(("call_id", "ws_turn", "start_ns", "end_ns", "status", "swept"), r, strict=True))
                for r in trows
            ]
            return row, turns
        return None, []

    def _member_line(self, line: str, call_id: str, records: dict[str, Any], rows: dict[str, int]) -> None:
        """One line of the call's member: a record of the call (kept, allowlisted) or a row (counted by phase)."""
        try:
            obj = json.loads(line)
        except ValueError:
            return
        if not isinstance(obj, dict):
            return
        rec = obj.get("record")
        if isinstance(rec, dict):
            if rec.get("CallID") == call_id and rec.get("Kind") in ("call_start", "call_end", "ws_connection"):
                kind = "call_end" if rec["Kind"] == "ws_connection" else rec["Kind"]
                records[kind] = _record_view(rec)
            return
        phase = obj.get("phase")
        if isinstance(phase, str) and len(phase) <= 64:
            rows[phase] = rows.get(phase, 0) + 1

    def _find_start(self, pod: str, call_id: str, start_ns: int) -> tuple[str, int, int, dict[str, Any]] | None:
        """The call's call_start record in its pod's raw files: the file open at its start and those begun in
        the minute after it (a start is written at the request's end, or 10 s on for an upload): at most
        START_FILES, each read whole. Its key, its member's offset and length, and the record."""
        src = self._need_source()
        start = dt.datetime.fromtimestamp(start_ns / 1e9, dt.UTC)
        files: list[tuple[int, str]] = []
        hour = start.replace(minute=0, second=0, microsecond=0)
        for h in (hour - dt.timedelta(hours=1), hour, hour + dt.timedelta(hours=1)):
            prefix = f"{self.prefix}raw/{h:%Y-%m-%d/%H}/{pod}/"
            after = ""
            for _ in range(LIST_PAGES):
                page = src.list_keys(prefix, after, 1000)
                if not page:
                    break
                for key, size in page:
                    m = RAW_FILE.fullmatch(key[len(prefix) :])
                    if m and size <= OBJECT_BYTES:
                        files.append((int(m[1]), key))
                after = page[-1][0]
        files.sort()
        before = [f for f in files if f[0] <= start_ns]
        after_ = [f for f in files if start_ns < f[0] <= start_ns + START_AFTER_S * 10**9]
        candidates = (before[-1:] + after_)[:START_FILES]
        needle = json.dumps(call_id)
        for _ns, key in candidates:
            for off, length, lines in _members(src.get(key, OBJECT_BYTES)):
                for line in lines:
                    if not (line.startswith('{"record"') and "call_start" in line and needle in line):
                        continue  # a row, or another call's record: never parsed
                    try:
                        rec = json.loads(line).get("record")
                    except ValueError:
                        continue
                    if isinstance(rec, dict) and rec.get("Kind") == "call_start" and rec.get("CallID") == call_id:
                        return key, off, length, _record_view(rec)
        return None

    def catalog(self) -> dict[str, Any]:
        """The endpoint catalog this build runs (aintercept/internal/events/endpoints.json): every
        known endpoint, its channel and status (parsed, backlog, ignored, counted)."""
        return dict(json.loads(CATALOG.read_text()))


# pipeline_status's reads (docs/PIPELINE.md §6.4): each an index endpoint, a partial index's rows or
# a capped count, never a scan of calls or ingest_files (test_pipeline_status_reads_are_bounded).
PIPELINE_READS = {
    "newest_call": "SELECT max(start_ns) FROM calls WHERE NOT synthetic",
    "oldest_call": "SELECT min(start_ns) FROM calls WHERE NOT synthetic",
    "pods": "SELECT max(at), max(last_ns), count(*) FROM ingest_pods",
    "newest_listed": "SELECT key, listed_at FROM ingest_files ORDER BY key DESC LIMIT 1",
    "oldest_unloaded": (
        "SELECT key, listed_at FROM ingest_files WHERE loaded_at IS NULL AND quarantined_at IS NULL"
        " ORDER BY key LIMIT 1"
    ),
    "unloaded": (
        "SELECT count(*) FROM (SELECT 1 FROM ingest_files WHERE loaded_at IS NULL AND quarantined_at IS NULL"
        " LIMIT %(cap)s) u"
    ),
    "quarantined": "SELECT count(*) FROM ingest_files WHERE quarantined_at IS NOT NULL",
    "dirty": "SELECT kind, count(*) FROM (SELECT kind FROM dirty LIMIT %(cap)s) d GROUP BY kind ORDER BY kind",
    "dirty_oldest": "SELECT min(since) FROM dirty",
    "schema": "SELECT max(version_id) FROM goose_db_version",
    # The calls with a start and no end, by kind (the partial index on start_ns WHERE end_ns IS NULL).
    "open": (
        "SELECT kind, count(*), count(*) FILTER (WHERE %(now)s - start_ns > CASE WHEN transport = 'websocket'"
        " THEN %(ws)s ELSE %(http)s END), min(start_ns)"
        " FROM (SELECT kind, start_ns, transport FROM calls WHERE end_ns IS NULL AND start_ns IS NOT NULL"
        " AND NOT synthetic LIMIT %(cap)s) o GROUP BY kind ORDER BY kind"
    ),
}

# open_calls' dimensions: a call's host, kind, path (its first two segments, ids cut, as the skill's
# normalized path) and pod (the observer whose raw file holds its start: raw/<date>/<hour>/<pod>/…).
OPEN_DIMS = {
    "host": "coalesce(host, '')",
    "kind": "kind",
    "path": (
        "regexp_replace(coalesce(substring(split_part(path, '?', 1) from '^(/[^/]*(?:/[^/]*)?)'), ''),"
        " '[0-9a-f-]{20,}|[A-Za-z0-9_-]{24,}', '{id}', 'g')"
    ),
    "pod": "coalesce(split_part(substring(raw_key from 'raw/(.*)$'), '/', 3), '')",
}
AGE_BUCKETS = (("<1m", 0, 60), ("1-5m", 60, 300), ("5-15m", 300, 900), ("15m-1h", 900, 3600), ("1-6h", 3600, 21600))
_OPEN_COUNTS = (
    "count(*), count(*) FILTER (WHERE end_ns IS NOT NULL AND NOT swept), count(*) FILTER (WHERE swept),"
    " count(*) FILTER (WHERE end_ns IS NULL),"
    " count(*) FILTER (WHERE end_ns IS NULL AND %(now)s - start_ns >"
    " CASE WHEN transport = 'websocket' THEN %(ws)s ELSE %(http)s END),"
    " avg((end_ns - start_ns) / 1e6) FILTER (WHERE end_ns IS NOT NULL AND NOT swept), "
    + ", ".join(
        f"count(*) FILTER (WHERE end_ns IS NULL AND %(now)s - start_ns >= {lo}e9 AND %(now)s - start_ns < {hi}e9)"
        for _, lo, hi in AGE_BUCKETS
    )
    + f", count(*) FILTER (WHERE end_ns IS NULL AND %(now)s - start_ns >= {AGE_BUCKETS[-1][2]}e9)"
)
_OPEN_WINDOW = "WHERE start_ns >= %(lo)s AND start_ns < %(hi)s AND NOT synthetic"
# Constants only: the dimensions are OPEN_DIMS' fixed expressions, the values are parameters.
OPEN_GROUPS = (
    "WITH w AS (SELECT {select}, transport, start_ns, end_ns, swept FROM calls "  # noqa: S608
    + _OPEN_WINDOW
    + ") SELECT {names}, "
    + _OPEN_COUNTS
    + " FROM w GROUP BY {names} ORDER BY {order} LIMIT %(cap)s"
)
OPEN_TOTALS = "SELECT " + _OPEN_COUNTS + " FROM calls " + _OPEN_WINDOW  # noqa: S608

# An observer summary's name under its hour: <MMSS>-<pod>.json (the observer's StatsKey).
SUMMARY_KEY = re.compile(r"(\d{4})-([A-Za-z0-9][A-Za-z0-9._-]{0,252})\.json")

# An envoy-log object's name under its hour: <MMSSmmm>-<pod>.ndjson.gz (the observer's envoyLogKey).
LOG_KEY = re.compile(r"(\d{7})-([A-Za-z0-9][A-Za-z0-9._-]{0,252})\.ndjson\.gz")
# A raw file's name under its pod: <first member's Unix ns, 19 digits>-<seq>.ndjson.gz (records.RawKey).
RAW_FILE = re.compile(r"(\d{19})-\d+\.ndjson\.gz")

# An access-log line's fields as envoy_log returns them, deny by default: the stdout access log's fields
# (the observer's envoyLogLine), the request's Envoy id, the listener and the pod. Anything else an
# object holds is dropped here too.
ENVOY_LOG_FIELDS = (
    "start_time",
    "method",
    "path",
    "protocol",
    "status",
    "response_flags",
    "bytes_received",
    "bytes_sent",
    "duration_ms",
    "upstream_service_time",
    "x_forwarded_for",
    "downstream_remote_address",
    "user_agent",
    "x_request_id",
    "authority",
    "upstream_host",
    "envoy_id",
    "listener",
    "pod",
)

# trace_call's view of the calls row: identity, timing and outcome; no credential hash, address or
# client headers (sql reads those).
TRACE_COLUMNS = [
    "call_id",
    "correlation_id",
    "kind",
    "host",
    "method",
    "path",
    "status",
    "error",
    "transport",
    "ws_turn",
    "start_ns",
    "response_start_ns",
    "end_ns",
    "swept",
    "synthetic",
    "stream",
    "model",
    "stop_reason",
    "request_bytes",
    "response_bytes",
    "alias",
    "org_check",
    "raw_key",
    "raw_offset",
    "raw_len",
    "envoy_id",
    "trail",
]

# A line's call: its envoy_id within the lines' time (the BRIN index on start_ns bounds the read).
NAME_CALLS = (
    "SELECT envoy_id, call_id FROM calls WHERE envoy_id = ANY(%(ids)s) AND start_ns >= %(lo)s AND start_ns < %(hi)s"
)

# A record's fields trace_call returns, deny by default: the record's identity and its call's identity,
# timing and outcome. Never DetailJSON (what a call said, with bodies recorded), ClientJSON, ProviderJSON,
# ExtJSON, ToolUsesJSON (header values, product details), KeyHash, KeyHint or IP.
RECORD_FIELDS = ("Version", "RecordID", "Kind", "Instance", "CallID", "RoutingKey", "Bucket", "BatchID")
CALL_FIELDS = (
    "CallID",
    "CorrelationID",
    "SourceFile",
    "FirstFile",
    "WSTurn",
    "Transport",
    "StartNS",
    "ResponseStartNS",
    "EndNS",
    "Host",
    "Method",
    "Path",
    "Status",
    "Synthetic",
    "Error",
    "Model",
    "StopReason",
    "Stream",
    "InputTokens",
    "OutputTokens",
    "RequestBytes",
    "ResponseBytes",
    "Product",
    "Client",
    "ClientVersion",
    "HiddenKind",
    "Alias",
    "OrgCheck",
    "EnvoyID",
    "Trail",
)

# The trail's tokens (docs/PIPELINE.md §2.1, records/trail.go).
TRAIL_TOKEN = re.compile(r"([HBhbTCDW])(?::([a-z_]+))?(\d+)?(?:/(\d+))?(!)?@(\d+)(?:-(\d+))?")
TRAIL_PHASES = {
    "H": "request_headers",
    "B": "request_body",
    "h": "response_headers",
    "b": "response_body",
    "T": "websocket_turns",
    "C": "complete",
    "D": "disconnect",
    "W": "websocket_closed",
}


def decode_trail(trail: str) -> list[dict[str, Any]]:
    """A trail as phases: each one's name, time (ms since the call's first row), end-of-stream flag,
    status, chunks and bytes, and how a call that didn't complete ended (C or D's end)."""
    out: list[dict[str, Any]] = []
    for tok in trail.split():
        if m := re.fullmatch(r"\+(\d+)", tok):
            out.append({"more": int(m[1])})
            continue
        m = TRAIL_TOKEN.fullmatch(tok)
        if not m:
            out.append({"unparsed": tok[:64]})
            continue
        kind, end, n, size, eos, t0, t1 = m.groups()
        p: dict[str, Any] = {"phase": TRAIL_PHASES[kind]}
        if end is not None:
            p["end"] = end
        if kind == "h":
            p["status"] = int(n or 0)
        elif kind in "Bb":
            p["chunks"], p["bytes"] = int(n or 0), int(size or 0)
        elif kind == "T":
            p["turns"] = int(n or 0)
        p["at_ms"] = int(t0)
        if t1 is not None:
            p["last_ms"] = int(t1)
        if kind in "HBhb":
            p["end_of_stream"] = eos is not None
        out.append(p)
    return out


def _record_view(rec: Mapping[str, Any]) -> dict[str, Any]:
    out = {k: rec[k] for k in RECORD_FIELDS if k in rec}
    call = rec.get("Call")
    if isinstance(call, dict):
        out["Call"] = {k: call[k] for k in CALL_FIELDS if k in call}
    return out


def _log_line(obj: Mapping[str, Any]) -> dict[str, Any]:
    """A stored access-log line, cut to ENVOY_LOG_FIELDS, its path without a query string."""
    line = {k: obj.get(k) for k in ENVOY_LOG_FIELDS}
    if isinstance(line["path"], str):
        line["path"] = re.split(r"[?#]", line["path"], maxsplit=1)[0]
    return line


def _line_end(line: Mapping[str, Any]) -> dt.datetime | None:
    """When Envoy logged a line: its request's start plus its duration."""
    t = _time(line.get("start_time"))
    if t is None:
        return None
    d = line.get("duration_ms")
    return t + dt.timedelta(milliseconds=d if isinstance(d, int | float) else 0)


def _status_filter(spec: str) -> Callable[[Any], bool] | None:
    """status's filter: comma-separated codes (200, 0) or classes (5xx); None for no filter."""
    parts = [p.strip().lower() for p in spec.split(",") if p.strip()]
    if not parts:
        return None
    codes: set[int] = set()
    classes: set[int] = set()
    for p in parts:
        if re.fullmatch(r"\d{1,3}", p):
            codes.add(int(p))
        elif re.fullmatch(r"[1-5]xx", p):
            classes.add(int(p[0]))
        else:
            raise ValueError("status is comma-separated codes or classes, e.g. 502,4xx (0: no response)")
    return lambda s: isinstance(s, int) and (s in codes or (s >= 100 and s // 100 in classes))


def _pod_of(row: Mapping[str, Any]) -> str:
    """The observer pod that recorded a call: its raw file's (raw/<date>/<hour>/<pod>/…), else its
    correlation id's (<pod>-<stream>-<12 hex>)."""
    key = row.get("raw_key") or ""
    if m := re.search(r"raw/\d{4}-\d{2}-\d{2}/\d{2}/([^/]+)/", key):
        return m[1]
    if m := re.fullmatch(r"(.+)-\d+-[0-9a-f]{12}", str(row.get("correlation_id") or "")):
        return m[1]
    return ""


def _members(data: bytes) -> Iterator[tuple[int, int, list[str]]]:
    """A raw file's gzip members: each one's offset, length and lines."""
    if len(data) > OBJECT_BYTES:
        raise ValueError(f"object over {OBJECT_BYTES} bytes")
    off, total = 0, 0
    while off < len(data):
        d = zlib.decompressobj(zlib.MAX_WBITS | 16)
        out = d.decompress(data[off:], OBJECT_BYTES + 1 - total)
        total += len(out)
        if total > OBJECT_BYTES or not d.eof:
            raise ValueError(f"over {OBJECT_BYTES} bytes decompressed, or a member cut short")
        length = len(data) - off - len(d.unused_data)
        yield off, length, [ln for ln in out.decode("utf-8", "replace").splitlines() if ln.strip()]
        off += length


def _open_counts(r: Sequence[Any], window_s: float) -> dict[str, Any]:
    started, ended, swept, open_, stale, mean = r[:6]
    mean_ms = round(float(mean)) if mean is not None else None
    ages = dict(zip([b[0] for b in AGE_BUCKETS] + [">6h"], r[6:], strict=True))
    return {
        "started": started,
        "ended": ended,
        "swept": swept,
        "open": open_,
        "open_young": open_ - stale,
        "open_stale": stale,
        "open_by_age": {k: n for k, n in ages.items() if n},
        "mean_ms": mean_ms,
        "expected_in_flight": round(started / window_s * mean_ms / 1000, 6) if mean_ms is not None else None,
        "leak_share": round((stale + swept) / started, 4) if started else None,
    }


_MAXED = re.compile(r"(^|_)(age|utilization|peak)(_|$)|_seconds$")


def _accumulate(into: dict[str, Any], stats: Mapping[str, Any]) -> None:
    """Adds one pod's /stats into totals: counts summed, a true flag counted, ages, peaks and utilization
    their maximum; lists and text left out."""
    for k, v in stats.items():
        if isinstance(v, bool):
            into[k] = into.get(k, 0) + int(v)
        elif isinstance(v, int | float):
            cur = into.get(k)
            if not isinstance(cur, int | float):
                into[k] = v
            else:
                into[k] = max(cur, v) if _MAXED.search(k) else cur + v
        elif isinstance(v, Mapping):
            sub = into.setdefault(k, {})
            if isinstance(sub, dict):
                _accumulate(sub, v)


def _when(s: str) -> dt.datetime:
    """A UTC time: YYYY-MM-DD, YYYY-MM-DDTHH or YYYY-MM-DDTHH:MM."""
    for fmt in ("%Y-%m-%dT%H:%M", "%Y-%m-%dT%H", "%Y-%m-%d"):
        try:
            return dt.datetime.strptime(s, fmt).replace(tzinfo=dt.UTC)
        except ValueError:
            continue
    raise ValueError("a time is YYYY-MM-DD, YYYY-MM-DDTHH or YYYY-MM-DDTHH:MM (UTC)")


def _end_of(s: str) -> dt.datetime:
    """The end of the day, hour or minute s names."""
    unit = {10: dt.timedelta(days=1), 13: dt.timedelta(hours=1)}.get(len(s), dt.timedelta(minutes=1))
    return _when(s) + unit


def _flatten(v: Any, path: str, out: dict[str, Any]) -> None:
    """A view as {dotted path: value}: objects by key, a list of hosts by host (`allowlist[<host>]`)."""
    if isinstance(v, dict) and v:
        for k, x in v.items():
            _flatten(x, f"{path}.{k}" if path else str(k), out)
    elif isinstance(v, list) and v and all(isinstance(x, dict) and isinstance(x.get("host"), str) for x in v):
        for x in v:
            out[f"{path}[{x['host']}]"] = x
    else:
        out[path] = v


def _settings(row: Sequence[Any]) -> dict[str, Any]:
    """A config_history row's settings, flattened: the view less revision and rendered_at, the images and
    the schema version."""
    out: dict[str, Any] = {}
    view = row[8] if isinstance(row[8], dict) else {}
    _flatten({k: v for k, v in view.items() if k not in ("revision", "rendered_at")}, "", out)
    out.update({"images.aintercept": row[5], "images.api": row[6], "migration_version": row[7]})
    return out


def _diff(old: Mapping[str, Any], new: Mapping[str, Any]) -> dict[str, Any]:
    return {
        "added": {k: new[k] for k in new if k not in old},
        "removed": {k: old[k] for k in old if k not in new},
        "changed": {k: {"old": old[k], "new": new[k]} for k in new if k in old and old[k] != new[k]},
    }


def _get(v: Any, *path: str) -> Any:
    for p in path:
        v = v.get(p) if isinstance(v, dict) else None
    return v


def _time(s: Any) -> dt.datetime | None:
    if not isinstance(s, str) or not s:
        return None
    try:
        t = dt.datetime.fromisoformat(s)
    except ValueError:
        return None
    return t if t.tzinfo else t.replace(tzinfo=dt.UTC)


def _pod(p: Mapping[str, Any], now: dt.datetime) -> dict[str, Any]:
    """A pod's health, from its status only (never its spec: env values stay out)."""
    containers = []
    for c in _get(p, "status", "containerStatuses") or []:
        state = c.get("state") or {}
        s = next(iter(state), None)
        reason = (state.get(s) or {}).get("reason") if s else None
        last = (c.get("lastState") or {}).get("terminated")
        image_id = str(c.get("imageID") or "")
        containers.append(
            {
                "name": c.get("name"),
                "ready": bool(c.get("ready")),
                "restarts": c.get("restartCount", 0),
                "image": c.get("image"),
                "digest": image_id.split("@", 1)[1] if "@" in image_id else None,
                "state": f"{s}: {reason}" if s and reason else s,
                "last_termination": {
                    "reason": last.get("reason"),
                    "exit_code": last.get("exitCode"),
                    "finished_at": last.get("finishedAt"),
                }
                if last
                else None,
            }
        )
    created = _time(_get(p, "metadata", "creationTimestamp"))
    return {
        "name": _get(p, "metadata", "name"),
        "phase": _get(p, "status", "phase"),
        "ready": f"{sum(c['ready'] for c in containers)}/{len(containers)}",
        "restarts": sum(c["restarts"] or 0 for c in containers),
        "age_seconds": (now - created).total_seconds() if created else None,
        "containers": containers,
    }


class _SampleReader:
    """The schema samples of each UTC hour from start to end, in order, read as they're iterated (a
    caller that stops early reads no more). files counts the objects read."""

    def __init__(self, src: Source, prefix: str, start: dt.datetime, end: dt.datetime) -> None:
        self.src, self.prefix, self.start, self.end, self.files = src, prefix, start, end, 0

    def __iter__(self) -> Iterator[dict[str, Any]]:
        t = self.start
        while t <= self.end:
            prefix = f"{self.prefix}schema-samples/dt={t:%Y-%m-%d}/hour={t:%H}/"
            after = ""
            while page := self.src.list_keys(prefix, after, 1000):
                for k, size in page:
                    if size > OBJECT_BYTES:
                        continue
                    self.files += 1
                    for line in _ndjson(self.src.get(k, OBJECT_BYTES)):
                        try:
                            s = json.loads(line)
                        except ValueError:
                            continue
                        if isinstance(s, dict):
                            yield s
                after = page[-1][0]
            t += dt.timedelta(hours=1)


def _window(since: str, until: str) -> tuple[dt.datetime, dt.datetime]:
    start = _hour(since)
    end = _hour(until) if until else dt.datetime.now(dt.UTC).replace(minute=0, second=0, microsecond=0)
    if end < start:
        raise ValueError("until is before since")
    return start, end


def _segments(path: str) -> list[str]:
    return re.split(r"[?#]", path, maxsplit=1)[0].strip("/").split("/")


def _template_match(tmpl: list[str], segs: list[str]) -> bool:
    """A path's segments against a template's: "*" or "{name}" is one segment, a final "**" the rest."""
    for i, p in enumerate(tmpl):
        if p == "**" and i == len(tmpl) - 1:
            return True
        if i >= len(segs):
            return False
        one = p == "*" or (p.startswith("{") and p.endswith("}"))
        if (one and segs[i] == "") or (not one and p != segs[i]):
            return False
    return len(segs) == len(tmpl)


def _check_day(day: str) -> None:
    try:
        dt.date.fromisoformat(day)
    except ValueError as e:
        raise ValueError("day is YYYY-MM-DD") from e


def _hour(s: str) -> dt.datetime:
    try:
        return dt.datetime.strptime(s, "%Y-%m-%dT%H").replace(tzinfo=dt.UTC)
    except ValueError as e:
        raise ValueError("an hour is YYYY-MM-DDTHH (UTC)") from e


def _ndjson(data: bytes) -> list[str]:
    """A raw or sample file's lines: gzip members one after another, or plain NDJSON."""
    if len(data) > OBJECT_BYTES:
        raise ValueError(f"object over {OBJECT_BYTES} bytes: read a call's range (offset, length) instead")
    if data[:2] == b"\x1f\x8b":
        out = b""
        while data:
            d = zlib.decompressobj(zlib.MAX_WBITS | 16)
            out += d.decompress(data, OBJECT_BYTES + 1 - len(out))
            if len(out) > OBJECT_BYTES:
                raise ValueError(f"over {OBJECT_BYTES} bytes decompressed: read a call's range instead")
            data = d.unused_data
        data = out
    return [ln for ln in data.decode("utf-8", "replace").splitlines() if ln.strip()]


def _decorate(line: str) -> Any:
    """A raw line as JSON, with a recorded body decoded beside it when it's text, and long values cut."""
    if len(line) > LINE_BYTES * 4:
        return {"line_truncated": True, "start": line[:LINE_BYTES]}
    try:
        rec = json.loads(line)
    except ValueError:
        return {"unparsed": line[:LINE_BYTES]}
    b64 = rec.get("body_b64") if isinstance(rec, dict) else None
    if isinstance(b64, str) and b64:
        try:
            raw = base64.b64decode(b64)
            enc = str((rec.get("headers") or {}).get("content-encoding") or rec.get("content_encoding") or "").lower()
            if raw[:2] == b"\x1f\x8b" or enc == "gzip":
                raw = gzip.decompress(raw)
            elif enc == "deflate":
                raw = zlib.decompress(raw)
            text = raw.decode("utf-8")
            rec["body_text"] = text[:LINE_BYTES]
            if len(text) > LINE_BYTES:
                rec["body_text_truncated"] = True
            del rec["body_b64"]
        except (ValueError, UnicodeDecodeError, OSError, zlib.error):
            rec["body_note"] = "body_b64 left as is: binary, or an encoding this tool doesn't decode (br, zstd)"
    return rec


def _jsonable(v: Any) -> Any:
    if v is None or isinstance(v, bool | int | float | str):
        return v
    if isinstance(v, list | tuple):
        return [_jsonable(x) for x in v]
    if isinstance(v, dict):
        return {str(k): _jsonable(x) for k, x in v.items()}
    if isinstance(v, bytes):
        return base64.b64encode(v).decode()
    return str(v)


def explain(exc: BaseException) -> str | None:
    """What a caller should see for an expected failure, or None for an unexpected one (the SDK's
    generic error, details in the API's log). Never a credential or result data: an argument's
    problem, Postgres's error, the object store's status and error code, or which credential source
    failed."""
    if isinstance(exc, botocore.exceptions.ClientError):
        status = exc.response.get("ResponseMetadata", {}).get("HTTPStatusCode")
        code = exc.response.get("Error", {}).get("Code") or ""
        return f"object store: HTTP {status} {code}".strip()
    if isinstance(exc, (botocore.exceptions.NoCredentialsError, botocore.exceptions.CredentialRetrievalError)):
        return f"object store credentials: {exc}"
    if isinstance(exc, botocore.exceptions.BotoCoreError):
        return f"object store: {exc}"
    if isinstance(exc, KubeError):
        if exc.status in (401, 403):
            return (
                f"kubernetes: {exc} (the API reads its namespace through the chart's read-only Role, which "
                "api.mcp.enabled renders)"
            )
        return f"kubernetes: {exc}"
    if isinstance(exc, FileNotFoundError):
        return "no such object"
    if isinstance(exc, psycopg.errors.QueryCanceled):
        return (
            f"query canceled after {STATEMENT_TIMEOUT_MS} ms: narrow it (WHERE on an indexed time, LIMIT). "
            "On calls, add NOT synthetic to a start_ns range: the B-tree indexes on start_ns alone are partial"
        )
    if isinstance(exc, psycopg.Error):
        diag = exc.diag
        return f"postgres {diag.sqlstate or ''}: {diag.message_primary or str(exc).splitlines()[0]}".strip()
    if isinstance(exc, ValueError):
        return str(exc)
    return None


def _explained(f: Callable[..., dict[str, Any]]) -> Callable[..., dict[str, Any]]:
    """Run a tool, turning an expected failure into a ToolError the caller can read."""

    @functools.wraps(f)
    def run(*args: Any, **kwargs: Any) -> dict[str, Any]:
        try:
            return f(*args, **kwargs)
        except Exception as e:
            msg = explain(e)
            if msg is None:
                raise
            raise ToolError(msg) from e

    return run


class Guarded:
    """The object store as the tools see it: never the audit trail (<prefix>audit/: not read, listed or
    sized), never a write, and each object read noted on the running call's audit record."""

    def __init__(self, src: Source, prefix: str) -> None:
        self.src, self.hidden = src, f"{prefix}audit/"

    def _hidden(self, key: str) -> bool:
        # As a path, so raw/../audit/… (which a local directory would resolve) is the audit trail too.
        return posixpath.normpath("/" + key).lstrip("/").startswith(self.hidden) or key.startswith(self.hidden)

    def _check(self, key: str) -> None:
        if self._hidden(key):
            raise Refused("the audit trail isn't readable through MCP")

    def _note(self, key: str) -> None:
        if call := audit.CALL.get():
            call.read(key)

    def get_range(self, key: str, offset: int, length: int) -> bytes:
        self._check(key)
        self._note(key)
        return self.src.get_range(key, offset, length)

    def list_keys(self, prefix: str, after: str = "", limit: int = 1000) -> list[tuple[str, int]]:
        self._check(prefix)
        return [(k, n) for k, n in self.src.list_keys(prefix, after, limit) if not self._hidden(k)]

    def get(self, key: str, max_bytes: int | None = None) -> bytes:
        self._check(key)
        self._note(key)
        return self.src.get(key, max_bytes)

    def size(self, key: str) -> int:
        self._check(key)
        return self.src.size(key)

    def put(self, key: str, data: bytes) -> None:
        raise Refused("the MCP tools only read")


class Audit:
    """Where tool calls are audited (audit.py): the sink (None: auditing is off, a deployment's
    acknowledged choice), and whether a call whose record can't be spooled fails (fail_closed)."""

    def __init__(self, sink: audit.AuditSink | None, *, fail_closed: bool = False) -> None:
        self.sink, self.fail_closed = sink, fail_closed


class AuditedServer(MCPServer[Any]):
    """The MCP server, auditing every tool call (audit.py): one record when the call ends, whatever its
    outcome, an unknown tool or arguments that don't validate included. The record says who called,
    with what, and how much came back; never what."""

    def __init__(self, audited: Audit, **kwargs: Any) -> None:
        super().__init__(**kwargs)
        self.audited = audited

    async def call_tool(self, name: str, arguments: dict[str, Any], context: Context[Any, Any] | None = None) -> Any:
        if self.audited.sink is None:
            return await super().call_tool(name, arguments, context)
        request = _request_of(context)
        state = getattr(request, "state", None)
        call = audit.Call(query_id=str(getattr(state, "query_id", "") or ""))
        at, start = dt.datetime.now(dt.UTC), time.perf_counter()
        token = audit.CALL.set(call)
        try:
            result = await super().call_tool(name, arguments, context)
        except BaseException as e:
            self._record(name, arguments, context, request, call, at, start, error=e)
            raise
        finally:
            audit.CALL.reset(token)
        if not self._record(name, arguments, context, request, call, at, start, result=result):
            if self.audited.fail_closed:
                raise ToolError("the call's audit record couldn't be written, and this deployment fails closed")
        return result

    def _record(
        self,
        name: str,
        arguments: Mapping[str, Any],
        context: Context[Any, Any] | None,
        request: Any,
        call: audit.Call,
        at: dt.datetime,
        start: float,
        *,
        result: Any = None,
        error: BaseException | None = None,
    ) -> bool:
        """Writes the call's record (the stdout line, and the spool); False when the spool refused it."""
        args, cut = audit.arguments(arguments)
        state = getattr(request, "state", None)
        claims = getattr(state, "claims", None) or {}
        headers = getattr(request, "headers", None) or {}
        rc = _request_context(context)
        info = getattr(getattr(getattr(rc, "session", None), "client_params", None), "client_info", None)
        structured = getattr(result, "structured_content", None) if isinstance(result, CallToolResult) else None
        record: dict[str, Any] = {
            "at": at.isoformat(timespec="milliseconds"),
            "duration_ms": round((time.perf_counter() - start) * 1000, 1),
            "identity": str(getattr(state, "identity", "") or ""),
            "identity_claims": {k: claims[k] for k in ("iss", "aud", "sub", "identity_nonce") if k in claims},
            "session": {
                "mcp_session_id": headers.get("mcp-session-id"),
                "request_id": rc.request_id if rc is not None else None,
                "query_id": call.query_id,
            },
            "client": {
                "name": getattr(info, "name", None),
                "version": getattr(info, "version", None),
                "user_agent": headers.get("user-agent"),
            },
            "tool": name,
            "arguments": args,
            "arguments_truncated": cut,
            "outcome": _outcome(error),
            "result_size": audit.result_size(structured, _content_bytes(result)) if error is None else None,
            "objects_read": call.objects,
            "objects_read_count": call.objects_count,
        }
        sink = self.audited.sink
        spooled = sink.write(record) if sink is not None else False
        log.info("mcp tool call", extra={"fields": {**record, "spooled": spooled}})
        return spooled


def _request_context(context: Context[Any, Any] | None) -> Any:
    """The SDK's context of the request a tool call came in, or None (a call made outside a request)."""
    try:
        return context.request_context if context is not None else None
    except ValueError:
        return None


def _request_of(context: Context[Any, Any] | None) -> Any:
    """The HTTP request a tool call came in (its state: the query id, the verified identity and claims)."""
    return getattr(_request_context(context), "request", None)


def _content_bytes(result: Any) -> int:
    """The bytes a result sends back: its text content's (the structured content's JSON)."""
    if not isinstance(result, CallToolResult):
        return 0
    return sum(len(getattr(c, "text", "") or "") for c in result.content)


def _outcome(error: BaseException | None) -> dict[str, Any]:
    """ok, timeout (Postgres' statement timeout), refused (a limit, the busy cap, a key outside raw/),
    cancelled (the client went, or the API stopped) or error: the error's class and its first line.
    Never result data: Postgres's errors are their SQLSTATE and condition (their messages can quote a
    row's value), an unexpected error its class alone."""
    if error is None:
        return {"status": "ok"}
    root = error
    while isinstance(root, ToolError) and root.__cause__ is not None:
        root = root.__cause__
    if isinstance(root, asyncio.CancelledError):
        return {"status": "cancelled", "error": type(root).__name__}
    if isinstance(root, psycopg.errors.QueryCanceled):
        return {"status": "timeout", "error": type(root).__name__, "sqlstate": root.sqlstate}
    if isinstance(root, psycopg.Error):
        return {"status": "error", "error": type(root).__name__, "sqlstate": root.sqlstate}
    status = "refused" if isinstance(root, (Refused, TooLarge)) else "error"
    msg = str(root) if isinstance(root, ToolError) else explain(root)
    out: dict[str, Any] = {"status": status, "error": type(root).__name__}
    if msg:
        out["message"] = msg.splitlines()[0][:300]
    return out


def build_server(tools: Tools, audited: Audit | None = None) -> MCPServer[Any]:
    """The MCP server and its tools (each read-only), every call audited. An expected failure reaches
    the caller as a readable error (explain)."""
    server = AuditedServer(audited or Audit(None), name="aintercept", instructions=INSTRUCTIONS)

    @server.tool(description=Tools.sql.__doc__)
    @_explained
    def sql(query: str, row_cap: int = ROW_CAP) -> dict[str, Any]:
        return tools.sql(query, row_cap)

    @server.tool(description=Tools.schema.__doc__)
    @_explained
    def schema() -> dict[str, Any]:
        return tools.schema()

    @server.tool(description=Tools.raw_list.__doc__)
    @_explained
    def raw_list(day: str, hour: str = "", after: str = "", limit: int = LIST_CAP) -> dict[str, Any]:
        return tools.raw_list(day, hour, after, limit)

    @server.tool(description=Tools.raw_read.__doc__)
    @_explained
    def raw_read(
        key: str, correlation_id: str = "", offset: int = 0, length: int = 0, skip: int = 0, limit: int = LINE_CAP
    ) -> dict[str, Any]:
        return tools.raw_read(key, correlation_id, offset, length, skip, limit)

    @server.tool(description=Tools.schema_samples.__doc__)
    @_explained
    def schema_samples(
        since: str, until: str = "", host: str = "", path_contains: str = "", reason: str = "", limit: int = SAMPLE_CAP
    ) -> dict[str, Any]:
        return tools.schema_samples(since, until, host, path_contains, reason, limit)

    @server.tool(description=Tools.shape.__doc__)
    @_explained
    def shape(host: str, method: str, path_template: str, since: str, until: str = "") -> dict[str, Any]:
        return tools.shape(host, method, path_template, since, until)

    @server.tool(description=Tools.config.__doc__)
    @_explained
    def config() -> dict[str, Any]:
        return tools.config()

    @server.tool(description=Tools.config_history.__doc__)
    @_explained
    def config_history(since: str = "", until: str = "") -> dict[str, Any]:
        return tools.config_history(since, until)

    @server.tool(description=Tools.pipeline_status.__doc__)
    @_explained
    def pipeline_status() -> dict[str, Any]:
        return tools.pipeline_status()

    @server.tool(description=Tools.open_calls.__doc__)
    @_explained
    def open_calls(
        since: str = "", until: str = "", group_by: str = "host,kind,path", limit: int = GROUP_CAP
    ) -> dict[str, Any]:
        return tools.open_calls(since, until, group_by, limit)

    @server.tool(description=Tools.observer_stats.__doc__)
    @_explained
    def observer_stats(at: str = "") -> dict[str, Any]:
        return tools.observer_stats(at)

    @server.tool(description=Tools.envoy_stats.__doc__)
    @_explained
    def envoy_stats(prefix: str = "", at: str = "", pod: str = "") -> dict[str, Any]:
        return tools.envoy_stats(prefix, at, pod)

    @server.tool(description=Tools.envoy_log.__doc__)
    @_explained
    def envoy_log(
        since: str = "",
        until: str = "",
        host: str = "",
        path_prefix: str = "",
        status: str = "",
        response_flags: str = "",
        protocol: str = "",
        pod: str = "",
        listener: str = "",
        limit: int = ROW_CAP,
    ) -> dict[str, Any]:
        return tools.envoy_log(since, until, host, path_prefix, status, response_flags, protocol, pod, listener, limit)

    @server.tool(description=Tools.trace_call.__doc__)
    @_explained
    def trace_call(call_id: str = "", correlation_id: str = "") -> dict[str, Any]:
        return tools.trace_call(call_id, correlation_id)

    @server.tool(description=Tools.workloads.__doc__)
    @_explained
    def workloads(events_minutes: int = 60) -> dict[str, Any]:
        return tools.workloads(events_minutes)

    @server.tool(description=Tools.catalog.__doc__)
    @_explained
    def catalog() -> dict[str, Any]:
        return tools.catalog()

    return server


async def _unauthenticated(send: Send, message: bytes) -> None:
    body = b'{"error":{"code":"unauthenticated","message":"' + message + b'"}}'
    await send(
        {
            "type": "http.response.start",
            "status": 401,
            "headers": [(b"content-type", b"application/json"), (b"www-authenticate", b"Bearer")],
        }
    )
    await send({"type": "http.response.body", "body": body})


class DevToken:
    """With no identity-aware proxy (a laptop, a test stack): MCP requests carry
    `Authorization: Bearer <AINTERCEPT_MCP_DEV_TOKEN>`, compared in constant time. The audit trail's
    identity is then `dev-token`: it can't tell people apart."""

    def __init__(self, app: ASGIApp, token: str) -> None:
        if len(token) < 32:
            raise ValueError("AINTERCEPT_MCP_DEV_TOKEN must be at least 32 characters")
        self.app, self.expected = app, ("Bearer " + token).encode()

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] == "http":
            got = dict(scope.get("headers") or []).get(b"authorization", b"")
            if not hmac.compare_digest(got, self.expected):
                await _unauthenticated(send, b"A valid MCP token is required")
                return
            scope.setdefault("state", {})["identity"] = "dev-token"
        await self.app(scope, receive, send)


class McpAudience:
    """The MCP handler's own audience check (#139): the request's verified assertion (app.py's identity
    check, which verifies it for whichever route the request is dispatched to) must name one of /mcp's
    audiences. It's on the handler, so whatever reaches it, by any spelling of its path, is checked."""

    def __init__(self, app: ASGIApp, audiences: Sequence[str]) -> None:
        self.app, self.audiences = app, frozenset(audiences)

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] == "http":
            aud = ((scope.get("state") or {}).get("claims") or {}).get("aud")
            auds = {aud} if isinstance(aud, str) else set(aud) if isinstance(aud, list) else set()
            if not auds & self.audiences:
                await _unauthenticated(send, b"A valid identity assertion for /mcp is required")
                return
        await self.app(scope, receive, send)


def enabled(env: Mapping[str, str]) -> bool:
    return env.get("AINTERCEPT_MCP_ENABLED", "").strip().lower() in ("1", "true", "yes")
