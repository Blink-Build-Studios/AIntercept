// Attribution (handoff §11U): who is behind each model call. The UI owns this copy; the API
// sends codes (a reason, a credential type, a provider) and the numbers.
//
// The types below mirror §11U's draft of GET /attribution (endpoint #19). Its contract is being
// built separately: once it lands, they are tied to the generated API types (api/types.ts) and
// these local copies go.
import { formatCount, formatDuration, formatPoints, formatShare } from "./format";
import { formatDay, formatDayTime, formatTime } from "./time";

/** A provider that issues credentials. Mirrors §11U `Provider`; to be the generated type. */
export type AttributionProvider = "anthropic" | "openai" | "google";
/** Providers in their fixed order (§11U Breakdown). */
export const PROVIDER_ORDER: readonly AttributionProvider[] = ["anthropic", "openai", "google"];
export const PROVIDER_NAME: Record<AttributionProvider, string> = { anthropic: "Anthropic", openai: "OpenAI", google: "Google" };

/** A kind of credential. Mirrors §11U `CredentialType`; to be the generated type. */
export type CredentialType =
  | "claude_code_sign_in"
  | "inference_only_token"
  | "api_key"
  | "claude_ai_session"
  | "cloud_session_worker"
  | "chatgpt_sign_in"
  | "openai_api_key";
/** Credential types in the brief's order (§11U Breakdown, CompAttribution). */
export const CREDENTIAL_TYPE_ORDER: readonly CredentialType[] = [
  "claude_code_sign_in",
  "inference_only_token",
  "api_key",
  "claude_ai_session",
  "cloud_session_worker",
  "chatgpt_sign_in",
  "openai_api_key",
];
/** A type's name as a row label: `Claude Code sign-in`. */
export const CREDENTIAL_TYPE_NAME: Record<CredentialType, string> = {
  claude_code_sign_in: "Claude Code sign-in",
  inference_only_token: "Inference-only token",
  api_key: "API key",
  claude_ai_session: "claude.ai / desktop session",
  cloud_session_worker: "Cloud-session worker",
  chatgpt_sign_in: "ChatGPT sign-in",
  openai_api_key: "OpenAI API key",
};
/** A type mid-sentence, with its article (§11U: lower case, proper nouns kept): `an inference-only token`. */
const CREDENTIAL_TYPE_PHRASE: Record<CredentialType, string> = {
  claude_code_sign_in: "a Claude Code sign-in",
  inference_only_token: "an inference-only token",
  api_key: "an API key",
  claude_ai_session: "a claude.ai / desktop session",
  cloud_session_worker: "a cloud-session worker token",
  chatgpt_sign_in: "a ChatGPT sign-in",
  openai_api_key: "an OpenAI API key",
};
const API_KEY_TYPES: ReadonlySet<CredentialType> = new Set(["api_key", "openai_api_key"]);
const PROVIDER_ARTICLE: Record<AttributionProvider, string> = { anthropic: "an", openai: "an", google: "a" };

/** Why a credential has no person. Mirrors §11U `Reason`; to be the generated type. */
export type Reason = "no_lookup" | "refused" | "invalid" | "unreachable" | "unexpected" | "pending";
export const REASONS: readonly Reason[] = ["no_lookup", "refused", "invalid", "unreachable", "unexpected", "pending"];
/** The ReasonChip's words (shown in caps). */
export const REASON_LABEL: Record<Reason, string> = {
  no_lookup: "no lookup",
  refused: "refused",
  invalid: "invalid",
  unreachable: "unreachable",
  unexpected: "unexpected",
  pending: "pending",
};
/** The reason filters' order (CompAttribution UnresolvedFilters). */
export const REASON_FILTER_ORDER: readonly Reason[] = ["refused", "no_lookup", "unexpected", "unreachable", "invalid", "pending"];

/** Model calls in a range, by how far they are attributed. Mirrors §11U `Counts` (person = attributedToPerson, …). */
export type AttributionCounts = { modelCalls: number; person: number; orgOnly: number; unattributed: number };
/** One trend bin (§11U `trend[]`). */
export type AttributionBin = { t: string } & AttributionCounts;
export type TrendBin = "hour" | "day";

/** The lookup log's detail for a reason (§11U `reasonDetail`). */
export type ReasonDetail = { httpStatus?: number; attempts?: number; lastAttemptAt?: string; nextAttemptAt?: string; timeoutS?: number };

/** A credential without a person (§11U `unresolved.rows[]`). Only `keyHint` of the credential is ever shown. */
export type UnresolvedCredential = {
  /** Opaque and stable: the row's link and filter key, never the credential. */
  credentialId: string;
  /** Exactly as the API sends it (`sk-ant…a3f9`); nothing more of the credential, anywhere. */
  keyHint: string;
  provider: AttributionProvider;
  host: string;
  credentialType: CredentialType;
  client: { name: string; version: string | null };
  firstSeen: string;
  lastSeen: string;
  calls: number;
  modelCalls: number;
  sessions: number;
  org: { name: string } | null;
  attribution: "org_only" | "none";
  reason: Reason;
  reasonDetail: ReasonDetail;
};

/** Whether a provider's admin directory is set up (§11U `directories[]`). */
export type Directory = { provider: AttributionProvider; configured: boolean; lastSyncAt: string | null };

export type UnresolvedSort = "modelCalls" | "firstSeen" | "lastSeen";
export const SORT_LABEL: Record<UnresolvedSort, string> = { modelCalls: "model calls", firstSeen: "first seen", lastSeen: "last seen" };

// --- shares -----------------------------------------------------------------------------------

/** A part of model calls as a percentage; null without traffic. */
export const shareOf = (part: number, total: number): number | null => (total > 0 ? (100 * part) / total : null);

/** The ShareBar's accessible name: `96.1% to a person, 1.4% org only, 2.5% unattributed`. */
export function shareBarLabel(c: AttributionCounts): string {
  if (c.modelCalls <= 0) return "no model calls";
  const s = (n: number) => formatShare(shareOf(n, c.modelCalls));
  return `${s(c.person)} to a person, ${s(c.orgOnly)} org only, ${s(c.unattributed)} unattributed`;
}

/** A drop this large (in points, as shown) is a regression: --danger (§11U; open question 2). */
export const REGRESSION_PTS = 1.0;

export type DeltaKind = "drop" | "smallDrop" | "rise" | "same" | "noPrevious" | "empty";
/** `lead`: the --danger part, only for a drop of REGRESSION_PTS or more; `text`: the muted rest. */
export type Delta = { kind: DeltaKind; lead: string | null; text: string };

/**
 * The change against the previous range of equal length (§11U Delta). Shares are percentages;
 * `range` is the window's label (`14d`). The threshold applies to the delta as shown (one
 * decimal), so `▼ 1.0 pts` is always a regression. `withPrevious: false` (the People notice)
 * leaves out the previous share.
 */
export function deltaLine(current: number | null, previous: number | null, range: string, withPrevious = true): Delta {
  if (current === null) return { kind: "empty", lead: null, text: "nothing to compare" };
  if (previous === null) return { kind: "noPrevious", lead: null, text: "no earlier traffic to compare" };
  const d = Math.round((current - previous) * 10) / 10;
  const vs = `vs previous ${range}${withPrevious ? ` (${formatShare(previous)})` : ""}`;
  if (d === 0) return { kind: "same", lead: null, text: `= same as previous ${range}` };
  if (d <= -REGRESSION_PTS) return { kind: "drop", lead: `▼ ${formatPoints(d)}`, text: vs };
  if (d < 0) return { kind: "smallDrop", lead: null, text: `▼ ${formatPoints(d)} ${vs}` };
  return { kind: "rise", lead: null, text: `▲ ${formatPoints(d)} ${vs}` };
}

// --- reason lines -----------------------------------------------------------------------------

/** A run of text, or a command to set as code (`claude setup-token`). */
export type Segment = string | { code: string };
/** Why a credential has no name, and what the admin can do (null: nothing to say, §11U "—"). */
export type ReasonLine = { why: Segment[]; action: string | null };
export type ReasonInput = Pick<UnresolvedCredential, "reason" | "provider" | "credentialType" | "keyHint" | "reasonDetail">;

export const plainText = (segments: Segment[]): string => segments.map((s) => (typeof s === "string" ? s : s.code)).join("");

/** `(403)`, or nothing: the status in brackets when there is one (§11U Voice). */
const status = (d: ReasonDetail) => (d.httpStatus ? ` (${d.httpStatus})` : "");
/** OpenAI's service-account keys start `sk-svcacct` (their documented prefix); the hint keeps it. */
const isServiceAccountKey = (r: ReasonInput) => r.provider === "openai" && r.keyHint.startsWith("sk-svcacct");
const NOTHING_YET = "Nothing to do yet. Named automatically once a lookup exists.";

/**
 * The reason lines (handoff §11U "Reason lines"): `reason` first; for `no_lookup`, the credential
 * type and whether the provider's admin directory is configured pick the line. A missing variable
 * drops its clause; no slot is ever printed empty. Times are §3.3's, against `now`.
 */
export function reasonLine(r: ReasonInput, directoryConfigured: boolean, now: Date = new Date()): ReasonLine {
  const p = PROVIDER_NAME[r.provider];
  const d = r.reasonDetail;
  switch (r.reason) {
    case "pending":
      return { why: [d.lastAttemptAt ? `Lookup in progress, started ${formatTime(d.lastAttemptAt, now)}.` : "Lookup in progress."], action: null };
    case "unreachable": {
      const cause = d.timeoutS ? ` (timeout after ${formatDuration(d.timeoutS * 1000)})` : d.httpStatus ? ` (HTTP ${d.httpStatus})` : "";
      const tries = d.attempts ? `${formatCount(d.attempts)} ${d.attempts === 1 ? "try" : "tries"} so far` : "";
      const next = d.nextAttemptAt ? `next at ${formatTime(d.nextAttemptAt, now)}` : "";
      const retry = [tries, next].filter(Boolean).join(", ");
      return {
        why: [`${p} didn’t answer the lookup${cause}. Retrying${retry ? `; ${retry}` : ""}.`],
        action: "Nothing to do unless it stays unreachable for a day.",
      };
    }
    case "refused":
      return {
        why: [`${p} refused the lookup${status(d)}: this token can’t read its own profile, as with `, { code: "claude setup-token" }, " and the Agent SDK."],
        action: "Give this job an API key instead, so the admin directory can name its owner.",
      };
    case "invalid":
      return {
        why: [`${p} rejected the credential${status(d)}: it was revoked or has expired. Calls made with it failed too.`],
        action: "Find who still uses it from its traffic, then have them sign in again.",
      };
    case "unexpected":
      return {
        why: [`${p} answered the lookup in a shape AIntercept doesn’t recognize.`],
        action: "Nothing to do here; this needs an AIntercept update. Report it with the key hint.",
      };
    case "no_lookup": {
      const admin = `${PROVIDER_ARTICLE[r.provider]} ${p} admin key`;
      if (API_KEY_TYPES.has(r.credentialType) && !directoryConfigured) {
        return {
          why: [`API keys name only their organization until ${admin} is added.`],
          action: `Add ${admin} to name the person behind each API key.`,
        };
      }
      if (API_KEY_TYPES.has(r.credentialType) && isServiceAccountKey(r)) {
        return {
          why: [`The ${p} admin directory lists no person for this key: it is a service-account key.`],
          action: "Nothing to do if a service owns it; to name a person, use a project key that belongs to a user.",
        };
      }
      if (API_KEY_TYPES.has(r.credentialType)) {
        return {
          why: ["The admin directory lists no person for this key: it belongs to a service account or a removed user."],
          action: `Check the key’s owner in the ${p} console.`,
        };
      }
      if (r.credentialType === "cloud_session_worker") {
        return { why: [`No ${p} endpoint names the owner of a cloud-session worker token yet. Its organization is known.`], action: NOTHING_YET };
      }
      return { why: [`No ${p} endpoint names the owner of ${CREDENTIAL_TYPE_PHRASE[r.credentialType]} yet.`], action: NOTHING_YET };
    }
  }
}

// --- notices ----------------------------------------------------------------------------------

/** `1 credential`, `1,204 credentials`. */
export const credentialCount = (n: number): string => `${formatCount(n)} ${n === 1 ? "credential" : "credentials"}`;

export type NoticeCopy = { kind: "regression" | "steady" | "complete"; share: string; lead: string | null; rest: string };

/**
 * The People page's AttributionNotice (§11U Notice copy): the share, the change (its lead in
 * --danger for a regression) and the credentials without a person; one muted line when all named.
 */
export function noticeCopy({ share, previousShare, unresolvedCredentials, range }: { share: number; previousShare: number | null; unresolvedCredentials: number; range: string }): NoticeCopy {
  if (share >= 100) return { kind: "complete", share: "✓ 100% of model calls attributed to a person", lead: null, rest: "" };
  const delta = deltaLine(share, previousShare, range, false);
  const rest = [delta.text, unresolvedCredentials > 0 ? `${credentialCount(unresolvedCredentials)} without a person` : ""].filter(Boolean).join(" · ");
  return { kind: delta.kind === "drop" ? "regression" : "steady", share: `${formatShare(share)} of model calls attributed to a person`, lead: delta.lead, rest };
}

/** `A`, `A and B`, `A, B and C`. */
const and = (parts: string[]) => (parts.length < 2 ? (parts[0] ?? "") : `${parts.slice(0, -1).join(", ")} and ${parts[parts.length - 1]}`);

/** The DirectoryNotice (§11U): providers whose API keys are named by organization only, in the fixed order. */
export function directoryNoticeCopy(providers: AttributionProvider[]): { title: string; body: string } {
  const names = PROVIDER_ORDER.filter((p) => providers.includes(p)).map((p) => PROVIDER_NAME[p]);
  return {
    title: `Admin directory not configured · ${and(names)}`,
    body: `${and(names.map((n) => `${n} API keys`))} are named by organization only. An admin key lets AIntercept look up the person behind each key.`,
  };
}

// --- trend --------------------------------------------------------------------------------------

/** A bin's time: `Nov 26` for a day, `Nov 26 14:00` for an hour. */
export const binLabel = (t: string, bin: TrendBin): string => (bin === "day" ? formatDay(t) : formatDayTime(t));

/** A trend bin's tooltip (§11U Trend): `Nov 26 · 94.0% to a person · 1.6% org only · 4.4% unattributed · 3,410 model calls`. */
export function trendTip(b: AttributionBin, bin: TrendBin): string {
  if (b.modelCalls <= 0) return `${binLabel(b.t, bin)} · no model calls`;
  const s = (n: number) => formatShare(shareOf(n, b.modelCalls));
  return `${binLabel(b.t, bin)} · ${s(b.person)} to a person · ${s(b.orgOnly)} org only · ${s(b.unattributed)} unattributed · ${formatCount(b.modelCalls)} model ${b.modelCalls === 1 ? "call" : "calls"}`;
}

// --- the unresolved list ----------------------------------------------------------------------

/** A credential's traffic (§11U): keyed by its opaque id, never by any part of the credential. */
export const credentialHref = (credentialId: string): string => `/people/unattributed?credential=${encodeURIComponent(credentialId)}&tab=sessions`;

const DAY_MS = 24 * 3_600_000;
/** First seen in the last 24 h: the row's NEW chip. */
export const isNew = (firstSeen: string, now: Date = new Date()): boolean => now.getTime() - Date.parse(firstSeen) < DAY_MS;

/** `Agent SDK 0.4.2`, or the name alone without a version. */
export const clientLabel = (c: { name: string; version: string | null }): string => (c.version ? `${c.name} ${c.version}` : c.name);

/** `Anthropic · Inference-only token` (the row's second line). */
export const providerTypeLabel = (provider: AttributionProvider, type: CredentialType): string => `${PROVIDER_NAME[provider]} · ${CREDENTIAL_TYPE_NAME[type]}`;

/** EmptyState/allAttributed's body. */
export const allAttributedBody = (modelCalls: number): string => `All ${formatCount(modelCalls)} model calls in this range are attributed to a person.`;

/** EmptyState/unresolvedNoMatch's body: the active filters, joined: `Nothing without a name matches “b812” and REFUSED.` */
export function unresolvedNoMatchBody({ q, reason, provider, type }: { q?: string; reason?: Reason | null; provider?: AttributionProvider | null; type?: CredentialType | null }): string {
  const parts = [
    q ? `“${q}”` : "",
    reason ? REASON_LABEL[reason].toUpperCase() : "",
    provider ? (type ? providerTypeLabel(provider, type) : PROVIDER_NAME[provider]) : "",
  ].filter(Boolean);
  return parts.length ? `Nothing without a name matches ${parts.join(" and ")}.` : "Nothing without a name matches these filters.";
}
