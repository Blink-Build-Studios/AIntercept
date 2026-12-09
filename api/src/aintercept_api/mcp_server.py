"""The MCP server (docs/MCP.md): read-only tools over what a deployment has logged, for agents that look
for what changed and what isn't covered yet (.claude/skills/coverage-review). Off unless
AINTERCEPT_MCP_ENABLED.

Every tool reads; none writes. Who may call them is the API's own check, the identity-aware proxy's
signed assertion on every request (auth.py). A deployment behind Cloudflare Access serves MCP clients
through Access's managed OAuth, which forwards the same assertion. With no proxy, a development token
(AINTERCEPT_MCP_DEV_TOKEN) stands in for it; the app refuses to serve MCP with neither.
"""

from __future__ import annotations

import base64
import datetime as dt
import functools
import gzip
import hmac
import json
import pathlib
import re
import zlib
from collections.abc import Callable, Iterator, Mapping
from typing import Any

import botocore.exceptions
import psycopg
from mcp.server.mcpserver import MCPServer
from mcp.server.mcpserver.exceptions import ToolError
from starlette.types import ASGIApp, Receive, Scope, Send

from aintercept_api import person, shapes
from aintercept_api.objects import Source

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

CATALOG = pathlib.Path(__file__).with_name("endpoints.json")

INSTRUCTIONS = """Read-only access to an AIntercept deployment's logged traffic: Postgres (`sql`, `schema`),
the observers' raw files (`raw_list`, `raw_read`), the structure-only samples of traffic it doesn't
recognize (`schema_samples`, and `shape`: an endpoint's samples merged into a schema definition) and
the endpoint catalog (`catalog`). Start with `schema`: its table and column comments say what each
one means, which tables are facts and which are rollups, and which columns are indexed. Times are Unix
nanoseconds (start_ns, end_ns). Calls are `calls` rows; a call's wire records are its raw file's
lines (`calls.raw_key`, `raw_offset`, `raw_len`; `raw_read` with `correlation_id`). A time window on
`calls` needs `NOT synthetic` beside its `start_ns` range (`WHERE start_ns >= … AND NOT synthetic`):
the B-tree indexes on start_ns alone are partial, and without it the query scans the table and times
out. Bound it with bigints (`(extract(epoch FROM now() - interval '1 hour') * 1e9)::bigint`): a
numeric or float bound uses no index. For totals over a long window, read the rollups (`cred_days`,
`cred_hours`, `account_days`, `sessions`) rather than `calls`. Results can include identifiers and,
where the deployment records bodies, conversation content: keep them out of anything you publish."""


class Tools:
    """The tools' implementations, apart from the MCP plumbing so they test directly."""

    def __init__(self, dsn: str, source: Source | None, prefix: str) -> None:
        self.dsn, self.source, self.prefix = dsn, source, prefix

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
        with psycopg.connect(self.dsn, autocommit=True) as conn:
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
        if not key.startswith(f"{self.prefix}raw/"):
            raise ValueError(f"key must be a raw file (under {self.prefix}raw/)")
        src = self._need_source()
        data = src.get_range(key, int(offset), int(length)) if length else src.get(key)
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
            raise ValueError(f"at most {WINDOW_DAYS} days per call: split the window")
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

    # --- what's covered ------------------------------------------------------------------------

    def catalog(self) -> dict[str, Any]:
        """The endpoint catalog this build runs (aintercept/internal/events/endpoints.json): every
        known endpoint, its channel and status (parsed, backlog, ignored, counted)."""
        return dict(json.loads(CATALOG.read_text()))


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
                    for line in _ndjson(self.src.get(k)):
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


def build_server(tools: Tools) -> MCPServer[Any]:
    """The MCP server and its tools (each read-only). An expected failure reaches the caller as a
    readable error (explain)."""
    server: MCPServer[Any] = MCPServer(name="aintercept", instructions=INSTRUCTIONS)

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

    @server.tool(description=Tools.catalog.__doc__)
    @_explained
    def catalog() -> dict[str, Any]:
        return tools.catalog()

    return server


class DevToken:
    """With no identity-aware proxy (a laptop, a test stack): MCP requests carry
    `Authorization: Bearer <AINTERCEPT_MCP_DEV_TOKEN>`, compared in constant time."""

    def __init__(self, app: ASGIApp, token: str) -> None:
        if len(token) < 32:
            raise ValueError("AINTERCEPT_MCP_DEV_TOKEN must be at least 32 characters")
        self.app, self.expected = app, ("Bearer " + token).encode()

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] == "http":
            got = dict(scope.get("headers") or []).get(b"authorization", b"")
            if not hmac.compare_digest(got, self.expected):
                body = b'{"error":{"code":"unauthenticated","message":"A valid MCP token is required"}}'
                await send(
                    {
                        "type": "http.response.start",
                        "status": 401,
                        "headers": [(b"content-type", b"application/json"), (b"www-authenticate", b"Bearer")],
                    }
                )
                await send({"type": "http.response.body", "body": body})
                return
        await self.app(scope, receive, send)


def enabled(env: Mapping[str, str]) -> bool:
    return env.get("AINTERCEPT_MCP_ENABLED", "").strip().lower() in ("1", "true", "yes")
