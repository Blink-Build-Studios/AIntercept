"""The MCP audit trail (docs/MCP.md, "Audit"): one record per MCP tool call, success or failure, saying
who (the verified identity) ran which tool with which arguments, when, and how much came back. Never
what came back: no result rows, record contents, bodies or sample skeletons.

Each record is a line on the API's stdout, and goes to the object store under <prefix>audit/mcp/ the
way the observer writes its raw files: appended to a local spool at once, then sealed and uploaded as
<YYYY-MM-DD>/<HH>/<pod>-<seq>.ndjson.gz every few seconds and at shutdown. While the store is
unreachable the sealed files wait in the spool. A record that can't be spooled, and an upload that
fails, are counted and raise an ALARM log line. No MCP tool reads audit/ (mcp_server.py refuses it).
"""

from __future__ import annotations

import contextlib
import contextvars
import dataclasses
import datetime as dt
import gzip
import json
import logging
import os
import pathlib
import re
import threading
import time
from collections.abc import Callable, Mapping
from typing import IO, Any, Protocol

log = logging.getLogger("aintercept_api.audit")

AUDIT_DIR = "audit/mcp/"  # under the deployment's prefix
FLUSH_SECONDS = 5.0  # how often the spool is sealed and uploaded
SEAL_BYTES = 4 * 1024 * 1024  # a spool file this big is sealed at once
ALARM_EVERY_S = 60.0  # while uploads keep failing, an ALARM line this often
ARG_BYTES = 16 * 1024  # an argument's characters a record keeps (sql's statement); more: cut, and it says so
ARG_KEYS = 50  # arguments a record keeps
OBJECTS_CAP = 100  # object keys a record lists (more: counted)

# The spool's files: <first record's Unix ns>-<n>.ndjson, ".part" while open.
SPOOL_FILE = re.compile(r"(\d{19})-(\d{6})\.ndjson")


class Writer(Protocol):
    def put(self, key: str, data: bytes) -> None: ...


@dataclasses.dataclass
class Call:
    """One tool call while it runs: the API's query id (Postgres' application_name names it) and the
    object keys it read (mcp_server.py's guarded source notes them)."""

    query_id: str = ""
    objects: list[str] = dataclasses.field(default_factory=list)
    objects_count: int = 0

    def read(self, key: str) -> None:
        if key in self.objects:
            return
        self.objects_count += 1
        if len(self.objects) < OBJECTS_CAP:
            self.objects.append(key)


# The running call (the tools run on a worker thread, which gets a copy of the context).
CALL: contextvars.ContextVar[Call | None] = contextvars.ContextVar("aintercept_mcp_call", default=None)


def arguments(args: Mapping[str, Any]) -> tuple[dict[str, Any], list[str]]:
    """A call's arguments as given, each string cut at ARG_BYTES characters; and the names of those cut.
    A value that isn't a string, number, boolean or null is kept as its JSON, cut the same way."""
    out: dict[str, Any] = {}
    cut: list[str] = []
    for name, v in list(args.items())[:ARG_KEYS]:
        if not (v is None or isinstance(v, bool | int | float | str)):
            v = json.dumps(v, default=str)
        if isinstance(v, str) and len(v) > ARG_BYTES:
            v = v[:ARG_BYTES]
            cut.append(str(name))
        out[str(name)] = v
    if len(args) > ARG_KEYS:
        cut.append(f"(+{len(args) - ARG_KEYS} arguments)")
    return out, cut


# What a result's size is, never what it holds: its lists' lengths, these flags and these counts.
SIZE_FLAGS = ("truncated", "more")
SIZE_COUNTS = ("files_read", "objects_read", "bytes_read", "samples", "stale_pods")


def result_size(result: Mapping[str, Any] | None, nbytes: int) -> dict[str, Any]:
    out: dict[str, Any] = {"bytes": nbytes}
    for k, v in (result or {}).items():
        if isinstance(v, list):
            out[k] = len(v)
        elif k in SIZE_FLAGS and isinstance(v, bool):
            out[k] = v
        elif k in SIZE_COUNTS and isinstance(v, int) and not isinstance(v, bool):
            out[k] = v
    return out


class AuditSink:
    """Spools records locally and uploads them to the object store in batches (the module's doc)."""

    def __init__(
        self,
        store: Writer,
        prefix: str,
        spool: pathlib.Path,
        *,
        pod: str,
        flush_seconds: float = FLUSH_SECONDS,
        clock: Callable[[], int] = time.time_ns,
    ) -> None:
        self.store, self.prefix, self.spool = store, prefix, pathlib.Path(spool)
        self.pod = re.sub(r"[^A-Za-z0-9._-]", "_", pod)[:200] or "api"
        self.flush_seconds, self.clock = flush_seconds, clock
        self.spool.mkdir(parents=True, exist_ok=True)
        self.stats = {"records": 0, "spool_failures": 0, "objects": 0, "upload_failures": 0}
        self._lock = threading.Lock()  # the open spool file
        self._uploading = threading.Lock()  # one upload pass at a time
        self._open: tuple[pathlib.Path, IO[str]] | None = None
        self._n = 0
        self._failing_since: float | None = None
        self._alarmed_at = 0.0
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        # A previous container's open file (in the same pod's spool) is sealed: nothing writes to it now.
        for part in self.spool.glob("*.ndjson.part"):
            part.rename(part.with_suffix(""))

    def write(self, record: Mapping[str, Any]) -> bool:
        """Appends a record to the spool; False (counted, alarmed) when it couldn't be."""
        line = json.dumps(record, default=str, separators=(",", ":")) + "\n"
        with self._lock:
            try:
                if self._open is None:
                    self._n += 1
                    path = self.spool / f"{self.clock():019d}-{self._n % 1_000_000:06d}.ndjson.part"
                    self._open = (path, path.open("a", encoding="utf-8"))
                f = self._open[1]
                f.write(line)
                f.flush()
                self.stats["records"] += 1
                if f.tell() >= SEAL_BYTES:
                    self._seal()
                return True
            except OSError as e:
                self.stats["spool_failures"] += 1
                log.error(
                    "ALARM mcp audit: a tool call's record couldn't be spooled; it is NOT recorded",
                    extra={"fields": {"spool": str(self.spool), "error": str(e), **self.stats}},
                )
                if self._open is not None:
                    with contextlib.suppress(OSError):
                        self._open[1].close()
                    self._open = None
                return False

    def _seal(self) -> None:
        """Closes the open spool file (with _lock held): it's uploaded next."""
        if self._open is None:
            return
        path, f = self._open
        self._open = None
        try:
            f.close()
        finally:
            path.rename(path.with_suffix(""))

    def pending(self) -> list[pathlib.Path]:
        """The sealed spool files, oldest first."""
        return sorted(p for p in self.spool.glob("*.ndjson") if SPOOL_FILE.fullmatch(p.name))

    def key(self, path: pathlib.Path) -> str:
        """A sealed file's object key: its first record's hour, the pod, and its name."""
        m = SPOOL_FILE.fullmatch(path.name)
        t = dt.datetime.fromtimestamp(int(m[1]) / 1e9, dt.UTC) if m else dt.datetime.now(dt.UTC)
        return f"{self.prefix}{AUDIT_DIR}{t:%Y-%m-%d}/{t:%H}/{self.pod}-{path.name}.gz"

    def flush(self) -> bool:
        """Seals the open file and uploads every sealed one, oldest first. True when none is left."""
        with self._lock:
            try:
                self._seal()
            except OSError as e:
                self.stats["spool_failures"] += 1
                log.error(
                    "ALARM mcp audit: the spool's open file couldn't be sealed; its records are NOT recorded",
                    extra={"fields": {"spool": str(self.spool), "error": str(e), **self.stats}},
                )
        with self._uploading:
            for path in self.pending():
                try:
                    self.store.put(self.key(path), gzip.compress(path.read_bytes()))
                except Exception as e:  # the store's or the spool's: kept, and tried again next time
                    self.stats["upload_failures"] += 1
                    self._alarm(e)
                    return False
                path.unlink()
                self.stats["objects"] += 1
            if self._failing_since is not None:
                log.info("mcp audit: uploads recovered", extra={"fields": dict(self.stats)})
                self._failing_since = None
            return True

    def _alarm(self, e: Exception) -> None:
        """An upload failed: an ALARM line at the first failure and every ALARM_EVERY_S while they go on."""
        now = time.monotonic()
        if self._failing_since is None:
            self._failing_since = now
        elif now - self._alarmed_at < ALARM_EVERY_S:
            return
        self._alarmed_at = now
        log.error(
            "ALARM mcp audit: the object store refused the audit trail; it waits in the spool",
            extra={"fields": {"error": str(e), "pending": len(self.pending()), **self.stats}},
        )

    def start(self) -> None:
        """Uploads every flush_seconds (and what a previous container left), until close."""
        if self._thread is not None:
            return
        self._stop.clear()
        self._thread = threading.Thread(target=self._run, name="mcp-audit", daemon=True)
        self._thread.start()

    def _run(self) -> None:
        while True:
            try:
                self.flush()
            except Exception:  # the spool unreadable, say: alarmed, and the uploads go on
                self.stats["upload_failures"] += 1
                log.exception("ALARM mcp audit: an upload pass failed; it's tried again")
            if self._stop.wait(self.flush_seconds):
                return

    def close(self) -> None:
        """Stops the uploads and flushes what's spooled (shutdown)."""
        self._stop.set()
        if self._thread is not None:
            self._thread.join()
            self._thread = None
        if not self.flush():
            log.error(
                "ALARM mcp audit: shutting down with records the object store didn't take; they're in the spool",
                extra={"fields": {"spool": str(self.spool), "pending": len(self.pending())}},
            )


def pod_name(env: Mapping[str, str]) -> str:
    """The pod's name (Kubernetes sets HOSTNAME to it), else the host's."""
    return env.get("HOSTNAME") or os.uname().nodename
