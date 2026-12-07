"""Chatter retention (docs/PIPELINE.md §5.5): the calls it retired still count in every total (the overview's
requests, /status's first request), and the request log lists and pages through only the calls still stored."""

import urllib.parse

from tests import pgdb
from tests.builders import ACCOUNT, Dataset
from tests.conftest import PgDataset, make_client, pg_admin
from tests.test_directory import S1, person

# What RetireChatter leaves once every analytics call is retired: their credential cells in retired_cred and the
# rollups' r_ columns, the calls gone.
RETIRE_ANALYTICS = (
    """INSERT INTO retired_cred SELECT key_hash, minute_ns, kind, hidden, agent, agent_call, provider, n, n_tx,
       inference, first_ns, last_ns FROM cred_minutes WHERE kind = 'analytics'""",
    """UPDATE cred_minutes SET r_n = n, r_n_tx = n_tx, r_inference = inference, n = 0, n_tx = 0, inference = 0
       WHERE kind = 'analytics'""",
    """UPDATE cred_hours SET r_n = n, r_n_tx = n_tx, r_inference = inference, n = 0, n_tx = 0, inference = 0
       WHERE kind = 'analytics'""",
    "DELETE FROM calls WHERE kind = 'analytics'",
)


def test_retired_chatter_counts_in_totals_not_in_the_log(tmp_path):
    ds = Dataset(tmp_path / "data")
    person(ds, S1)
    pg = PgDataset(pg_admin(), ds.write())
    try:
        base = f"/api/v1/people/{urllib.parse.quote(ACCOUNT, safe='')}/requests"
        store = pg.store()
        client = make_client(store)
        before = client.get("/api/v1/overview").json()["data"]["requests"]
        first = client.get("/api/v1/status").json()["data"]["firstRequestAt"]
        log = client.get(f"{base}?pageSize=200").json()
        assert before == 2 + 3 and log["kindCounts"].get("analytics") == 3
        store.close()

        with pgdb.connect(pg.dsn) as conn:
            pgdb.execute(conn, *RETIRE_ANALYTICS)
        store = pg.store()
        client = make_client(store)
        assert client.get("/api/v1/overview").json()["data"]["requests"] == before
        assert client.get("/api/v1/status").json()["data"]["firstRequestAt"] == first
        log = client.get(f"{base}?pageSize=200").json()
        assert "analytics" not in log["kindCounts"]
        assert log["meta"]["total"] == len(log["data"]) == 2 and {r["kind"] for r in log["data"]} == {"model"}
        # Paging by one: every page holds its row, none is short.
        pages = [client.get(f"{base}?pageSize=1&page={p}").json()["data"] for p in (1, 2, 3)]
        assert [len(p) for p in pages] == [1, 1, 0]
        store.close()
    finally:
        pg.close()
