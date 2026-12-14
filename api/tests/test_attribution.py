"""/attribution (handoff §11U, endpoint #19): who is behind each model call, and the credentials without a
person. Synthetic credentials only: hints like `sk-ant…a3f9`, `Northwind Labs`, no real names or emails."""

import itertools

from tests.builders import ClaudeCode, Dataset
from tests.endpoints import window_from
from tests.test_session import error_on_query

URL = "/api/v1/attribution"
FROM = window_from("14d")  # 2026-10-21T18:00Z, as the People page's 14d window sends it
NOW_DAY = "2026-11-04"
ORG = "00000000-0000-4000-8000-0000000000a9"
REASONS = {"no_lookup", "refused", "invalid", "unreachable", "unexpected", "pending"}
TYPES = {
    "claude_code_sign_in",
    "inference_only_token",
    "api_key",
    "claude_ai_session",
    "cloud_session_worker",
    "chatgpt_sign_in",
    "openai_api_key",
    "other",
}

CLAUDE_CODE = "claude-cli/2.1.308 (external, cli)"
AGENT_SDK = "claude-cli/2.1.308 (external, sdk-py)"
CODEX = "codex_exec/0.164.0 (Mac OS 15.3.1; arm64)"
_minutes = itertools.count()


def reset_clock() -> None:
    """Start `at` over at 08:00 (conftest does it before each test)."""
    global _minutes
    _minutes = itertools.count()


def at(day: str, minute: int | None = None) -> str:
    """A time on `day` (2026-10-25), each call a minute apart unless given."""
    m = next(_minutes) % 600 if minute is None else minute
    return f"{day}T{8 + m // 60:02d}:{m % 60:02d}:00"


def calls(ds: Dataset, n: int, kh: str | None, hint: str | None, days: list[str], **kw) -> None:
    for i in range(n):
        ds.model_call(at(days[i % len(days)]), kh, hint, **kw)


def person(ds: Dataset, kh: str, hint: str, n: int, days: list[str], *, who: str, typ="anthropic-oauth", **kw) -> None:
    """A credential its provider names a person for, and its model calls."""
    provider = "openai" if typ in ("chatgpt", "openai-key") else "anthropic"
    host = kw.get("host", "api.anthropic.com")
    ds.credential(
        at(days[0], 0),
        kh,
        hint,
        "person",
        credential_type=typ,
        provider=provider,
        host=host,
        account=f"acct-{kh}",
        email=f"{who}@example.com",
        name=who.title(),
        org_id=ORG,
        org="Northwind Labs",
    )
    calls(ds, n, kh, hint, days, **kw)


DAYS = [f"2026-10-{d}" for d in range(25, 32)] + [f"2026-11-0{d}" for d in range(1, 5)]
PREVIOUS = ["2026-10-14", "2026-10-15"]


def partial(ds: Dataset) -> None:
    """The default board: most model calls named, the rest by every reason (§11U Reason lines)."""
    person(ds, "kh-ada", "sk-ant…ada1", 90, DAYS, who="ada", user_agent=CLAUDE_CODE)
    person(ds, "kh-bo", "sk-ant…b0b2", 50, DAYS, who="bo", user_agent=CLAUDE_CODE)
    calls(ds, 40, "kh-ada", "sk-ant…ada1", PREVIOUS, user_agent=CLAUDE_CODE)  # the previous 14 days
    for d in ("2026-10-26", "2026-10-27"):  # not model calls: in calls, not modelCalls
        ds.transaction(at(d), method="GET", path="/api/oauth/profile", key_hash="kh-ada", key_hint="sk-ant…ada1")
    person(
        ds,
        "kh-chat",
        "sk-ant…c4a7",
        6,
        DAYS,
        who="cy",
        typ="claude-ai-session",
        host="claude.ai",
        path="/api/organizations/org-1/chat_conversations/conv-1/completion",
        user_agent="Mozilla/5.0",
    )
    person(
        ds,
        "kh-cdx",
        "eyJhbG…cdx9",
        30,
        DAYS,
        who="dev",
        typ="chatgpt",
        host="chatgpt.com",
        path="/backend-api/codex/responses",
        user_agent=CODEX,
    )
    person(
        ds,
        "kh-oai",
        "sk-pro…0a14",
        4,
        DAYS,
        who="eve",
        typ="openai-key",
        host="api.openai.com",
        path="/v1/responses",
        user_agent="OpenAI/Python 1.99.0",
    )

    # An API key: the directory lists no person for it, only its organization.
    ds.credential(
        at("2026-10-28", 0),
        "kh-key1",
        "sk-ant…a3f9",
        "org_only",
        credential_type="anthropic-key",
        org_id=ORG,
        org="Northwind Labs",
        client="anthropic-sdk-python/0.40.1",
    )
    calls(ds, 3, "kh-key1", "sk-ant…a3f9", ["2026-10-28"], user_agent="anthropic-sdk-python/0.40.1")
    ds.model_call(at("2026-10-14"), "kh-key1", "sk-ant…a3f9", user_agent="anthropic-sdk-python/0.40.1")  # previous
    # An inference-only token (the Agent SDK's): the profile refused it, the org is known. Two sessions.
    ds.credential(
        at("2026-11-02", 0),
        "kh-sdk",
        "sk-ant…5dk3",
        "org_only",
        credential_type="anthropic-oauth-inference",
        org_id=ORG,
        org="Northwind Labs",
        client="claude-cli/2.1.308",
    )
    for sid in ("aaaaaaaa-0000-4000-8000-000000000001", "aaaaaaaa-0000-4000-8000-000000000002"):
        cc = ClaudeCode(ds, sid, account=None, device=None)
        cc.key_hash = "kh-sdk"
        cc.call(at("2026-11-02"), prompt=None)
        cc.call(at("2026-11-02"), prompt=None)
    # A revoked token (401), a provider that didn't answer (503, three tries), an answer of an unknown shape.
    ds.credential(
        at("2026-10-30", 0),
        "kh-gone",
        "sk-ant…90e1",
        "refused",
        credential_type="anthropic-oauth",
        http_status=401,
        attempts=1,
    )
    calls(ds, 1, "kh-gone", "sk-ant…90e1", ["2026-10-30"], status=401, user_agent=CLAUDE_CODE)
    for n, d in ((2, "2026-11-03"), (3, "2026-11-04")):
        ds.credential(
            at(d, 1),
            "kh-down",
            "sk-ant…d0a2",
            "unreachable",
            credential_type="anthropic-oauth",
            http_status=503,
            attempts=n,
            retry_s=60,
        )
    calls(ds, 2, "kh-down", "sk-ant…d0a2", ["2026-11-03"], user_agent=CLAUDE_CODE)
    ds.credential(
        at("2026-10-29", 0), "kh-odd", "sk-ant…0dd5", "invalid", credential_type="anthropic-oauth", attempts=1
    )
    calls(ds, 1, "kh-odd", "sk-ant…0dd5", ["2026-10-29"], user_agent=CLAUDE_CODE)
    # A cloud-session worker: no endpoint names its owner.
    ds.credential(
        at("2026-11-01", 0),
        "kh-wrk",
        "sk-ant…wrk1",
        "no_lookup",
        credential_type="anthropic-worker",
        client="claude-code/2.1.330",
    )
    calls(ds, 2, "kh-wrk", "sk-ant…wrk1", ["2026-11-01"], user_agent="claude-code/2.1.330 (cli)")
    # A bot challenge in front of OpenAI.
    ds.credential(
        at("2026-11-01", 0),
        "kh-chal",
        "sk-pro…c4a1",
        "challenged",
        credential_type="openai-key",
        provider="openai",
        host="api.openai.com",
        client="curl/8.7.1",
        http_status=403,
        attempts=1,
    )
    ds.model_call(
        at("2026-11-01", 100),
        "kh-chal",
        "sk-pro…c4a1",
        host="api.openai.com",
        path="/v1/chat/completions",
        user_agent="curl/8.7.1",
    )
    # An OpenAI service-account key (handoff §11V): no lookup, and the record says why.
    ds.credential(
        at("2026-11-02", 0),
        "kh-svc",
        "sk-svcacct…c7d0",
        "no_lookup",
        credential_type="openai-key",
        provider="openai",
        host="api.openai.com",
        client="openai-node/4.73.0",
        service_account=True,
    )
    ds.model_call(
        at("2026-11-02", 300),
        "kh-svc",
        "sk-svcacct…c7d0",
        host="api.openai.com",
        path="/v1/responses",
        user_agent="openai-node/4.73.0",
    )
    # Seen today, its lookup not recorded yet; and a model call with no credential at all.
    ds.model_call(f"{NOW_DAY}T12:00:00", "kh-new", "sk-ant…e3w7", user_agent=AGENT_SDK)
    ds.model_call(at("2026-11-01", 200), None, None, user_agent="curl/8.7.1")


def get(client, **params):
    return client.get(URL, params={"from": FROM, **params})


# --- the scenarios ---------------------------------------------------------------------------------


def test_attribution_partial(dataset, pg_client_for, write_sample):
    partial(dataset)
    client = pg_client_for(dataset)
    client.app.state.directories = frozenset({"anthropic"})
    r = get(client)
    write_sample(client, r, "partial")
    d = r.json()["data"]
    assert d["headline"] == {"modelCalls": 197, "attributedToPerson": 180, "attributedToOrgOnly": 7, "unattributed": 10}
    prev = d["previous"]
    assert (prev["modelCalls"], prev["attributedToPerson"], prev["attributedToOrgOnly"]) == (41, 40, 1)
    # The range is 14 days and 6 minutes (to now's minute's end); the previous one ends where it starts.
    assert (prev["from"], prev["to"]) == ("2026-10-07T17:54:00Z", "2026-10-21T17:59:59.999999Z")
    assert d["bin"] == "day" and len(d["trend"]) == 15 and d["trend"][0]["t"] == "2026-10-21T00:00:00Z"
    assert sum(b["modelCalls"] for b in d["trend"]) == 197
    assert sum(b["attributedToPerson"] for b in d["trend"]) == 180
    assert d["directories"] == [{"provider": "anthropic", "configured": True, "lastSyncAt": None}]

    by = {p["provider"]: p for p in d["byProvider"]}
    assert [p["provider"] for p in d["byProvider"]] == ["anthropic", "openai"]
    assert by["openai"]["modelCalls"] == 36 and by["anthropic"]["modelCalls"] == 161
    types = {t["credentialType"]: t for t in by["anthropic"]["credentialTypes"]}
    assert list(types) == [
        "claude_code_sign_in",
        "inference_only_token",
        "api_key",
        "claude_ai_session",
        "cloud_session_worker",
        "other",
    ]
    cc = types["claude_code_sign_in"]
    assert (cc["modelCalls"], cc["attributedToPerson"], cc["unattributed"], cc["unresolvedCredentials"]) == (
        144,
        140,
        4,
        3,
    )
    assert (
        types["inference_only_token"]["attributedToOrgOnly"],
        types["inference_only_token"]["unresolvedCredentials"],
    ) == (4, 1)
    # kh-new, and the calls with no credential: one row each (handoff §11V.9).
    assert (types["other"]["unattributed"], types["other"]["unresolvedCredentials"]) == (2, 2)
    oai = {t["credentialType"]: t for t in by["openai"]["credentialTypes"]}
    assert (oai["chatgpt_sign_in"]["attributedToPerson"], oai["openai_api_key"]["unresolvedCredentials"]) == (30, 2)

    u = d["unresolved"]
    assert u["total"] == 10 and r.json()["meta"]["total"] == 10
    assert u["byReason"] == {
        "no_lookup": 4,
        "refused": 1,
        "invalid": 1,
        "unreachable": 2,
        "unexpected": 1,
        "pending": 1,
    }
    # A fixed order (handoff §11V.7): most model calls first, then the latest seen.
    assert [x["credentialId"] for x in u["rows"]] == [
        "kh-sdk",
        "kh-key1",
        "kh-down",
        "kh-wrk",
        "kh-new",
        "kh-svc",
        "none",
        "kh-chal",
        "kh-gone",
        "kh-odd",
    ]
    rows = {x["credentialId"]: x for x in u["rows"]}
    sdk = rows["kh-sdk"]
    assert (sdk["attribution"], sdk["reason"], sdk["credentialType"], sdk["org"]) == (
        "org_only",
        "refused",
        "inference_only_token",
        {"name": "Northwind Labs"},
    )
    assert (sdk["sessions"], sdk["modelCalls"], sdk["calls"]) == (2, 4, 4)
    assert sdk["client"] == {"name": "claude-cli", "version": "2.1.308"}
    assert rows["kh-key1"]["reason"] == "no_lookup" and rows["kh-key1"]["attribution"] == "org_only"
    assert rows["kh-gone"]["reason"] == "invalid" and rows["kh-gone"]["reasonDetail"]["httpStatus"] == 401
    down = rows["kh-down"]
    assert (down["reason"], down["reasonDetail"]["attempts"], down["reasonDetail"]["httpStatus"]) == (
        "unreachable",
        3,
        503,
    )
    assert down["reasonDetail"]["lastAttemptAt"] == "2026-11-04T08:01:00Z"
    assert down["reasonDetail"]["nextAttemptAt"] == "2026-11-04T08:02:00Z"
    assert rows["kh-odd"]["reason"] == "unexpected" and rows["kh-chal"]["reason"] == "unreachable"
    assert rows["kh-wrk"]["credentialType"] == "cloud_session_worker" and rows["kh-wrk"]["attribution"] == "none"
    new = rows["kh-new"]  # no record yet: its hint, host and client from its newest call
    assert (new["reason"], new["credentialType"], new["host"], new["client"]) == (
        "pending",
        "other",
        "api.anthropic.com",
        {"name": "claude-cli", "version": "2.1.308"},
    )
    assert new["firstSeen"] == "2026-11-04T12:00:00Z" and new["reasonDetail"] == _no_detail()
    # The type `other` names what kind it is (handoff §11V.9); only `other` has one.
    assert (new["otherKind"], rows["kh-wrk"]["otherKind"]) == ("not_recorded", None)
    none = rows["none"]  # the calls with no credential: no hint, nothing to look up
    assert (none["keyHint"], none["credentialType"], none["otherKind"], none["reason"], none["attribution"]) == (
        None,
        "other",
        "no_credential",
        "no_lookup",
        "none",
    )
    assert (none["provider"], none["host"], none["client"], none["sessions"]) == (
        "anthropic",
        "api.anthropic.com",
        {"name": "curl", "version": "8.7.1"},
        0,
    )
    # A service account's key, from the observer (never the hint): it picks the service-account line.
    assert (rows["kh-svc"]["serviceAccount"], rows["kh-svc"]["reason"], rows["kh-key1"]["serviceAccount"]) == (
        True,
        "no_lookup",
        False,
    )


def _no_detail() -> dict:
    return {"httpStatus": None, "attempts": None, "lastAttemptAt": None, "nextAttemptAt": None, "timeoutS": None}


def test_attribution_long(dataset, pg_client_for, write_sample):
    """1,204 credentials without a person: the first page of 20, most model calls first."""
    person(dataset, "kh-ada", "sk-ant…ada1", 30, DAYS, who="ada", user_agent=CLAUDE_CODE)
    for i in range(1204):
        kh, hint = f"kh-k{i:04d}", f"sk-ant…{i:04x}"
        dataset.credential(
            f"2026-11-0{1 + i % 4}T09:00:00",
            kh,
            hint,
            "org_only",
            credential_type="anthropic-key",
            org_id=ORG,
            org="Northwind Labs",
            client="anthropic-sdk-python/0.40.1",
        )
        n = 1 + (i % 3 == 0)
        for k in range(n):
            dataset.model_call(
                f"2026-11-0{1 + i % 4}T10:{i % 60:02d}:0{k}", kh, hint, user_agent="anthropic-sdk-python/0.40.1"
            )
    client = pg_client_for(dataset)
    r = get(client)
    write_sample(client, r, "long")
    d = r.json()
    assert d["meta"]["total"] == 1204 and d["data"]["unresolved"]["total"] == 1204
    assert (d["meta"]["page"], d["meta"]["pageSize"]) == (1, 20) and len(d["data"]["unresolved"]["rows"]) == 20
    assert all(x["modelCalls"] == 2 for x in d["data"]["unresolved"]["rows"])
    page2 = get(client, page=2).json()["data"]["unresolved"]["rows"]
    first = {x["credentialId"] for x in d["data"]["unresolved"]["rows"]}
    assert len(page2) == 20 and not first & {x["credentialId"] for x in page2}
    last = get(client, page=61).json()["data"]["unresolved"]["rows"]
    assert len(last) == 4


def test_attribution_no_directory(dataset, pg_client_for, write_sample):
    """No Anthropic admin key: API keys are named by organization only."""
    person(dataset, "kh-ada", "sk-ant…ada1", 40, DAYS, who="ada", user_agent=CLAUDE_CODE)
    for kh, hint, n in (("kh-key1", "sk-ant…a3f9", 5), ("kh-key2", "sk-ant…71c2", 2)):
        dataset.credential(
            at("2026-10-30", 0),
            kh,
            hint,
            "org_only",
            credential_type="anthropic-key",
            org_id=ORG,
            org="Northwind Labs",
            client="anthropic-sdk-python/0.40.1",
        )
        calls(dataset, n, kh, hint, ["2026-10-30", "2026-10-31"], user_agent="anthropic-sdk-python/0.40.1")
    client = pg_client_for(dataset)
    client.app.state.directories = frozenset()
    r = get(client)
    write_sample(client, r, "noDirectory")
    d = r.json()["data"]
    assert d["directories"] == [{"provider": "anthropic", "configured": False, "lastSyncAt": None}]
    assert d["headline"] == {"modelCalls": 47, "attributedToPerson": 40, "attributedToOrgOnly": 7, "unattributed": 0}
    rows = d["unresolved"]["rows"]
    assert [(x["credentialId"], x["reason"], x["attribution"], x["credentialType"]) for x in rows] == [
        ("kh-key1", "no_lookup", "org_only", "api_key"),
        ("kh-key2", "no_lookup", "org_only", "api_key"),
    ]


def test_attribution_complete(dataset, pg_client_for, write_sample):
    """Every model call named."""
    person(dataset, "kh-ada", "sk-ant…ada1", 20, DAYS, who="ada", user_agent=CLAUDE_CODE)
    person(
        dataset,
        "kh-cdx",
        "eyJhbG…cdx9",
        8,
        DAYS,
        who="dev",
        typ="chatgpt",
        host="chatgpt.com",
        path="/backend-api/codex/responses",
        user_agent=CODEX,
    )
    calls(dataset, 5, "kh-ada", "sk-ant…ada1", PREVIOUS, user_agent=CLAUDE_CODE)
    client = pg_client_for(dataset)
    client.app.state.directories = frozenset({"anthropic"})
    r = get(client)
    write_sample(client, r, "complete")
    d = r.json()["data"]
    assert d["headline"] == {"modelCalls": 28, "attributedToPerson": 28, "attributedToOrgOnly": 0, "unattributed": 0}
    assert d["previous"]["attributedToPerson"] == d["previous"]["modelCalls"] == 5
    assert d["unresolved"] == {
        "total": 0,
        "byReason": {r: 0 for r in ("no_lookup", "refused", "invalid", "unreachable", "unexpected", "pending")},
        "rows": [],
    }
    assert all(t["unresolvedCredentials"] == 0 for p in d["byProvider"] for t in p["credentialTypes"])


def test_attribution_empty(dataset, pg_client_for, write_sample):
    client = pg_client_for(dataset)
    r = get(client)
    write_sample(client, r, "empty")
    d = r.json()["data"]
    assert d["headline"] == {"modelCalls": 0, "attributedToPerson": 0, "attributedToOrgOnly": 0, "unattributed": 0}
    assert d["previous"] is None and d["byProvider"] == [] and d["unresolved"]["rows"] == []
    assert len(d["trend"]) == 15 and all(b["modelCalls"] == 0 for b in d["trend"])


def test_attribution_error(dataset, pg_client_for, write_sample, monkeypatch):
    client = pg_client_for(dataset, raise_server_exceptions=False)
    error_on_query(client, monkeypatch)
    write_sample(client, get(client), "error", status=500)


# --- the class, the reasons, the filters ------------------------------------------------------------


def test_attribution_class(dataset, pg_client_for):
    """A credential's class is read from what's known of it now: a person when an account is named, org only
    when only its organization is, pending before any record, unresolved after a failure. A late lookup
    reclassifies its earlier days; a failure after an owner keeps the owner."""
    calls(dataset, 2, "kh-late", "sk-ant…1a7e", ["2026-10-25"], user_agent=CLAUDE_CODE)
    dataset.credential(
        "2026-11-04T09:00:00",
        "kh-late",
        "sk-ant…1a7e",
        "person",
        credential_type="anthropic-oauth",
        account="acct-late",
        email="late@example.com",
        org_id=ORG,
        org="Northwind Labs",
    )
    dataset.credential(
        "2026-11-04T10:00:00",
        "kh-late",
        "sk-ant…1a7e",
        "unreachable",
        credential_type="anthropic-oauth",
        http_status=502,
        attempts=1,
    )
    calls(dataset, 1, "kh-pend", "sk-ant…9e4d", ["2026-10-26"], user_agent=CLAUDE_CODE)
    calls(dataset, 1, "kh-fail", "sk-ant…fa11", ["2026-10-26"], user_agent=CLAUDE_CODE)
    dataset.credential(
        at("2026-10-26", 0),
        "kh-fail",
        "sk-ant…fa11",
        "refused",
        credential_type="anthropic-oauth",
        http_status=403,
        attempts=1,
    )
    calls(dataset, 1, "kh-org", "sk-ant…0e9a", ["2026-10-26"], user_agent="anthropic-sdk-python/0.40.1")
    dataset.credential(
        at("2026-10-26", 0), "kh-org", "sk-ant…0e9a", "org_only", credential_type="anthropic-key", org_id=ORG
    )
    client = pg_client_for(dataset)
    d = get(client).json()["data"]
    assert d["headline"] == {"modelCalls": 5, "attributedToPerson": 2, "attributedToOrgOnly": 1, "unattributed": 2}
    rows = {x["credentialId"]: x for x in d["unresolved"]["rows"]}
    assert {k: (x["attribution"], x["reason"]) for k, x in rows.items()} == {
        "kh-pend": ("none", "pending"),
        "kh-fail": ("none", "refused"),
        "kh-org": ("org_only", "no_lookup"),
    }
    assert rows["kh-org"]["org"] is None  # an org with no name: none to show


def test_attribution_worker_org_only(dataset, pg_client_for):
    """A cloud-session worker's token is looked up at its session (issue #135): once a lookup names its
    organization, its calls move from unresolved (no lookup) to org only, still a worker's, and its reason line's
    inputs are the org-only worker's (no lookup names a person for it)."""
    calls(dataset, 3, "kh-wrk", "sk-ant…wrk1", ["2026-11-01"], user_agent="claude-code/2.1.335")
    dataset.credential(
        at("2026-11-01", 0),
        "kh-wrk",
        "sk-ant…wrk1",
        "no_lookup",
        credential_type="anthropic-worker",
        client="claude-code/2.1.335",
    )
    dataset.credential(
        at("2026-11-02", 0),
        "kh-wrk",
        "sk-ant…wrk1",
        "org_only",
        credential_type="anthropic-worker",
        client="claude-code/2.1.335",
        org_id=ORG,
    )
    client = pg_client_for(dataset)
    d = get(client).json()["data"]
    assert d["headline"] == {"modelCalls": 3, "attributedToPerson": 0, "attributedToOrgOnly": 3, "unattributed": 0}
    row = {x["credentialId"]: x for x in d["unresolved"]["rows"]}["kh-wrk"]
    assert (row["attribution"], row["reason"], row["credentialType"]) == (
        "org_only",
        "no_lookup",
        "cloud_session_worker",
    )


def test_attribution_reason_inputs(dataset, pg_client_for):
    """Every row carries what its reason line needs (handoff §11U Reason lines; a missing variable drops its
    clause, so none is ever printed empty): a provider and type the UI names, a hint, a client, and per
    reason its status, attempts and times."""
    partial(dataset)
    client = pg_client_for(dataset)
    rows = get(client, pageSize=200).json()["data"]["unresolved"]["rows"]
    assert len(rows) == 10
    for x in rows:
        assert x["provider"] in {"anthropic", "openai", "google"} and x["credentialType"] in TYPES
        assert x["reason"] in REASONS and x["client"]["name"] and x["host"]
        # A hint, but for the calls with no credential; `otherKind` exactly for the type `other` (§11V.9).
        assert (x["keyHint"] is None) == (x["otherKind"] == "no_credential")
        assert (x["otherKind"] is not None) == (x["credentialType"] == "other")
        detail = x["reasonDetail"]
        if x["reason"] == "invalid":
            assert detail["httpStatus"] == 401
        if x["reason"] == "unreachable":
            assert detail["attempts"] and detail["nextAttemptAt"] and detail["lastAttemptAt"]
        if x["reason"] != "pending" and x["otherKind"] != "no_credential":
            assert detail["lastAttemptAt"]
        else:
            assert detail == _no_detail()


def test_attribution_filters_and_page(dataset, pg_client_for):
    partial(dataset)
    client = pg_client_for(dataset)

    def ids(**params) -> list[str]:
        return [x["credentialId"] for x in get(client, **params).json()["data"]["unresolved"]["rows"]]

    assert ids(reason="unreachable") == ["kh-down", "kh-chal"]
    assert ids(provider="openai") == ["kh-svc", "kh-chal"]
    assert ids(provider="anthropic", type="api_key") == ["kh-key1"]
    assert ids(q="WRK1") == ["kh-wrk"]
    assert ids(q="anthropic-sdk") == ["kh-key1"]  # the client
    assert ids(type="other") == ["kh-new", "none"]
    assert ids(pageSize=3, page=2) == ["kh-wrk", "kh-new", "kh-svc"]
    got = get(client, reason="refused", provider="anthropic").json()["data"]["unresolved"]
    # The reason chips count under the other filters, never the reason's own.
    assert got["total"] == 1 and got["byReason"]["unreachable"] == 1 and got["byReason"]["no_lookup"] == 3
    # No sort (handoff §11V.7): the order is fixed, and a sort param changes nothing.
    assert ids(sort="lastSeen") == ids() and get(client, pageSize=201).status_code == 422


def test_attribution_hour_bins(dataset, pg_client_for):
    """A range of 48 h or less is binned by the hour, from the credentials' hours."""
    partial(dataset)
    client = pg_client_for(dataset)
    d = client.get(URL, params={"from": "2026-11-03T18:00:00Z", "to": "2026-11-04T18:04:59Z"}).json()["data"]
    assert d["bin"] == "hour" and len(d["trend"]) == 25 and d["trend"][0]["t"] == "2026-11-03T18:00:00Z"
    assert d["headline"]["modelCalls"] == sum(b["modelCalls"] for b in d["trend"])
    assert d["headline"]["modelCalls"] > 0


def test_overview_attribution(dataset, pg_client_for):
    """The People page's notice reads /overview (handoff §11U): the share named, the previous range's, and the
    credentials without a person."""
    partial(dataset)
    client = pg_client_for(dataset)
    a = client.get("/api/v1/overview", params={"from": FROM}).json()["data"]["attribution"]
    assert a == {"share": 100 * 180 / 197, "previousShare": 100 * 40 / 41, "unresolvedCredentials": 10}
    everything = client.get("/api/v1/overview").json()["data"]["attribution"]
    assert everything["previousShare"] is None and everything["share"] == 100 * 220 / 238


def test_unattributed_by_credential(dataset, pg_client_for):
    """/people/unattributed?credential=: a credential's sessions and calls (the row's link), out of every
    unattributed session's."""
    partial(dataset)
    other = ClaudeCode(dataset, "bbbbbbbb-0000-4000-8000-000000000003", account=None, device=None)
    other.key_hash = "kh-other"
    for _ in range(3):
        other.call(at("2026-11-02"), prompt=None)
    client = pg_client_for(dataset)
    base = "/api/v1/people/unattributed"

    def total(tab: str, **params) -> int:
        return int(client.get(f"{base}/{tab}", params=params).json()["meta"]["total"])

    assert (total("sessions"), total("requests")) == (3, 7)
    assert (total("sessions", credential="kh-sdk"), total("requests", credential="kh-sdk")) == (2, 4)
    assert (total("sessions", credential="kh-other"), total("requests", credential="kh-other")) == (1, 3)
    assert (total("sessions", credential="kh-unknown"), total("requests", credential="kh-unknown")) == (0, 0)
    # The Work tab (the row's link opens it): the credential's sessions, grouped by repo.
    assert (total("work"), total("work", credential="kh-sdk"), total("work", credential="kh-unknown")) == (3, 2, 0)

    # The chip's credential, echoed (handoff §11V.13): its id, hint and type; none without the filter.
    for tab in ("sessions", "work", "requests"):
        meta = client.get(f"{base}/{tab}", params={"credential": "kh-sdk"}).json()["meta"]
        assert meta["filter"] == {
            "credential": {"credentialId": "kh-sdk", "keyHint": "sk-ant…5dk3", "credentialType": "inference_only_token"}
        }
        assert client.get(f"{base}/{tab}").json()["meta"]["filter"] is None
    # Never seen: its id alone.
    unknown = client.get(f"{base}/sessions", params={"credential": "kh-unknown"}).json()["meta"]["filter"]
    assert unknown == {"credential": {"credentialId": "kh-unknown", "keyHint": None, "credentialType": "other"}}
    # The calls with no credential (the `none` row): their requests.
    assert total("requests", credential="none") == 1


# --- scale ---------------------------------------------------------------------------------------------------

SCALE_CREDENTIALS, SCALE_DAYS = 1500, 30


def test_attribution_at_scale(dataset, pg_client_for):
    """/attribution reads every credential's day rows in the range (owner decision 1, 2026-12-01): at 1,500
    credentials, each active every day for 30 days (45,000 cred_days rows, a quarter without a person, each
    with sessions), one read of a 30-day range, filtered and not, and the 14-day People window. Timed; recorded
    in docs/PIPELINE.md §6.4."""
    import time

    import psycopg

    client = pg_client_for(dataset)
    now_day = 1_793_750_400 * 10**9  # 2026-11-04T00:00Z
    with psycopg.connect(client.app.state.store.dsn, autocommit=True) as conn:
        conn.execute(
            """INSERT INTO credentials (key_hash, key_hint, account_id, org_id, org_name, source, first_ns,
                 verified_ns, outcome, http_status, attempts, last_attempt_ns, next_attempt_ns, credential_type,
                 provider, host, client)
               SELECT 'kh-' || i, 'sk-ant…' || lpad(to_hex(i), 4, '0'),
                 CASE WHEN i %% 4 <> 0 THEN 'acct-' || i END, CASE WHEN i %% 8 = 4 THEN 'org-1' END,
                 CASE WHEN i %% 8 = 4 THEN 'Northwind Labs' END, 'lookup', %(t0)s, %(t0)s,
                 CASE WHEN i %% 4 <> 0 THEN 'person' WHEN i %% 8 = 4 THEN 'org_only' ELSE 'refused' END,
                 CASE WHEN i %% 8 = 0 THEN 403 END, CASE WHEN i %% 8 = 0 THEN 1 END, %(t0)s, %(t0)s + 3600000000000,
                 CASE WHEN i %% 8 = 4 THEN 'anthropic-key' ELSE 'anthropic-oauth' END, 'anthropic', 'api.anthropic.com',
                 'claude-cli/2.1.308'
               FROM generate_series(1, %(n)s) i""",
            {"n": SCALE_CREDENTIALS, "t0": now_day - SCALE_DAYS * 86400 * 10**9},
        )
        conn.execute(
            """INSERT INTO cred_days (key_hash, day_ns, provider, inference, calls, first_ns, last_ns)
               SELECT 'kh-' || i, %(now)s - d * 86400000000000, 'anthropic', 10 + i %% 7, 12 + i %% 7,
                 %(now)s - d * 86400000000000 + 3600000000000, %(now)s - d * 86400000000000 + 7200000000000
               FROM generate_series(1, %(n)s) i, generate_series(0, %(days)s - 1) d""",
            {"n": SCALE_CREDENTIALS, "days": SCALE_DAYS, "now": now_day},
        )
        conn.execute(
            """INSERT INTO session_credentials (session_id, key_hash, first_ns, last_ns)
               SELECT 's-' || i || '-' || d, 'kh-' || i, %(now)s - d * 86400000000000, %(now)s - d * 86400000000000 + 1
               FROM generate_series(1, %(n)s) i, generate_series(0, %(days)s - 1, 3) d""",
            {"n": SCALE_CREDENTIALS, "days": SCALE_DAYS, "now": now_day},
        )
        conn.execute("ANALYZE")

    def timed(**params) -> tuple[float, dict]:
        best, body = float("inf"), {}
        for _ in range(3):
            t = time.perf_counter()
            r = client.get(URL, params=params)
            best = min(best, time.perf_counter() - t)
            assert r.status_code == 200, r.text
            body = r.json()
        return best, body

    month, d = timed(**{"from": "2026-10-05T18:00:00Z"})
    assert d["data"]["headline"]["modelCalls"] > 0 and d["data"]["unresolved"]["total"] == SCALE_CREDENTIALS // 4
    filtered, _ = timed(**{"from": "2026-10-05T18:00:00Z", "reason": "refused", "q": "sk-ant"})
    fortnight, _ = timed(**{"from": FROM})
    print(
        f"\n/attribution at {SCALE_CREDENTIALS:,} credentials × {SCALE_DAYS} days: 30-day range "
        f"{month * 1000:.0f} ms, filtered {filtered * 1000:.0f} ms, 14-day window {fortnight * 1000:.0f} ms"
    )
    assert month < 2.0, f"a 30-day /attribution read took {month:.2f} s"


def test_attribution_filtered(dataset, pg_client_for, write_sample):
    """The list filtered to a provider and type (handoff §11V.7: the Type menu, or a breakdown link): its rows and
    reason counts are the filter's; the headline and breakdown stay the range's."""
    partial(dataset)
    client = pg_client_for(dataset)
    client.app.state.directories = frozenset({"anthropic"})
    r = get(client, provider="anthropic", type="api_key")
    write_sample(client, r, "filtered")
    d = r.json()["data"]
    assert [x["credentialId"] for x in d["unresolved"]["rows"]] == ["kh-key1"] and d["unresolved"]["total"] == 1
    assert d["unresolved"]["byReason"]["no_lookup"] == 1 and sum(d["unresolved"]["byReason"].values()) == 1
    assert d["headline"]["modelCalls"] == 197
