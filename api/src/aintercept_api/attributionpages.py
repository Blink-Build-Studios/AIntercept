"""Attribution (handoff §11U, endpoint #19) over v9 (docs/PIPELINE.md §6.4): who is behind each model call.

- The range's credentials: `cred_days` on the UTC days it touches (`cred_hours`' hours for a range of 48 h or
  less), joined to `credentials`, which gives each credential's class at read: a person when an account is named,
  org only when only its organization is, pending before any lookup is recorded, unresolved after a failure; the
  calls with no credential are unattributed. A late lookup reclassifies earlier days with nothing to recompute.
  Owner decision 1 (2026-12-01): about 600 day rows today, about 21,000 at 1,500 credentials × 14 days.
- headline, byProvider and trend: model calls (`inference`) by class, provider and credential type, one
  GROUP BY (grouping sets: by bin, and by provider and type); previous, the same over the range before.
- unresolved: the credentials with model calls in the range and no person, filtered, counted by reason, sorted
  and paged in SQL; then the page's rows' sessions (`session_credentials` by credential), and for one no lookup
  is recorded for yet, its hint, host and client from its newest call (by `(key_hash, start_ns)`).
- directories: configuration (AINTERCEPT_DIRECTORIES: the providers whose admin directory the observers have).
"""

from collections import defaultdict
from collections.abc import Collection
from dataclasses import dataclass
from typing import Any, cast, get_args

from aintercept_api import claude_code as cc
from aintercept_api import ranges
from aintercept_api.models.attribution import (
    Attribution,
    AttributionBin,
    AttributionCounts,
    AttributionPrevious,
    ClientInfo,
    CredentialType,
    CredentialTypeCounts,
    Directory,
    OrgName,
    OverviewAttribution,
    Provider,
    ProviderCounts,
    Reason,
    ReasonCounts,
    ReasonDetail,
    Unresolved,
    UnresolvedCredential,
)
from aintercept_api.reader import Snapshot
from aintercept_api.timeutil import ns_to_dt

Row = dict[str, Any]
HOUR = 3600 * cc.NS
DAY = 24 * HOUR
_FAR = 1 << 62
# A range this long or shorter is binned by the hour (handoff §11U Trend).
HOURLY_WITHIN = 48 * HOUR

PROVIDERS: tuple[Provider, ...] = get_args(Provider)
CREDENTIAL_TYPES: tuple[CredentialType, ...] = get_args(CredentialType)
REASONS: tuple[Reason, ...] = get_args(Reason)
# The providers with an admin directory (identity.Directory): the only ones a DirectoryNotice can name.
DIRECTORY_PROVIDERS: tuple[Provider, ...] = ("anthropic",)

# A credential's type as the observer records it (identity's resolver names) -> the contract's.
TYPE_OF: dict[str, CredentialType] = {
    "anthropic-oauth": "claude_code_sign_in",
    "anthropic-oauth-inference": "inference_only_token",
    "anthropic-key": "api_key",
    "claude-ai-session": "claude_ai_session",
    "anthropic-worker": "cloud_session_worker",
    "chatgpt": "chatgpt_sign_in",
    "openai-key": "openai_api_key",
}
_CTYPE = (
    "CASE cr.credential_type " + " ".join(f"WHEN '{k}' THEN '{v}'" for k, v in TYPE_OF.items()) + " ELSE 'other' END"
)


def _class(key: str) -> str:
    """A credential's class (key: its key_hash column), from its credentials row cr."""
    return f"""CASE WHEN {key} = '' THEN 'no_credential' WHEN cr.account_id IS NOT NULL THEN 'person'
  WHEN cr.org_id IS NOT NULL THEN 'org_only' WHEN cr.outcome IS NULL THEN 'pending' ELSE 'unresolved' END"""


# Why a credential has no person (the contract's reason), from its newest record: the newest attempt's failure
# when it failed (a 401 is a rejected credential), else what its owner lacks: an inference-only token's profile
# refused it, any other names no person (no lookup, or a directory that lists none).
_REASON = """CASE WHEN cr.outcome IS NULL THEN 'pending'
  WHEN cr.outcome = 'refused' AND cr.http_status = 401 THEN 'invalid'
  WHEN cr.outcome = 'refused' THEN 'refused'
  WHEN cr.outcome = 'invalid' THEN 'unexpected'
  WHEN cr.outcome IN ('unreachable', 'challenged') THEN 'unreachable'
  WHEN cr.credential_type = 'anthropic-oauth-inference' THEN 'refused'
  ELSE 'no_lookup' END"""

# The range's rows, one per (credential, provider, bin): %(tlo)s and %(thi)s bound the bin's start.
_DAY_ROWS = """SELECT key_hash, provider, day_ns AS t, inference, calls, first_ns, last_ns FROM cred_days
WHERE day_ns >= %(tlo)s AND day_ns <= %(thi)s"""
_HOUR_ROWS = """SELECT key_hash, provider, hour_ns AS t, sum(inference)::bigint AS inference, sum(n)::bigint AS calls,
  min(first_ns) AS first_ns, max(last_ns) AS last_ns FROM cred_hours
WHERE hour_ns >= %(tlo)s AND hour_ns <= %(thi)s GROUP BY 1, 2, 3"""


def _counts(rows: str) -> str:
    """Model calls by bin and class, and by provider, type and class, with the credentials in each (one GROUP BY)."""
    return f"""WITH w AS ({rows}),
c AS (SELECT w.*, {_CTYPE} AS ctype, {_class("w.key_hash")} AS class
  FROM w LEFT JOIN credentials cr ON cr.key_hash = w.key_hash WHERE w.inference > 0)
SELECT GROUPING(t) = 1 AS by_type, t, provider, ctype, class, sum(inference)::bigint AS n,
  count(DISTINCT key_hash) FILTER (WHERE key_hash <> '') AS creds, max(last_ns) AS newest
FROM c GROUP BY GROUPING SETS ((t, class), (provider, ctype, class))"""  # noqa: S608 (fixed text)


def _unresolved(rows: str) -> str:
    """The range's credentials with model calls and no person, with the filters but the reason's applied."""
    return f"""WITH w AS ({rows}),
k AS (SELECT key_hash, (array_agg(provider ORDER BY inference DESC, provider))[1] AS provider,
    sum(inference)::bigint AS model_calls, sum(calls)::bigint AS calls, min(first_ns) AS first_ns,
    max(last_ns) AS last_ns
  FROM w WHERE key_hash <> '' GROUP BY key_hash HAVING sum(inference) > 0),
u AS (SELECT k.*, cr.org_name, cr.http_status, cr.attempts, cr.last_attempt_ns, cr.next_attempt_ns,
    {_CTYPE} AS ctype, {_class("k.key_hash")} AS class, {_REASON} AS reason,
    coalesce(cr.key_hint, lc.key_hint, '') AS key_hint, coalesce(cr.host, lc.host, '') AS host,
    coalesce(cr.client, lc.client, '') AS client, least(cr.first_ns, k.first_ns) AS first_seen
  FROM k LEFT JOIN credentials cr ON cr.key_hash = k.key_hash
  LEFT JOIN LATERAL (SELECT c.key_hint, c.host, nullif(split_part(c.user_agent, ' ', 1), '') AS client FROM calls c
    WHERE (cr.key_hash IS NULL OR cr.host IS NULL OR cr.client IS NULL) AND c.key_hash = k.key_hash
    ORDER BY c.start_ns DESC NULLS LAST LIMIT 1) lc ON true
  WHERE cr.account_id IS NULL),
f AS (SELECT * FROM u
  WHERE (%(provider)s::text IS NULL OR provider = %(provider)s) AND (%(type)s::text IS NULL OR ctype = %(type)s)
    AND (%(q)s::text IS NULL OR strpos(lower(key_hint), %(q)s) > 0 OR strpos(lower(client), %(q)s) > 0))"""  # noqa: S608


_SORT = {"modelCalls": "model_calls", "firstSeen": "first_seen", "lastSeen": "last_ns"}


def _page(rows: str, sort: str, order: str) -> str:
    direction = "ASC" if order == "asc" else "DESC"
    return f"""{_unresolved(rows)}
SELECT * FROM f WHERE %(reason)s::text IS NULL OR reason = %(reason)s
ORDER BY {_SORT[sort]} {direction}, key_hash COLLATE "C"
LIMIT %(limit)s OFFSET %(offset)s"""  # noqa: S608 (fixed text)


def _by_reason(rows: str) -> str:
    return f"{_unresolved(rows)}\nSELECT reason, count(*) AS n FROM f GROUP BY reason"


# Each fixed statement, by its rows' grain (and the page's sort and order).
_ROWS = {DAY: _DAY_ROWS, HOUR: _HOUR_ROWS}
_COUNTS = {w: _counts(r) for w, r in _ROWS.items()}
_BY_REASON = {w: _by_reason(r) for w, r in _ROWS.items()}
_PAGES = {(w, s, o): _page(r, s, o) for w, r in _ROWS.items() for s in _SORT for o in ("asc", "desc")}
# The page's credentials' sessions active in the range (session_credentials (key_hash, last_ns)).
_SESSIONS = """SELECT x.k, (SELECT count(*) FROM session_credentials s
  WHERE s.key_hash = x.k AND s.last_ns >= %(lo)s AND s.first_ns <= %(hi)s) AS n
FROM unnest(%(keys)s::text[]) x(k)"""


@dataclass(frozen=True)
class Window:
    """A range's bins: [lo, hi] (lo None: unbounded), each `width` wide (an hour or a UTC day)."""

    lo: int | None
    hi: int
    width: int

    @classmethod
    def of(cls, lo: int | None, hi: int | None, now: int) -> "Window":
        hi_ = ranges.end_of_minute(now) if hi is None else hi
        return cls(lo, hi_, HOUR if lo is not None and hi_ - lo < HOURLY_WITHIN else DAY)

    def bin_of(self, ns: int) -> int:
        return ns - ns % self.width

    def params(self) -> dict[str, int]:
        return {"tlo": -_FAR if self.lo is None else self.bin_of(self.lo), "thi": self.hi}

    def before(self) -> tuple["Window", dict[str, int]] | None:
        """The range of equal length before, and its rows' bounds: its bins up to the one before this range's
        first (so no bin counts in both); None for an unbounded range."""
        if self.lo is None:
            return None
        prev = Window(self.lo - (self.hi + 1 - self.lo), self.lo - 1, self.width)
        return prev, {"tlo": prev.bin_of(self.lo - (self.hi + 1 - self.lo)), "thi": self.bin_of(self.lo) - 1}


def _counted(by: dict[str, int]) -> AttributionCounts:
    person, org = by.get("person", 0), by.get("org_only", 0)
    total = sum(by.values())
    return AttributionCounts(
        modelCalls=total, attributedToPerson=person, attributedToOrgOnly=org, unattributed=total - person - org
    )


def _client(ua: str) -> ClientInfo:
    """`claude-cli/2.1.308` -> claude-cli, 2.1.308."""
    name, _, version = ua.partition("/")
    return ClientInfo(name=name or "unknown", version=version or None)


@dataclass(frozen=True)
class Counts:
    headline: AttributionCounts
    trend: list[AttributionBin]
    by_provider: list[ProviderCounts]
    unresolved_credentials: int
    newest: int | None


class AttributionReads:
    """The Attribution page's reads, and /overview's share, in the request's snapshot."""

    def __init__(self, snap: Snapshot) -> None:
        self.snap = snap

    def _counts(self, w: Window, params: dict[str, int]) -> list[Row]:
        return self.snap.dicts("attribution_counts", _COUNTS[w.width], params)

    def counts(self, w: Window) -> Counts:
        rows = self._counts(w, w.params())
        bins: dict[int, dict[str, int]] = defaultdict(dict)
        types: dict[str, dict[str, dict[str, int]]] = defaultdict(lambda: defaultdict(dict))
        unresolved: dict[tuple[str, str], int] = defaultdict(int)
        for r in rows:
            if r["by_type"]:
                types[r["provider"]][r["ctype"]][r["class"]] = int(r["n"])
                if r["class"] != "person":
                    unresolved[(r["provider"], r["ctype"])] += int(r["creds"])
            else:
                bins[r["t"]][r["class"]] = int(r["n"])
        everything: dict[str, int] = defaultdict(int)
        for by in bins.values():
            for k, n in by.items():
                everything[k] += n
        first = w.bin_of(w.lo) if w.lo is not None else min(bins, default=w.bin_of(w.hi))
        trend = [
            AttributionBin(t=cast(Any, ns_to_dt(t)), **_counted(bins.get(t, {})).model_dump())
            for t in range(first, w.bin_of(w.hi) + 1, w.width)
        ]
        by_provider = []
        for p in PROVIDERS:
            if p not in types:
                continue
            ts = [
                CredentialTypeCounts(
                    credentialType=t, unresolvedCredentials=unresolved[(p, t)], **_counted(types[p][t]).model_dump()
                )
                for t in CREDENTIAL_TYPES
                if t in types[p]
            ]
            total: dict[str, int] = defaultdict(int)
            for by in types[p].values():
                for k, n in by.items():
                    total[k] += n
            by_provider.append(ProviderCounts(provider=p, credentialTypes=ts, **_counted(total).model_dump()))
        newest = max((r["newest"] for r in rows if r["newest"] is not None), default=None)
        return Counts(_counted(everything), trend, by_provider, sum(unresolved.values()), newest)

    def previous(self, w: Window) -> AttributionPrevious | None:
        before = w.before()
        if before is None:
            return None
        prev, params = before
        by: dict[str, int] = defaultdict(int)
        for r in self._counts(w, params):
            if not r["by_type"]:
                by[r["class"]] += int(r["n"])
        counts = _counted(by)
        if counts.modelCalls == 0:
            return None
        return AttributionPrevious.model_validate(
            {**counts.model_dump(), "from": ns_to_dt(prev.lo), "to": ns_to_dt(prev.hi)}
        )

    def unresolved(
        self, w: Window, reason: str | None, provider: str | None, ctype: str | None, q: str | None,
        sort: str, order: str, page: int, size: int,
    ) -> Unresolved:  # fmt: skip
        params: dict[str, Any] = {
            **w.params(),
            "provider": provider,
            "type": ctype,
            "q": q.strip().lower() if q and q.strip() else None,
        }
        counts = {r["reason"]: int(r["n"]) for r in self.snap.dicts("attribution_reasons", _BY_REASON[w.width], params)}
        by_reason = ReasonCounts(**{r: counts.get(r, 0) for r in REASONS})
        total = counts.get(reason, 0) if reason else sum(counts.values())
        rows = self.snap.dicts(
            "attribution_unresolved",
            _PAGES[(w.width, sort, order)],
            {**params, "reason": reason, "limit": size, "offset": (page - 1) * size},
        )
        sessions: dict[str, int] = {}
        if rows:
            got = self.snap.rows(
                "attribution_sessions",
                _SESSIONS,
                {"keys": [r["key_hash"] for r in rows], "lo": -_FAR if w.lo is None else w.lo, "hi": w.hi},
            )
            sessions = {k: int(n) for k, n in got}
        out = []
        for r in rows:
            out.append(
                UnresolvedCredential(
                    credentialId=r["key_hash"],
                    keyHint=r["key_hint"],
                    provider=r["provider"],
                    host=r["host"],
                    credentialType=r["ctype"],
                    client=_client(r["client"]),
                    firstSeen=cast(Any, ns_to_dt(r["first_seen"])),
                    lastSeen=cast(Any, ns_to_dt(r["last_ns"])),
                    calls=int(r["calls"]),
                    modelCalls=int(r["model_calls"]),
                    sessions=sessions.get(r["key_hash"], 0),
                    org=OrgName(name=r["org_name"]) if r["org_name"] else None,
                    attribution="org_only" if r["class"] == "org_only" else "none",
                    reason=r["reason"],
                    reasonDetail=ReasonDetail(
                        httpStatus=r["http_status"],
                        attempts=r["attempts"] or None,
                        lastAttemptAt=ns_to_dt(r["last_attempt_ns"]),
                        nextAttemptAt=ns_to_dt(r["next_attempt_ns"]),
                    ),
                )
            )
        return Unresolved(total=total, byReason=by_reason, rows=out)

    def page(
        self, now: int, lo: int | None, hi: int | None, configured: Collection[str], reason: str | None,
        provider: str | None, ctype: str | None, q: str | None, sort: str, order: str, page: int, size: int,
    ) -> tuple[Attribution, int | None]:  # fmt: skip
        w = Window.of(lo, hi, now)
        counts = self.counts(w)
        data = Attribution(
            headline=counts.headline,
            previous=self.previous(w),
            trend=counts.trend,
            bin="hour" if w.width == HOUR else "day",
            directories=[
                Directory(provider=p, configured=p in configured, lastSyncAt=None) for p in DIRECTORY_PROVIDERS
            ],
            byProvider=counts.by_provider,
            unresolved=self.unresolved(w, reason, provider, ctype, q, sort, order, page, size),
        )
        return data, counts.newest

    def overview(self, now: int, lo: int | None, hi: int | None) -> OverviewAttribution:
        """The People page's notice: the share named to a person, the previous range's, and the credentials
        without a person."""
        w = Window.of(lo, hi, now)
        counts = self.counts(w)
        prev = self.previous(w)

        def share(c: AttributionCounts | None) -> float | None:
            return 100 * c.attributedToPerson / c.modelCalls if c and c.modelCalls else None

        return OverviewAttribution(
            share=share(counts.headline),
            previousShare=share(prev),
            unresolvedCredentials=counts.unresolved_credentials,
        )
