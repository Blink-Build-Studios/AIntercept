"""A request's channel (person.kind_of) is the observer's endpoint catalog's, the same file and the same
matching as events.RequestChannel (aintercept/internal/events/catalog_test.go)."""

from pathlib import Path

import pytest

from aintercept_api import person

REPO = Path(__file__).resolve().parents[2]


def test_catalog_is_the_observers():
    """The API's copy is the observer's file (`make regen` copies it; check-generated fails on drift)."""
    ours = (Path(person.__file__).parent / "endpoints.json").read_text()
    assert ours == (REPO / "aintercept/internal/events/endpoints.json").read_text()


@pytest.mark.parametrize(
    ("host", "method", "path", "want"),
    [
        ("api.anthropic.com", "POST", "/v1/messages?beta=true", "model"),
        ("api.anthropic.com", "POST", "/v1/messages/count_tokens", "count"),
        ("api.anthropic.com", "POST", "/api/event_logging/v2/batch", "analytics"),
        ("api.anthropic.com", "GET", "/api/oauth/profile", "account"),
        ("api.anthropic.com", "GET", "/api/oauth/organizations/o1/plugins/list-plugins", "catalog"),
        ("api.anthropic.com", "POST", "/v1/code/sessions/cse_1/worker/events", "session_events"),
        ("api.anthropic.com", "PUT", "/v1/code/sessions/cse_1/worker", "session"),
        ("api.anthropic.com", "POST", "/v1/code/sessions/cse_1/bridge", "auth"),
        ("api.anthropic.com", "POST", "/api/claude_code/metrics", "metrics"),
        ("api.anthropic.com", "POST", "/api/frame/deploy/direct", "content"),
        ("API.Anthropic.com", "get", "/api/desktop/darwin/arm64/squirrel/update#x", "infra"),
        ("claude.ai", "POST", "/api/organizations/o1/chat_conversations/c1/completion", "model"),
        ("claude.ai", "GET", "/api/organizations/o1/chat_conversations/c1", "session"),
        ("chatgpt.com", "POST", "/backend-api/codex/responses", "model"),
        ("chatgpt.com", "POST", "/backend-api/codex/alpha/search", "search"),
        ("ab.chatgpt.com", "POST", "/otlp/v1/metrics", "metrics"),
        ("api.openai.com", "POST", "/v1/chat/completions", "model"),
        ("generativelanguage.googleapis.com", "POST", "/v1beta/models/gemini-x:generateContent", "model"),
        ("api.anthropic.com", "GET", "/api/never_seen", "unknown"),
        ("new.example", "POST", "/v1/messages", "unknown"),
        (None, None, "/v1/messages", "unknown"),
    ],
)
def test_kind_of(host, method, path, want):
    assert person.kind_of(host, method, path) == want


@pytest.mark.parametrize(
    ("pattern", "path", "want"),
    [
        ("/api/organizations/*", "/api/organizations/o1", True),
        ("/api/organizations/*", "/api/organizations", False),
        ("/api/organizations/*", "/api/organizations//", False),
        ("/v1/code/**", "/v1/code", True),
        ("/v1/code/**", "/v1/codex", False),
        ("/a/b", "/a/b/c", False),
    ],
)
def test_match(pattern, path, want):
    assert person._match(pattern.strip("/").split("/"), path.strip("/").split("/")) is want
