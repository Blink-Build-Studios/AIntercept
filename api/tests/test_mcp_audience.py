"""/mcp's own audience (#139, docs/MCP.md): with AINTERCEPT_MCP_AUDIENCE set, the MCP handler accepts only
the /mcp proxy application's tokens and every other route only the UI's. The check is bound to the
handler the router dispatches to, not to a path string: no spelling of a path (a trailing slash, a
doubled slash, percent-encoding, another case) takes a UI token to MCP, or an MCP token anywhere else."""

import contextlib

import pytest
from fastapi.testclient import TestClient

from aintercept_api import mcp_server
from aintercept_api.auth import AuthConfig, Verifier
from tests.builders import ClaudeCode
from tests.conftest import PgDataset, pg_admin
from tests.test_mcp import ACCEPT, INIT, mcp_app
from tests.test_ui_and_auth import HEADER, ISSUER, FakeJWKS, keys, token  # noqa: F401 (fixture)

UI_AUD, MCP_AUD = "ui-aud", "mcp-aud"

# Every spelling of /mcp a client could send. Those the router dispatches to the MCP handler (ASGI servers
# decode %6d to m before routing) are MCP; the others reach another route, a redirect or nothing.
MCP_SPELLINGS = {
    "/mcp": True,
    "/%6dcp": True,
    "/%6Dcp": True,
    "/mcp/": False,  # the router's redirect to /mcp, or with the UI served, the UI
    "//mcp": False,
    "/MCP": False,
    "/Mcp": False,
    "/mcp%2F": False,
    "/mcp/x": False,
}
# And of an /api/v1 route.
API_SPELLINGS = ["/api/v1/people", "/%61pi/v1/people", "/api/v1/%70eople", "/api/v1/people/", "//api/v1/people"]
API_SPELLINGS += ["/API/v1/people", "/api/V1/people"]


@pytest.fixture
def pg(dataset):
    ClaudeCode(dataset, "11111111-1111-4111-8111-111111111111").call("2026-11-04T09:01:00")
    root = dataset.write()
    root.mkdir(parents=True, exist_ok=True)
    p = PgDataset(pg_admin(), root)
    yield p
    p.close()


@contextlib.contextmanager
def client(pg, keys, tmp_path, mcp_audience=MCP_AUD, audience=UI_AUD, ui_dir=None):  # noqa: F811
    cfg = AuthConfig(
        header=HEADER,
        jwks_url="https://unused.example/certs",
        audience=audience,
        issuer=ISSUER,
        mcp_audience=mcp_audience,
    )
    env = {"AINTERCEPT_MCP_ENABLED": "1", "AINTERCEPT_MCP_AUDIT_SPOOL": str(tmp_path / "spool")}
    store = pg.store()
    try:
        app = mcp_app(store, env, auth=Verifier(cfg, jwks=FakeJWKS(keys[0])), ui_dir=ui_dir)
        with TestClient(app, base_url="http://testserver", follow_redirects=False) as c:
            yield c
    finally:
        store.close()


def post_mcp(c, path, tok):
    return c.post("http://testserver" + path, headers={**ACCEPT, HEADER: tok}, json=INIT)


def is_mcp(r):
    return r.status_code == 200 and "serverInfo" in r.text


@pytest.fixture
def ui(tmp_path):
    d = tmp_path / "ui"
    d.mkdir()
    (d / "index.html").write_text("<!doctype html><title>AIntercept</title>")
    return d


def test_each_route_takes_only_its_own_audience(pg, keys, tmp_path):  # noqa: F811
    with client(pg, keys, tmp_path) as c:
        mcp_tok, ui_tok = token(keys[0], aud=MCP_AUD), token(keys[0], aud=UI_AUD)
        assert is_mcp(post_mcp(c, "/mcp", mcp_tok))
        assert c.get("/api/v1/people", headers={HEADER: mcp_tok}).status_code == 401
        assert post_mcp(c, "/mcp", ui_tok).status_code == 401
        assert c.get("/api/v1/people", headers={HEADER: ui_tok}).status_code == 200
        # A token naming both audiences is each app's, so it's accepted on both.
        both = token(keys[0], aud=[UI_AUD, MCP_AUD])
        assert is_mcp(post_mcp(c, "/mcp", both)) and c.get("/api/v1/people", headers={HEADER: both}).status_code == 200


@pytest.mark.parametrize("serve_ui", [False, True])
@pytest.mark.parametrize("path", list(MCP_SPELLINGS))
def test_no_spelling_of_mcp_takes_the_uis_token(pg, keys, tmp_path, ui, path, serve_ui):  # noqa: F811
    """Each spelling of /mcp, with each token: the UI's never reaches MCP; the MCP app's reaches it by
    each spelling the router dispatches to it, and is refused (401) by every other."""
    with client(pg, keys, tmp_path, ui_dir=ui if serve_ui else None) as c:
        ui_r = post_mcp(c, path, token(keys[0], aud=UI_AUD))
        assert not is_mcp(ui_r), (path, ui_r.status_code)
        if MCP_SPELLINGS[path]:
            assert ui_r.status_code == 401
        mcp_r = post_mcp(c, path, token(keys[0], aud=MCP_AUD))
        if MCP_SPELLINGS[path]:
            assert is_mcp(mcp_r), (path, mcp_r.status_code)
        else:
            assert mcp_r.status_code == 401, (path, mcp_r.status_code)
        # Other methods on the handler (a 405, or the GET stream) are the handler's too: its audience.
        if MCP_SPELLINGS[path]:
            ui_tok = {**ACCEPT, HEADER: token(keys[0], aud=UI_AUD)}
            for method in ("GET", "PUT", "DELETE"):
                r = c.request(method, "http://testserver" + path, headers=ui_tok)
                assert r.status_code == 401, (method, path)


@pytest.mark.parametrize("serve_ui", [False, True])
@pytest.mark.parametrize("path", API_SPELLINGS)
def test_no_spelling_of_an_api_route_takes_the_mcp_token(pg, keys, tmp_path, ui, path, serve_ui):  # noqa: F811
    with client(pg, keys, tmp_path, ui_dir=ui if serve_ui else None) as c:
        r = c.get("http://testserver" + path, headers={HEADER: token(keys[0], aud=MCP_AUD)})
        assert r.status_code == 401, (path, r.status_code)
        r = c.get("http://testserver" + path, headers={HEADER: token(keys[0], aud=UI_AUD)})
        assert r.status_code != 401, (path, r.status_code)


def test_the_mcp_token_is_refused_by_the_ui_too(pg, keys, tmp_path, ui):  # noqa: F811
    with client(pg, keys, tmp_path, ui_dir=ui) as c:
        for path in ("/", "/people", "/assets/x.js"):
            assert c.get(path, headers={HEADER: token(keys[0], aud=MCP_AUD)}).status_code == 401, path
            assert c.get(path, headers={HEADER: token(keys[0], aud=UI_AUD)}).status_code == 200, path


def test_unset_keeps_todays_behaviour(pg, keys, tmp_path):  # noqa: F811
    """Without AINTERCEPT_MCP_AUDIENCE, every route takes every AINTERCEPT_AUTH_AUDIENCE audience."""
    with client(pg, keys, tmp_path, mcp_audience="", audience=f"{UI_AUD},{MCP_AUD}") as c:
        for aud in (UI_AUD, MCP_AUD):
            assert is_mcp(post_mcp(c, "/mcp", token(keys[0], aud=aud))), aud
            assert c.get("/api/v1/people", headers={HEADER: token(keys[0], aud=aud)}).status_code == 200, aud
        assert post_mcp(c, "/mcp", token(keys[0], aud="other")).status_code == 401


def test_the_handler_checks_the_audience_itself():
    """The MCP handler refuses a request whose verified claims don't name /mcp's audience, whatever
    sent it there: the check is on the handler, not only in front of it."""
    import asyncio

    reached = []

    async def endpoint(scope, receive, send):
        reached.append(scope["path"])

    def run(claims):
        sent = []

        async def send(m):
            sent.append(m)

        scope = {"type": "http", "path": "/anything", "state": {"claims": claims} if claims is not None else {}}

        async def receive():
            return {"type": "http.request"}

        asyncio.run(mcp_server.McpAudience(endpoint, [MCP_AUD])(scope, receive, send))
        return sent[0]["status"] if sent else 200

    assert run({"aud": MCP_AUD}) == 200 and run({"aud": [UI_AUD, MCP_AUD]}) == 200
    assert run({"aud": UI_AUD}) == 401 and run({}) == 401 and run(None) == 401 and run({"aud": 7}) == 401
    assert reached == ["/anything", "/anything"]


def test_config_from_env():
    base = {
        "AINTERCEPT_AUTH_JWT_HEADER": HEADER,
        "AINTERCEPT_AUTH_JWKS_URL": "https://x/certs",
        "AINTERCEPT_AUTH_AUDIENCE": UI_AUD,
    }
    cfg = AuthConfig.from_env(base | {"AINTERCEPT_MCP_AUDIENCE": f"{MCP_AUD}, mcp-2"})
    assert cfg is not None and cfg.audiences == [UI_AUD] and cfg.mcp_audiences == [MCP_AUD, "mcp-2"]
    unset = AuthConfig.from_env(base)
    assert unset is not None and unset.mcp_audiences == [UI_AUD]
    with pytest.raises(ValueError, match="AINTERCEPT_MCP_AUDIENCE is checked by the identity check"):
        AuthConfig.from_env({"AINTERCEPT_MCP_AUDIENCE": MCP_AUD})
    with pytest.raises(ValueError, match=f"share {UI_AUD}"):
        AuthConfig.from_env(base | {"AINTERCEPT_MCP_AUDIENCE": f"{MCP_AUD},{UI_AUD}"})
