"""GET /attribution/credentials/{credentialId} (handoff §11V, endpoint #20): the credential drawer. The row the
list shows, its calls by UTC day over the range, and its latest five lookups. Synthetic credentials only."""

from tests.test_attribution import FROM, ORG, partial
from tests.test_session import error_on_query

URL = "/api/v1/attribution/credentials"


def get(client, cid: str, **params):
    return client.get(f"{URL}/{cid}", params={"from": FROM, **params})


def test_credential_with_sessions(dataset, pg_client_for, write_sample):
    partial(dataset)
    client = pg_client_for(dataset)
    r = get(client, "kh-sdk")
    write_sample(client, r, "withSessions")
    d = r.json()["data"]
    assert (d["credentialId"], d["keyHint"], d["reason"], d["attribution"], d["sessions"]) == (
        "kh-sdk",
        "sk-ant…5dk3",
        "refused",
        "org_only",
        2,
    )
    # Every UTC day of the range, oldest first; its model calls on the day they were made.
    assert len(d["callsByDay"]) == 15 and d["callsByDay"][0]["t"] == "2026-10-21T00:00:00Z"
    nov2 = next(b for b in d["callsByDay"] if b["t"] == "2026-11-02T00:00:00Z")
    assert (nov2["calls"], nov2["modelCalls"]) == (4, 4)
    assert sum(b["calls"] for b in d["callsByDay"]) == d["calls"]
    assert d["lookups"] == [{"at": "2026-11-02T08:00:00Z", "outcome": "org_only", "httpStatus": None}]


def test_credential_no_sessions(dataset, pg_client_for, write_sample):
    """An API key's script: no session. Its lookups, newest first, five at most."""
    partial(dataset)
    for i in range(6):  # six more lookups of kh-down, a minute apart
        dataset.credential(
            f"2026-11-04T09:0{i}:00",
            "kh-down",
            "sk-ant…d0a2",
            "unreachable",
            credential_type="anthropic-oauth",
            http_status=502,
            attempts=4 + i,
            retry_s=60,
        )
    client = pg_client_for(dataset)
    r = get(client, "kh-key1")
    write_sample(client, r, "noSessions")
    d = r.json()["data"]
    assert (d["sessions"], d["calls"], d["modelCalls"], d["org"]) == (0, 3, 3, {"name": "Northwind Labs"})
    down = get(client, "kh-down").json()["data"]["lookups"]
    assert [x["at"] for x in down] == [f"2026-11-04T09:0{i}:00Z" for i in (5, 4, 3, 2, 1)]
    assert {x["outcome"] for x in down} == {"unreachable"} and {x["httpStatus"] for x in down} == {502}


def test_credential_no_credential(dataset, pg_client_for, write_sample):
    """The calls with no credential (`none`): no hint, no lookups."""
    partial(dataset)
    client = pg_client_for(dataset)
    r = get(client, "none")
    write_sample(client, r, "noCredential")
    d = r.json()["data"]
    assert (d["keyHint"], d["otherKind"], d["lookups"], d["modelCalls"]) == (None, "no_credential", [], 1)


def test_credential_unrecognized(dataset, pg_client_for, write_sample):
    """A kind of credential no lookup knows: recorded, type `other`."""
    partial(dataset)
    dataset.credential(
        "2026-10-26T08:00:00",
        "kh-xyz",
        "sk-ant-xyz…90aa",
        "no_lookup",
        credential_type="other",
        client="python-httpx/0.27.2",
    )
    for m in range(3):
        dataset.model_call(f"2026-10-26T08:1{m}:00", "kh-xyz", "sk-ant-xyz…90aa", user_agent="python-httpx/0.27.2")
    client = pg_client_for(dataset)
    r = get(client, "kh-xyz")
    write_sample(client, r, "unrecognized")
    d = r.json()["data"]
    assert (d["credentialType"], d["otherKind"], d["reason"], d["modelCalls"]) == (
        "other",
        "unrecognized",
        "no_lookup",
        3,
    )
    assert d["lookups"] == [{"at": "2026-10-26T08:00:00Z", "outcome": "no_lookup", "httpStatus": None}]


def test_credential_not_recorded(dataset, pg_client_for, write_sample):
    """Seen, no lookup recorded yet: its hint and client from its newest call."""
    partial(dataset)
    client = pg_client_for(dataset)
    r = get(client, "kh-new")
    write_sample(client, r, "notRecorded")
    d = r.json()["data"]
    assert (d["otherKind"], d["reason"], d["lookups"], d["keyHint"]) == ("not_recorded", "pending", [], "sk-ant…e3w7")


def test_credential_error(dataset, pg_client_for, write_sample, monkeypatch):
    client = pg_client_for(dataset, raise_server_exceptions=False)
    error_on_query(client, monkeypatch)
    write_sample(client, get(client, "kh-sdk"), "error", status=500)


def test_credential_not_found(dataset, pg_client_for):
    """A credential with no model calls in the range, or one with a person, isn't the list's: a 404."""
    partial(dataset)
    dataset.credential(
        "2026-10-25T08:00:00",
        "kh-old",
        "sk-ant…01d0",
        "refused",
        credential_type="anthropic-oauth",
        http_status=403,
        attempts=1,
    )
    client = pg_client_for(dataset)
    for cid in ("kh-unknown", "kh-ada", "kh-old"):
        r = get(client, cid)
        assert r.status_code == 404 and r.json()["error"]["code"] == "http_404", cid
    # The range bounds it: kh-key1's calls are all on Oct 28.
    assert client.get(f"{URL}/kh-key1", params={"from": "2026-11-01T00:00:00Z"}).status_code == 404
    assert ORG  # the fixture's organization (synthetic)
