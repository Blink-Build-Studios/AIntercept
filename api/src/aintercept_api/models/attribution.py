"""The Attribution page (handoff §11U, endpoint #19): who is behind each model call, and the credentials without a
person. The UI owns every sentence: the API sends codes (a provider, a credential type, a reason) and numbers."""

from datetime import datetime
from typing import Literal

from pydantic import Field

from aintercept_api.models.common import Envelope, Meta, Model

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


OtherKind = Literal["no_credential", "unrecognized", "not_recorded"]
"""What an `other` credential is (handoff §11V.9): calls that carry no credential, a kind of credential no lookup
knows, or one whose lookup isn't recorded yet. It picks the row's reason line, whatever its reason."""

LookupOutcome = Literal["person", "org_only", "refused", "challenged", "invalid", "unreachable", "no_lookup"]
"""A lookup's outcome as the observer records it: the provider named a person, only the organization; it refused
the lookup (401 or 403), a bot challenge answered it, it answered in a shape AIntercept doesn't know (or named no
one), it didn't answer; or no lookup was made."""


class UnresolvedCredential(Model):
    credentialId: str
    """Opaque and stable (the salted hash, never the credential; `none` for the calls with no credential): the
    drawer's and the filter's key."""
    keyHint: str | None
    """The credential's hint exactly as shown (`sk-ant…a3f9`); nothing more of it, anywhere. None for the calls
    with no credential."""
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
    serviceAccount: bool
    """The key belongs to a service, not a person (an OpenAI service-account key), from its provider and the key
    itself: it picks the service-account `no_lookup` line. The UI never reads the hint for it."""
    otherKind: OtherKind | None
    """Set exactly when `credentialType` is `other`."""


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


class CredentialDay(Model):
    t: datetime
    """The UTC day's start."""
    calls: int
    modelCalls: int


class CredentialLookup(Model):
    at: datetime
    outcome: LookupOutcome
    httpStatus: int | None = None
    """The provider's error status, when it answered with one."""


class CredentialDetail(UnresolvedCredential):
    """The credential drawer (handoff §11V): the list's row, its calls by UTC day over the range, and its lookups."""

    callsByDay: list[CredentialDay]
    """Every UTC day of the range, oldest first."""
    lookups: list[CredentialLookup]
    """The latest five, newest first; none for the calls with no credential, or before any is recorded."""


class CredentialDetailResponse(Envelope[CredentialDetail]):
    """One credential without a person (handoff §11V, endpoint #20)."""


class CredentialFilter(Model):
    """The credential a person view is filtered to (`?credential=`): its chip's `credential sk-ant…a3f9 · API key`."""

    credentialId: str
    keyHint: str | None
    """None for the calls with no credential, or one never seen."""
    credentialType: CredentialType


class ScopeFilter(Model):
    credential: CredentialFilter | None


class ScopedMeta(Meta):
    """A person view's meta, with the filter the URL set that the page shows as a chip."""

    filter: ScopeFilter | None = None
    """`credential`: the view is one credential's (`?credential=`, handoff §11V.13). None without a filter."""


class OverviewAttribution(Model):
    """The People page's AttributionNotice (handoff §11U): the share of model calls named to a person."""

    share: float | None
    """Percent of the range's model calls attributed to a person; None without any."""
    previousShare: float | None
    """The same over the range of equal length before; None without one."""
    unresolvedCredentials: int
    """Credentials with model calls in the range and no person."""
