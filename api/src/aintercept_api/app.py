import base64
import contextlib
import hashlib
import logging
import os
import pathlib
import re
import tempfile
import time
import uuid
from collections.abc import AsyncIterator, Awaitable, Callable, Mapping
from datetime import UTC, datetime
from typing import Any

from fastapi import FastAPI, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import FileResponse, JSONResponse, Response
from starlette.concurrency import run_in_threadpool
from starlette.exceptions import HTTPException as StarletteHTTPException
from starlette.routing import BaseRoute, Match, Route
from starlette.types import Scope

from aintercept_api.audit import AuditSink, pod_name
from aintercept_api.auth import OPEN_PATHS, AuthError, KeysUnavailable, Verifier, identity, verifier_from_env
from aintercept_api.models.common import ErrorBody, ErrorResponse
from aintercept_api.pages import PageStore
from aintercept_api.routers import attribution, people, requests, sessions, status

log = logging.getLogger("aintercept_api")

# api/src/aintercept_api/app.py -> the repository root.
REPO_ROOT = pathlib.Path(__file__).resolve().parents[3]
# The observer's local directory (make up), where the drawer reads raw files from by default.
DEFAULT_DATA_DIR = REPO_ROOT / "data" / "telemetry"

# Every route can answer with this shape; it is in the OpenAPI spec, so the UI's
# error states are typed from the contract like everything else.
ERROR_RESPONSES: dict[int | str, dict[str, Any]] = {500: {"model": ErrorResponse, "description": "Query failed"}}


def error_response(status: int, code: str, message: str, query_id: str) -> JSONResponse:
    body = ErrorResponse(error=ErrorBody(code=code, message=message, queryId=query_id))
    return JSONResponse(status_code=status, content=body.model_dump(), headers={"X-Query-Id": query_id})


def pg_store_from_env(env: Mapping[str, str]) -> Any:
    """The Postgres read path (pgstore.py, docs/PIPELINE.md §6): the API login's DSN from
    AINTERCEPT_PG_DSN, or the file AINTERCEPT_PG_DSN_FILE names (the mounted Secret); the calls' raw
    members from the observers' raw files, in a local directory (AINTERCEPT_BUCKETS_DIR) or the bucket
    (AINTERCEPT_S3_BUCKET, _REGION, _ENDPOINT, _PREFIX; credentials from the AWS SDK's chain)."""
    from aintercept_api.objects import LocalSource, S3Source, Source
    from aintercept_api.pgstore import PgStore

    dsn = env.get("AINTERCEPT_PG_DSN") or ""
    if not dsn and env.get("AINTERCEPT_PG_DSN_FILE"):
        dsn = pathlib.Path(env["AINTERCEPT_PG_DSN_FILE"]).read_text().strip()
    if not dsn:
        raise ValueError(
            "the API reads Postgres and has no URL for it: set AINTERCEPT_PG_DSN (the API login's DSN)"
            " or AINTERCEPT_PG_DSN_FILE (a file holding it)"
        )
    source: Source
    if env.get("AINTERCEPT_S3_BUCKET"):
        source = S3Source(
            env["AINTERCEPT_S3_BUCKET"], env["AINTERCEPT_S3_REGION"], endpoint=env.get("AINTERCEPT_S3_ENDPOINT")
        )
    else:
        source = LocalSource(pathlib.Path(env.get("AINTERCEPT_BUCKETS_DIR") or DEFAULT_DATA_DIR))
    prefix = env.get("AINTERCEPT_S3_PREFIX", "").strip("/")
    return PgStore(dsn, source=source, prefix=prefix + "/" if prefix else "")


def create_app(
    store: PageStore | None = None,
    clock: Callable[[], datetime] | None = None,
    query_id: Callable[[], str] | None = None,
    auth: Verifier | None = None,
    ui_dir: pathlib.Path | None = None,
    mcp_env: Mapping[str, str] | None = None,
) -> FastAPI:
    """Build the app. Tests pass their own store, a frozen clock and fixed query
    ids so generated samples are deterministic.

    auth (default: from AINTERCEPT_AUTH_*) verifies an identity-aware proxy's
    assertion on every request (auth.py). ui_dir (default: AINTERCEPT_UI_DIR)
    is a built UI to serve at /, beside /api/v1, so one Service serves both."""
    auth = auth or verifier_from_env()
    if ui_dir is None and os.environ.get("AINTERCEPT_UI_DIR"):
        ui_dir = pathlib.Path(os.environ["AINTERCEPT_UI_DIR"])
    # operationId = the route function's name (e.g. get_status): readable in the
    # generated TypeScript and used to name sample folders.
    # Serving the UI means a deployment, not a laptop: no interactive API explorer
    # (/docs, /redoc, /openapi.json) there. The contract is generated from the
    # models (make regen), not fetched from the app.
    explorer = ui_dir is None
    app = FastAPI(
        title="aintercept API",
        version="0.1.0",
        generate_unique_id_function=lambda route: route.name,
        docs_url="/docs" if explorer else None,
        redoc_url="/redoc" if explorer else None,
        openapi_url="/openapi.json" if explorer else None,
    )
    if store is None:
        # Postgres (docs/PIPELINE.md §6), with the calls' raw members from the object store or the
        # observer's local directory. It refuses to start without a DSN; on a database at a schema
        # version it doesn't read it starts unready (schema_ready).
        try:
            store = pg_store_from_env(os.environ)
        except Exception as e:
            log.critical("the API can't start", extra={"fields": {"reason": str(e)}})
            raise
    app.state.store = store
    # The providers whose admin directory the observers have (the chart's observer.identityDirectory): it
    # names the person behind each API key (/attribution's directories).
    app.state.directories = frozenset(
        p.strip() for p in os.environ.get("AINTERCEPT_DIRECTORIES", "").split(",") if p.strip()
    )
    app.state.clock = clock or (lambda: datetime.now(UTC))
    app.state.query_id = query_id or (lambda: f"q_{uuid.uuid4().hex[:12]}")
    log.info("store ready", extra={"fields": {"store": type(app.state.store).__name__}})

    @app.middleware("http")
    async def schema_ready(request: Request, call_next: Callable[[Request], Awaitable[Response]]) -> Response:
        """/api/* answers 503 until the database is at a schema version this build reads (PgStore.ready):
        an upgrade's new pods wait for the workers to migrate it, and a pod whose database they reset
        waits for the schema. /api/v1/status is the readiness probe, so the pod is out of the Service
        meanwhile."""
        ready = getattr(request.app.state.store, "ready", None)
        if ready is not None and request.url.path.startswith("/api/") and not await run_in_threadpool(ready):
            msg = "The database isn't at a schema version this build reads yet"
            return error_response(503, "schema_not_ready", msg, request.state.query_id)
        return await call_next(request)

    templates: list[tuple[re.Pattern[str], str]] = []

    def route_template(path: str) -> str | None:
        """The matched route as a template (/api/v1/people/{personId}), for
        grouping log lines; None when no route matches."""
        if not templates:
            for t in app.openapi()["paths"]:
                templates.append((re.compile(re.sub(r"\{[^}]+\}", "[^/]+", t) + "$"), t))
        return next((t for rx, t in templates if rx.match(path)), None)

    if auth is not None:
        # Inside request_log (registered after it, so it wraps this): refusals
        # are logged, and the verified identity goes on the request's line.
        @app.middleware("http")
        async def require_identity(request: Request, call_next: Callable[[Request], Awaitable[Response]]) -> Response:
            if request.url.path in OPEN_PATHS:
                return await call_next(request)
            qid = request.state.query_id
            # The MCP handler takes /mcp's audience and every other route the UI's (#139): decided by
            # the route the router will dispatch to, never the path's spelling, so /mcp/, //mcp, /%6dcp
            # or /MCP reach MCP with its audience or not at all.
            route = dispatched(request.app, request.scope)
            for_mcp = route is not None and route is getattr(request.app.state, "mcp_route", None)
            try:
                claims = await run_in_threadpool(auth.verify, request.headers, mcp=for_mcp)
            except KeysUnavailable as e:
                log.warning("identity keys unavailable", extra={"fields": {"queryId": qid, "error": str(e)}})
                return error_response(503, "identity_unavailable", "The identity provider's keys can't be fetched", qid)
            except AuthError as e:
                request.state.auth_error = str(e)
                return error_response(401, "unauthenticated", "A valid identity assertion is required", qid)
            request.state.identity = identity(claims)
            request.state.claims = claims  # the MCP handler's audience check and audit record read them
            return await call_next(request)

        fields = {"header": auth.config.header, "audience": auth.config.audience}
        if auth.config.mcp_audience:
            fields["mcpAudience"] = auth.config.mcp_audience
        log.info("identity verification on", extra={"fields": fields})
        if auth.config.issuer is None:
            log.warning("identity verification without an issuer check: set AINTERCEPT_AUTH_ISSUER")

    @app.middleware("http")
    async def request_log(request: Request, call_next: Callable[[Request], Awaitable[Response]]) -> Response:
        """Exactly one structured line per request, failures included, keyed by
        the query id that the X-Query-Id header and error bodies also carry."""
        qid = request.state.query_id = request.app.state.query_id()
        start = time.perf_counter()
        try:
            response = await call_next(request)
        except Exception:
            log.exception("query failed", extra={"fields": {"queryId": qid, "path": request.url.path}})
            response = error_response(500, "internal", "Query failed", qid)
        fields = {
            "queryId": qid,
            "method": request.method,
            "path": request.url.path,
            "route": route_template(request.url.path),
            "status": response.status_code,
            "ms": round((time.perf_counter() - start) * 1000, 1),
        }
        # Who asked (the verified assertion), so access to per-person data is attributable.
        if who := getattr(request.state, "identity", None):
            fields["identity"] = who
        if why := getattr(request.state, "auth_error", None):
            fields["authError"] = why
        log.log(logging.ERROR if response.status_code >= 500 else logging.INFO, "request", extra={"fields": fields})
        response.headers["X-Query-Id"] = qid
        # Every response: never sniffed, never sent as a referrer. API data is
        # per-person: no browser or intermediate cache keeps it.
        response.headers.setdefault("X-Content-Type-Options", "nosniff")
        response.headers.setdefault("Referrer-Policy", "no-referrer")
        if request.url.path.startswith("/api/"):
            response.headers.setdefault("Cache-Control", "no-store")
        return response

    @app.exception_handler(RequestValidationError)
    async def invalid_request(request: Request, exc: RequestValidationError) -> JSONResponse:
        """Bad parameters use the same ErrorResponse shape as every other error."""
        problems = "; ".join(f"{'.'.join(str(x) for x in e['loc'])}: {e['msg']}" for e in exc.errors())
        return error_response(422, "invalid_request", problems, request.state.query_id)

    @app.exception_handler(StarletteHTTPException)
    async def http_error(request: Request, exc: StarletteHTTPException) -> JSONResponse:
        """404s and other HTTP errors use the same ErrorResponse shape."""
        qid = request.state.query_id
        return error_response(exc.status_code, f"http_{exc.status_code}", str(exc.detail), qid)

    @app.get("/healthz", include_in_schema=False)
    def healthz() -> Response:
        """The liveness probe: the process answers, whatever the database holds."""
        return Response("ok\n", media_type="text/plain")

    app.include_router(status.router, prefix="/api/v1", responses=ERROR_RESPONSES)
    app.include_router(people.router, prefix="/api/v1", responses=ERROR_RESPONSES)
    app.include_router(sessions.router, prefix="/api/v1", responses=ERROR_RESPONSES)
    app.include_router(requests.router, prefix="/api/v1", responses=ERROR_RESPONSES)
    app.include_router(attribution.router, prefix="/api/v1", responses=ERROR_RESPONSES)
    if mcp_env is None:
        mcp_env = os.environ
    from aintercept_api import mcp_server

    if mcp_server.enabled(mcp_env):
        mount_mcp(app, mcp_env, auth=auth)
    if ui_dir is not None:
        mount_ui(app, ui_dir)
    return app


def dispatched(app: FastAPI, scope: Scope) -> BaseRoute | None:
    """The route the router will dispatch a request to, by the router's own matching: the first full
    match, else the first partial one (a method it doesn't allow: that route answers 405)."""
    partial = None
    for route in app.router.routes:
        match, _ = route.matches(scope)
        if match is Match.FULL:
            return route
        if match is Match.PARTIAL and partial is None:
            partial = route
    return partial


def mount_mcp(app: FastAPI, env: Mapping[str, str], *, auth: Verifier | None) -> None:
    """The MCP server at /mcp (mcp_server.py, docs/MCP.md): read-only tools over the store's Postgres
    and object store. It's behind the same identity check as every route (auth.py), with /mcp's own
    audience when AINTERCEPT_MCP_AUDIENCE is set; with none, a development token. Refuses to start with
    neither, or with both (one way in, not two). Every tool call is audited (audit.py) unless
    AINTERCEPT_MCP_AUDIT_ENABLED=false, which needs AINTERCEPT_MCP_AUDIT_ACKNOWLEDGE_NO_AUDIT=true."""
    from mcp.server.transport_security import TransportSecuritySettings

    from aintercept_api import mcp_server

    has_auth = auth is not None

    store = app.state.store
    dsn = getattr(store, "dsn", None)
    if not dsn:
        raise ValueError("AINTERCEPT_MCP_ENABLED needs the Postgres store (AINTERCEPT_PG_DSN)")
    dev = env.get("AINTERCEPT_MCP_DEV_TOKEN", "").strip()
    if has_auth and dev:
        raise ValueError("AINTERCEPT_MCP_DEV_TOKEN is for a stack with no identity verification: unset it")
    if not has_auth and not dev:
        raise ValueError(
            "AINTERCEPT_MCP_ENABLED serves every row and raw file: it needs identity verification"
            " (AINTERCEPT_AUTH_*) or, with no identity-aware proxy, AINTERCEPT_MCP_DEV_TOKEN"
        )
    from aintercept_api.kube import Kube

    view = env.get("AINTERCEPT_CONFIG_VIEW", "").strip()
    concurrency = env.get("AINTERCEPT_MCP_SQL_CONCURRENCY", "").strip() or str(mcp_server.SQL_CONCURRENCY)
    if not concurrency.isdigit() or int(concurrency) < 1:
        raise ValueError("AINTERCEPT_MCP_SQL_CONCURRENCY is a whole number, at least 1")
    source, prefix = getattr(store, "source", None), getattr(store, "prefix", "")
    tools = mcp_server.Tools(
        dsn,
        source,
        prefix,
        config_view=pathlib.Path(view) if view else None,
        kube=Kube.from_env(env),
        sql_concurrency=int(concurrency),
    )
    sink = app.state.mcp_audit = audit_sink(env, source, prefix)
    audited = mcp_server.Audit(sink, fail_closed=_true(env.get("AINTERCEPT_MCP_AUDIT_FAIL_CLOSED")))
    server = mcp_server.build_server(tools, audited)
    endpoint = server.streamable_http_app(
        streamable_http_path="/mcp",
        stateless_http=True,
        json_response=True,
        transport_security=TransportSecuritySettings(enable_dns_rebinding_protection=False),
    )
    handler: Any
    if auth is not None:
        handler = mcp_server.McpAudience(endpoint, auth.config.mcp_audiences)
    else:
        handler = mcp_server.DevToken(endpoint, dev)
    route = Route("/mcp", endpoint=handler, methods=["GET", "POST", "DELETE"])
    app.router.routes.append(route)
    app.state.mcp_route = route  # the identity check gives this route, and only it, /mcp's audience

    outer = app.router.lifespan_context

    @contextlib.asynccontextmanager
    async def lifespan(a: Any) -> AsyncIterator[Any]:
        if sink is not None:
            sink.start()
        try:
            async with outer(a) as state, server.session_manager.run():
                yield state
        finally:
            if sink is not None:  # what's spooled goes to the store before the pod goes
                await run_in_threadpool(sink.close)

    app.router.lifespan_context = lifespan
    fields = {
        "auth": "identity" if has_auth else "dev token",
        "sqlConcurrency": tools.sql_concurrency,
        "audit": "on" if sink is not None else "off",
    }
    log.info("MCP server on /mcp", extra={"fields": fields})


def _true(v: str | None) -> bool:
    return (v or "").strip().lower() in ("1", "true", "yes")


def audit_sink(env: Mapping[str, str], source: Any, prefix: str) -> AuditSink | None:
    """The MCP audit trail's sink (audit.py): the object store, under <prefix>audit/mcp/, through a
    local spool (AINTERCEPT_MCP_AUDIT_SPOOL; default a new temporary directory). None when auditing is
    off: AINTERCEPT_MCP_AUDIT_ENABLED=false, which a deployment has to acknowledge
    (AINTERCEPT_MCP_AUDIT_ACKNOWLEDGE_NO_AUDIT=true)."""
    if env.get("AINTERCEPT_MCP_AUDIT_ENABLED", "true").strip().lower() in ("0", "false", "no", "off"):
        if not _true(env.get("AINTERCEPT_MCP_AUDIT_ACKNOWLEDGE_NO_AUDIT")):
            raise ValueError(
                "AINTERCEPT_MCP_AUDIT_ENABLED=false leaves no record of who ran what through MCP: set"
                " AINTERCEPT_MCP_AUDIT_ACKNOWLEDGE_NO_AUDIT=true to run without it"
            )
        log.warning("MCP tool calls are NOT audited (AINTERCEPT_MCP_AUDIT_ENABLED=false, acknowledged)")
        return None
    if source is None:
        raise ValueError("the MCP audit trail goes to the object store: the API has none configured")
    spool = env.get("AINTERCEPT_MCP_AUDIT_SPOOL", "").strip()
    where = pathlib.Path(spool) if spool else pathlib.Path(tempfile.mkdtemp(prefix="aintercept-mcp-audit-"))
    return AuditSink(source, prefix, where, pod=pod_name(env if "HOSTNAME" in env else os.environ))


def mount_ui(app: FastAPI, ui_dir: pathlib.Path) -> None:
    """Serve the built UI (`vite build`'s dist/) at /: its files as they are,
    and index.html for every other path (the UI routes on the client). /api/*
    is never the UI: an unknown API path is a JSON 404."""
    root = ui_dir.resolve()
    index = root / "index.html"
    if not index.is_file():
        raise ValueError(f"AINTERCEPT_UI_DIR {ui_dir} has no index.html")
    headers = {"Content-Security-Policy": content_security_policy(index.read_text()), "X-Frame-Options": "DENY"}

    def file(f: pathlib.Path, cache: str) -> FileResponse:
        return FileResponse(f, headers={**headers, "Cache-Control": cache})

    @app.api_route("/{path:path}", methods=["GET", "HEAD"], include_in_schema=False)
    def ui(path: str, request: Request) -> Response:
        if path == "api" or path.startswith("api/"):
            return error_response(404, "http_404", "Not Found", request.state.query_id)
        try:
            f = (root / path).resolve()
            found = bool(path) and f.is_relative_to(root) and f.is_file()
        except (ValueError, OSError):  # a NUL byte, a name too long, …
            found = False
        if found:
            # Vite fingerprints assets/: their content never changes under a name.
            return file(f, "public, max-age=31536000, immutable" if path.startswith("assets/") else "no-cache")
        return file(index, "no-cache")

    log.info("serving the UI", extra={"fields": {"dir": str(root)}})


def content_security_policy(index_html: str) -> str:
    """The UI's policy: everything from its own origin, no inline script, no
    framing. index.html's inline <style> blocks are allowed by their hash."""
    hashes = [
        "'sha256-" + base64.b64encode(hashlib.sha256(css.encode()).digest()).decode() + "'"
        for css in re.findall(r"<style[^>]*>(.*?)</style>", index_html, re.S)
    ]
    return "; ".join(
        [
            "default-src 'self'",
            "script-src 'self'",
            "style-src " + " ".join(["'self'", *hashes]),
            "img-src 'self' data:",
            "font-src 'self'",
            "connect-src 'self'",
            "object-src 'none'",
            "base-uri 'none'",
            "form-action 'none'",
            "frame-ancestors 'none'",
        ]
    )
