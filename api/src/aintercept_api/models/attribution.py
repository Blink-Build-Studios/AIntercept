"""The Attribution page (handoff §11U, endpoint #19): who is behind each model call, and the credentials without a
person. The UI owns every sentence: the API sends codes (a provider, a credential type, a reason) and numbers."""

from datetime import datetime
from typing import Literal

from pydantic import Field

from aintercept_api.models.common import Envelope, Model

Provider = Literal["anthropic", "openai", "google"]
"""The company that serves a credential's calls (its host's), in the breakdown's fixed order."""

CredentialType = Literal[
    "claude_code_sign_in",
    "inference_only_token",
    "api_key",
    "claude_ai_session",
    "cloud_session_worker",
    "chatgpt_sign_in",
    "openai_api_key",
    "other",
]
"""A kind of credential, in the brief's order: a Claude Code sign-in (Anthropic OAuth), an inference-only token
(OAuth without the profile scope: `claude setup-token`, the Agent SDK's), an Anthropic API key, a claude.ai or
desktop session, a cloud-session worker's token, a ChatGPT sign-in (Codex), an OpenAI API key; `other` for one
no lookup knows, or one whose lookup isn't recorded yet."""

Reason = Literal["no_lookup", "refused", "invalid", "unreachable", "unexpected", "pending"]
"""Why a credential has no person: no endpoint names its owner (or, for an API key, the admin directory lists
none); the provider refused the lookup (403: the token can't read its own profile); it rejected the credential
(401: revoked or expired); it didn't answer (a timeout, a 5xx, a bot challenge); it answered in a shape AIntercept
doesn't know; or no lookup has been recorded yet."""


class AttributionCounts(Model):
    """Model calls (calls that ask a provider's model for a reply, whatever the client) by how far they're
    attributed: to a person, to an organization only, or to no one."""

    modelCalls: int
    attributedToPerson: int
    attributedToOrgOnly: int
    unattributed: int


class AttributionPrevious(AttributionCounts):
    """The same over the range of equal length before `from`."""

    from_: datetime = Field(alias="from")
    to: datetime


class AttributionBin(AttributionCounts):
    t: datetime
    """The bin's start: an hour, or a UTC day."""


class Directory(Model):
    """Whether a provider's admin directory (which names the person behind each API key) is configured."""

    provider: Provider
    configured: bool
    lastSyncAt: datetime | None
    """None: not reported yet."""


class CredentialTypeCounts(AttributionCounts):
    credentialType: CredentialType
    unresolvedCredentials: int
    """Its credentials with model calls in the range and no person."""


class ProviderCounts(AttributionCounts):
    provider: Provider
    credentialTypes: list[CredentialTypeCounts]
    """Its types with model calls in the range, in the brief's order."""


class ClientInfo(Model):
    name: str
    """The User-Agent's product (`claude-cli`, `anthropic-sdk-python`); `unknown` when no call named one."""
    version: str | None


class OrgName(Model):
    name: str


class ReasonDetail(Model):
    """What the newest lookup said, for the reason's sentence. Each is None when unknown: its clause is dropped."""

    httpStatus: int | None = None
    attempts: int | None = None
    """Failed lookups in a row."""
    lastAttemptAt: datetime | None = None
    nextAttemptAt: datetime | None = None
    """When it's looked up again (on its next call after this)."""
    timeoutS: float | None = None
    """Not reported yet: always None."""


class UnresolvedCredential(Model):
    credentialId: str
    """Opaque and stable (the salted hash, never the credential): the row's link and filter key."""
    keyHint: str
    """The credential's hint exactly as shown (`sk-ant…a3f9`); nothing more of it, anywhere."""
    provider: Provider
    host: str
    credentialType: CredentialType
    client: ClientInfo
    firstSeen: datetime
    lastSeen: datetime
    calls: int
    """Its calls in the range, model calls or not."""
    modelCalls: int
    sessions: int
    """Its sessions active in the range."""
    org: OrgName | None
    attribution: Literal["org_only", "none"]
    """org_only: its organization is known, its person isn't."""
    reason: Reason
    reasonDetail: ReasonDetail


class ReasonCounts(Model):
    """Credentials without a person by reason, under every filter but the reason's own (the reason chips)."""

    no_lookup: int
    refused: int
    invalid: int
    unreachable: int
    unexpected: int
    pending: int


class Unresolved(Model):
    total: int
    """The credentials the filters keep, before paging."""
    byReason: ReasonCounts
    rows: list[UnresolvedCredential]


class Attribution(Model):
    headline: AttributionCounts
    previous: AttributionPrevious | None
    """None with no model calls in the range before (or for an unbounded range)."""
    trend: list[AttributionBin]
    """Every bin of the range, oldest first."""
    bin: Literal["hour", "day"]
    """hour for a range of 48 h or less."""
    directories: list[Directory]
    byProvider: list[ProviderCounts]
    """Providers with model calls in the range, in the fixed order."""
    unresolved: Unresolved


class AttributionResponse(Envelope[Attribution]):
    """The Attribution page (handoff §11U, endpoint #19)."""


class OverviewAttribution(Model):
    """The People page's AttributionNotice (handoff §11U): the share of model calls named to a person."""

    share: float | None
    """Percent of the range's model calls attributed to a person; None without any."""
    previousShare: float | None
    """The same over the range of equal length before; None without one."""
    unresolvedCredentials: int
    """Credentials with model calls in the range and no person."""
