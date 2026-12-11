"""Optional verification of an identity-aware proxy's signed assertion.

Behind Cloudflare Access, Google IAP, oauth2-proxy and the like, the proxy
authenticates people and forwards each request with a signed JWT in a header
(`Cf-Access-Jwt-Assertion`, `X-Goog-IAP-JWT-Assertion`, …). With
AINTERCEPT_AUTH_* set, the API checks that JWT on every request (signature
against the proxy's JWKS, audience, issuer, expiry), so a misconfigured or
bypassed proxy doesn't hand everyone on the network the per-person data. It's
defense in depth: the API has no login of its own.

Off unless AINTERCEPT_AUTH_JWT_HEADER is set. /api/v1/status stays open for
probes.

/mcp can have a proxy application of its own (docs/MCP.md), with its own
audience: AINTERCEPT_MCP_AUDIENCE. Then the MCP handler accepts only that
audience, and every other route only AINTERCEPT_AUTH_AUDIENCE's (app.py decides
by the route the request is dispatched to, never by its path's spelling).
Unset, every route accepts AINTERCEPT_AUTH_AUDIENCE's.
"""

from __future__ import annotations

import os
from collections.abc import Mapping
from dataclasses import dataclass
from typing import Any, Protocol

import jwt

# Asymmetric algorithms only: the proxy signs, the API only verifies.
ALGORITHMS = ["RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512"]

# Paths served without an assertion: kubelet probes reach the pod directly.
OPEN_PATHS = frozenset({"/api/v1/status", "/healthz"})


@dataclass(frozen=True)
class AuthConfig:
    header: str
    jwks_url: str
    audience: str
    issuer: str | None
    # /mcp's own proxy application's audience(s), comma-separated; empty: /mcp takes `audience`'s.
    mcp_audience: str = ""

    @property
    def audiences(self) -> list[str]:
        """The audiences every route but /mcp accepts."""
        return _split(self.audience)

    @property
    def mcp_audiences(self) -> list[str]:
        """The audiences /mcp accepts: its own, or with none set, the other routes'."""
        return _split(self.mcp_audience) or self.audiences

    @classmethod
    def from_env(cls, env: Mapping[str, str]) -> AuthConfig | None:
        """The configuration, or None when verification is off. A partial
        configuration is an error: failing to start beats serving unchecked."""
        header = env.get("AINTERCEPT_AUTH_JWT_HEADER", "").strip()
        jwks_url = env.get("AINTERCEPT_AUTH_JWKS_URL", "").strip()
        audience = env.get("AINTERCEPT_AUTH_AUDIENCE", "").strip()
        issuer = env.get("AINTERCEPT_AUTH_ISSUER", "").strip() or None
        mcp_audience = env.get("AINTERCEPT_MCP_AUDIENCE", "").strip()
        if not (header or jwks_url or audience or issuer):
            if mcp_audience:
                raise ValueError("AINTERCEPT_MCP_AUDIENCE is checked by the identity check: set AINTERCEPT_AUTH_* too")
            return None
        missing = [n for n, v in (("JWT_HEADER", header), ("JWKS_URL", jwks_url), ("AUDIENCE", audience)) if not v]
        if jwks_url and not jwks_url.lower().startswith("https://"):
            # Keys fetched over plain HTTP could be swapped in transit, and then
            # any assertion would verify.
            raise ValueError("AINTERCEPT_AUTH_JWKS_URL must be an https:// URL")
        if missing:
            names = ", ".join(f"AINTERCEPT_AUTH_{m}" for m in missing)
            raise ValueError(f"AINTERCEPT_AUTH_* is partly set; also set {names}")
        if shared := set(_split(audience)) & set(_split(mcp_audience)):
            # The UI's token would then reach /mcp, and /mcp's the UI's routes: no separation at all.
            raise ValueError(
                f"AINTERCEPT_MCP_AUDIENCE and AINTERCEPT_AUTH_AUDIENCE share {', '.join(sorted(shared))}:"
                " each lists only its own proxy application's"
            )
        return cls(header=header, jwks_url=jwks_url, audience=audience, issuer=issuer, mcp_audience=mcp_audience)


class AuthError(Exception):
    """The request's assertion is missing or invalid (401)."""


class KeysUnavailable(Exception):
    """The proxy's signing keys couldn't be fetched (503: nothing can be verified)."""


class SigningKeys(Protocol):
    """Where verification keys come from: the proxy's JWKS (PyJWKClient)."""

    def get_signing_key_from_jwt(self, token: str) -> jwt.PyJWK: ...


class Verifier:
    def __init__(self, config: AuthConfig, jwks: SigningKeys | None = None) -> None:
        self.config = config
        # The key set is cached for an hour and refetched early when a token names
        # a key id it doesn't have (rotation), at most every 30 s (PyJWT's
        # cooldown), so unknown key ids can't make every request fetch. A short
        # timeout keeps an identity-provider outage from stalling requests.
        self.jwks: SigningKeys = jwks or jwt.PyJWKClient(config.jwks_url, cache_keys=True, lifespan=3600, timeout=3)

    def verify(self, headers: Mapping[str, str], *, mcp: bool = False) -> dict[str, Any]:
        """The verified claims of the request's assertion, for the MCP handler
        (mcp) or any other route: each accepts its own audiences. Blocking (may
        fetch the JWKS): call it off the event loop."""
        token = headers.get(self.config.header.lower(), "")
        if token.lower().startswith("bearer "):
            token = token[7:]
        if not token:
            raise AuthError(f"missing {self.config.header}")
        try:
            key = self.jwks.get_signing_key_from_jwt(token)
        except jwt.PyJWKClientConnectionError as e:
            raise KeysUnavailable(str(e)) from e
        except jwt.PyJWTError as e:  # unknown key id, malformed token or key, …
            raise AuthError(str(e)) from e
        try:
            claims: dict[str, Any] = jwt.decode(
                token,
                key.key,
                algorithms=ALGORITHMS,
                # One audience, or several comma-separated. /mcp's own proxy application (with the
                # proxy's OAuth for MCP clients, docs/MCP.md) has its own, when it's set.
                audience=self.config.mcp_audiences if mcp else self.config.audiences,
                issuer=self.config.issuer,
                options={"require": ["exp", "aud"] + (["iss"] if self.config.issuer else [])},
                leeway=30,
            )
        except jwt.PyJWTError as e:
            raise AuthError(str(e)) from e
        return claims


def _split(audiences: str) -> list[str]:
    return [a.strip() for a in audiences.split(",") if a.strip()]


def identity(claims: Mapping[str, Any]) -> str:
    """Who the assertion names, for the request log: email, else subject."""
    return str(claims.get("email") or claims.get("sub") or "")


def verifier_from_env(env: Mapping[str, str] | None = None) -> Verifier | None:
    config = AuthConfig.from_env(os.environ if env is None else env)
    return Verifier(config) if config else None
