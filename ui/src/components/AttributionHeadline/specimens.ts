// Synthetic attribution data for stories and tests (handoff §11U: no real names, emails, org ids
// or credentials; key hints only, like `sk-ant…a3f9`). The numbers are CompAttribution's and the
// Attribution artboards', so the canvas stories measure against the sheet's own content.
import type { Schemas } from "../../api/types";
import type { AttributionBin, AttributionCounts, AttributionProvider, CredentialType, Directory, Reason, UnresolvedCredential } from "../../lib/attribution";

/** CompAttribution's "now": Dec 1 2026 11:00 in the viewer's zone (rows read `10:52` today). */
export const NOW = new Date(2026, 11, 1, 11, 0).toISOString();
const at = (month: number, day: number, h: number, m: number) => new Date(2026, month, day, h, m).toISOString();
const nov = (day: number, h: number, m: number) => at(10, day, h, m);
const dec1 = (h: number, m: number) => at(11, 1, h, m);

// --- the headline --------------------------------------------------------------------------------

export const REGRESSION: AttributionCounts = { modelCalls: 48_210, person: 46_322, orgOnly: 691, unattributed: 1_197 };
export const STEADY: AttributionCounts = { modelCalls: 48_210, person: 47_830, orgOnly: 280, unattributed: 100 };
export const COMPLETE: AttributionCounts = { modelCalls: 48_210, person: 48_210, orgOnly: 0, unattributed: 0 };
export const EMPTY: AttributionCounts = { modelCalls: 0, person: 0, orgOnly: 0, unattributed: 0 };
export const NO_DIRECTORY: AttributionCounts = { modelCalls: 48_210, person: 43_711, orgOnly: 3_302, unattributed: 1_197 };

/** Previous ranges whose share is the sheet's: 99.1%, 99.3%, 90.6%, 100%. */
export const PREVIOUS_REGRESSION: AttributionCounts = { modelCalls: 45_000, person: 44_595, orgOnly: 270, unattributed: 135 };
export const PREVIOUS_STEADY: AttributionCounts = { modelCalls: 45_000, person: 44_685, orgOnly: 225, unattributed: 90 };
export const PREVIOUS_NO_DIRECTORY: AttributionCounts = { modelCalls: 45_000, person: 40_770, orgOnly: 3_105, unattributed: 1_125 };
export const PREVIOUS_COMPLETE: AttributionCounts = { modelCalls: 45_000, person: 45_000, orgOnly: 0, unattributed: 0 };

const CALLS_PER_DAY = 3_410;
/** A day bin from its shown shares (org only %, unattributed %), on 3,410 model calls. */
const day = (d: number, org: number, un: number): AttributionBin => {
  const orgOnly = Math.round((org * CALLS_PER_DAY) / 100);
  const unattributed = Math.round((un * CALLS_PER_DAY) / 100);
  return { t: at(10, d, 0, 0), modelCalls: CALLS_PER_DAY, person: CALLS_PER_DAY - orgOnly - unattributed, orgOnly, unattributed };
};
/** By day, Nov 17 – 30: steady until a step up on Nov 25 (CompAttribution's regression trend). */
export const TREND: AttributionBin[] = [
  day(17, 0.6, 0.4),
  day(18, 0.5, 0.3),
  day(19, 0.7, 0.4),
  day(20, 0.5, 0.4),
  day(21, 0.4, 0.3),
  day(22, 0.6, 0.4),
  day(23, 0.5, 0.3),
  day(24, 0.5, 0.4),
  day(25, 1.1, 3.7),
  day(26, 1.6, 4.4),
  day(27, 1.9, 4.3),
  day(28, 1.7, 4.2),
  day(29, 1.8, 3.9),
  day(30, 1.9, 3.9),
];
export const TREND_COMPLETE: AttributionBin[] = TREND.map((b) => ({ ...b, person: b.modelCalls, orgOnly: 0, unattributed: 0 }));
export const TREND_EMPTY: AttributionBin[] = TREND.map((b) => ({ ...b, modelCalls: 0, person: 0, orgOnly: 0, unattributed: 0 }));
/** A day over the 10% scale (a bad credential rollout): clipped, with the --danger cap. */
export const TREND_CLIPPED: AttributionBin[] = TREND.map((b, i) => (i === 10 ? day(27, 2.4, 11.8) : b));
/** The last 24 hours, by hour. */
export const TREND_HOURS: AttributionBin[] = Array.from({ length: 24 }, (_, h) => {
  const t = new Date(2026, 10, 30, 11 + h, 0).toISOString();
  const orgOnly = h > 18 ? 6 : 2;
  const unattributed = h > 18 ? 9 : 1;
  return { t, modelCalls: 140, person: 140 - orgOnly - unattributed, orgOnly, unattributed };
});

// --- the breakdown -------------------------------------------------------------------------------

export type BreakdownType = { type: CredentialType; counts: AttributionCounts; unresolvedCredentials: number };
export type BreakdownProvider = { provider: AttributionProvider; counts: AttributionCounts; types: BreakdownType[] };
const c = (modelCalls: number, person: number, orgOnly: number, unattributed: number): AttributionCounts => ({ modelCalls, person, orgOnly, unattributed });

export const TYPE_GAP_SMALL: BreakdownType = { type: "claude_code_sign_in", counts: c(31_204, 31_180, 0, 24), unresolvedCredentials: 2 };
export const TYPE_GAP: BreakdownType = { type: "inference_only_token", counts: c(1_108, 0, 0, 1_108), unresolvedCredentials: 1 };
export const TYPE_ORG_ONLY: BreakdownType = { type: "api_key", counts: c(2_840, 2_611, 229, 0), unresolvedCredentials: 1 };
export const TYPE_COMPLETE: BreakdownType = { type: "claude_ai_session", counts: c(6_912, 6_912, 0, 0), unresolvedCredentials: 0 };
export const TYPE_ORG_ONLY_ALL: BreakdownType = { type: "cloud_session_worker", counts: c(412, 0, 412, 0), unresolvedCredentials: 1 };
/** `Other or unknown` (§11V.9, BreakdownRow/other): last within its provider. */
export const TYPE_OTHER: BreakdownType = { type: "other", counts: c(84, 0, 0, 84), unresolvedCredentials: 3 };
export const TYPE_OPENAI_SIGN_IN: BreakdownType = { type: "chatgpt_sign_in", counts: c(4_920, 4_905, 0, 15), unresolvedCredentials: 1 };
export const TYPE_OPENAI_KEY: BreakdownType = { type: "openai_api_key", counts: c(814, 714, 50, 50), unresolvedCredentials: 2 };

export const BREAKDOWN: BreakdownProvider[] = [
  { provider: "anthropic", counts: c(42_476, 40_703, 641, 1_132), types: [TYPE_GAP_SMALL, TYPE_GAP, TYPE_ORG_ONLY, TYPE_COMPLETE, TYPE_ORG_ONLY_ALL] },
  { provider: "openai", counts: c(5_734, 5_619, 50, 65), types: [TYPE_OPENAI_SIGN_IN, TYPE_OPENAI_KEY] },
  { provider: "google", counts: c(0, 0, 0, 0), types: [] },
];
/** Every call named: the same traffic, all to a person. */
const named = (t: BreakdownType): BreakdownType => ({ ...t, counts: c(t.counts.modelCalls, t.counts.modelCalls, 0, 0), unresolvedCredentials: 0 });
export const BREAKDOWN_COMPLETE: BreakdownProvider[] = BREAKDOWN.map((p) => ({ ...p, counts: c(p.counts.modelCalls, p.counts.modelCalls, 0, 0), types: p.types.map(named) }));

// --- credentials without a person ----------------------------------------------------------------

export const DIRECTORIES: Directory[] = [
  { provider: "anthropic", configured: true, lastSyncAt: dec1(10, 30) },
  { provider: "openai", configured: true, lastSyncAt: dec1(10, 30) },
];
export const DIRECTORIES_ANTHROPIC_OFF: Directory[] = [
  { provider: "anthropic", configured: false, lastSyncAt: null },
  { provider: "openai", configured: true, lastSyncAt: dec1(10, 30) },
];

type RowSeed = Omit<UnresolvedCredential, "host" | "calls" | "sessions" | "serviceAccount" | "otherKind"> &
  Partial<Pick<UnresolvedCredential, "host" | "sessions" | "serviceAccount" | "otherKind">>;
const cred = (r: RowSeed): UnresolvedCredential => ({
  host: r.provider === "openai" ? (r.credentialType === "chatgpt_sign_in" ? "chatgpt.com" : "api.openai.com") : "api.anthropic.com",
  calls: r.modelCalls,
  sessions: Math.max(1, Math.round(r.modelCalls / 40)),
  serviceAccount: false,
  otherKind: null,
  ...r,
});

export const ROW_REFUSED = cred({
  credentialId: "cred_01_refused",
  keyHint: "sk-ant-oat…7c21",
  provider: "anthropic",
  credentialType: "inference_only_token",
  client: { name: "Agent SDK", version: "0.4.2" },
  org: null,
  modelCalls: 1_108,
  firstSeen: nov(25, 9, 14),
  lastSeen: dec1(10, 52),
  attribution: "none",
  reason: "refused",
  reasonDetail: { httpStatus: 403 },
});
export const ROW_NO_LOOKUP_WORKER = cred({
  credentialId: "cred_02_worker",
  keyHint: "cs-wkr…41b0",
  provider: "anthropic",
  credentialType: "cloud_session_worker",
  client: { name: "Claude Code", version: "2.1.330" },
  org: { name: "Northwind Labs" },
  modelCalls: 412,
  firstSeen: nov(18, 14, 2),
  lastSeen: dec1(9, 40),
  attribution: "org_only",
  reason: "no_lookup",
  reasonDetail: {},
});
export const ROW_NO_LOOKUP_ORG_ONLY = cred({
  credentialId: "cred_03_api_key",
  keyHint: "sk-ant-api…a3f9",
  provider: "anthropic",
  credentialType: "api_key",
  client: { name: "curl", version: "8.7.1" },
  org: { name: "Northwind Labs" },
  modelCalls: 229,
  firstSeen: nov(17, 11, 20),
  lastSeen: nov(30, 22, 15),
  attribution: "org_only",
  reason: "no_lookup",
  reasonDetail: {},
});
export const ROW_UNEXPECTED = cred({
  credentialId: "cred_04_unexpected",
  keyHint: "sk-proj…e8d2",
  provider: "openai",
  credentialType: "openai_api_key",
  client: { name: "openai-python", version: "1.54.3" },
  org: null,
  modelCalls: 50,
  firstSeen: nov(29, 16, 41),
  lastSeen: dec1(10, 31),
  attribution: "none",
  reason: "unexpected",
  reasonDetail: { httpStatus: 200 },
});
export const ROW_NO_LOOKUP_SERVICE_KEY = cred({
  credentialId: "cred_05_service",
  keyHint: "sk-svcacct…c7d0",
  serviceAccount: true,
  provider: "openai",
  credentialType: "openai_api_key",
  client: { name: "openai-node", version: "4.73.0" },
  org: { name: "Northwind Labs" },
  modelCalls: 50,
  firstSeen: nov(19, 8, 30),
  lastSeen: nov(30, 18, 2),
  attribution: "org_only",
  reason: "no_lookup",
  reasonDetail: {},
});
export const ROW_UNREACHABLE = cred({
  credentialId: "cred_06_unreachable",
  keyHint: "sk-ant-oat…02de",
  provider: "anthropic",
  credentialType: "claude_code_sign_in",
  client: { name: "Claude Code", version: "2.1.330" },
  org: null,
  modelCalls: 23,
  firstSeen: nov(30, 8, 3),
  lastSeen: dec1(10, 49),
  attribution: "none",
  reason: "unreachable",
  reasonDetail: { timeoutS: 10, attempts: 4, lastAttemptAt: dec1(10, 50), nextAttemptAt: dec1(11, 5) },
});
export const ROW_INVALID = cred({
  credentialId: "cred_07_invalid",
  keyHint: "chatgpt…9f1c",
  provider: "openai",
  credentialType: "chatgpt_sign_in",
  client: { name: "Codex", version: "0.63.0" },
  org: null,
  modelCalls: 15,
  firstSeen: nov(21, 10, 12),
  lastSeen: nov(21, 10, 40),
  attribution: "none",
  reason: "invalid",
  reasonDetail: { httpStatus: 401 },
});
export const ROW_PENDING = cred({
  credentialId: "cred_08_pending",
  keyHint: "sk-ant-oat…5e10",
  provider: "anthropic",
  credentialType: "claude_code_sign_in",
  client: { name: "Claude Code", version: "2.1.330" },
  org: null,
  modelCalls: 1,
  firstSeen: dec1(10, 57),
  lastSeen: dec1(10, 57),
  attribution: "none",
  reason: "pending",
  reasonDetail: { lastAttemptAt: dec1(10, 57) },
});
/** The type `other` (handoff §11V.9, CompAttribution UnresolvedRow/other*): the calls with no credential… */
export const ROW_OTHER_NO_CREDENTIAL = cred({
  credentialId: "none",
  keyHint: null,
  provider: "anthropic",
  credentialType: "other",
  otherKind: "no_credential",
  client: { name: "unknown", version: null },
  org: null,
  modelCalls: 64,
  sessions: 0,
  firstSeen: nov(28, 13, 10),
  lastSeen: nov(30, 17, 44),
  attribution: "none",
  reason: "no_lookup",
  reasonDetail: {},
});
/** …a kind of credential no lookup knows… */
export const ROW_OTHER_UNRECOGNIZED = cred({
  credentialId: "cred_11_unrecognized",
  keyHint: "sk-ant-xyz…90aa",
  provider: "anthropic",
  credentialType: "other",
  otherKind: "unrecognized",
  client: { name: "python-httpx", version: "0.27.2" },
  org: null,
  modelCalls: 18,
  sessions: 0,
  firstSeen: nov(22, 7, 51),
  lastSeen: nov(26, 19, 20),
  attribution: "none",
  reason: "no_lookup",
  reasonDetail: {},
});
/** …and one no lookup is recorded for yet. */
export const ROW_OTHER_NOT_RECORDED = cred({
  credentialId: "cred_12_not_recorded",
  keyHint: "sk-ant-oat…3b6c",
  provider: "anthropic",
  credentialType: "other",
  otherKind: "not_recorded",
  client: { name: "unknown", version: null },
  org: null,
  modelCalls: 2,
  sessions: 0,
  firstSeen: dec1(10, 41),
  lastSeen: dec1(10, 41),
  attribution: "none",
  reason: "pending",
  reasonDetail: {},
});
export const OTHER_ROWS: UnresolvedCredential[] = [ROW_OTHER_NO_CREDENTIAL, ROW_OTHER_UNRECOGNIZED, ROW_OTHER_NOT_RECORDED];

/** An Anthropic API key while its admin directory isn't configured (Attribution noDirectory). */
export const ROW_NO_DIRECTORY = cred({
  credentialId: "cred_09_no_directory",
  keyHint: "sk-ant-api…b812",
  provider: "anthropic",
  credentialType: "api_key",
  client: { name: "anthropic-sdk-python", version: "0.42.0" },
  org: { name: "Northwind Labs" },
  modelCalls: 1_180,
  firstSeen: nov(17, 11, 3),
  lastSeen: dec1(10, 55),
  attribution: "org_only",
  reason: "no_lookup",
  reasonDetail: {},
});

/** CompAttribution's table: one row per reason, by model calls. */
export const ROWS: UnresolvedCredential[] = [ROW_REFUSED, ROW_NO_LOOKUP_WORKER, ROW_NO_LOOKUP_ORG_ONLY, ROW_UNEXPECTED, ROW_NO_LOOKUP_SERVICE_KEY, ROW_UNREACHABLE, ROW_INVALID, ROW_PENDING];
export const BY_REASON: Record<Reason, number> = { refused: 1, no_lookup: 3, unexpected: 1, unreachable: 1, invalid: 1, pending: 1 };

/** The long list (Attribution long): 1,204 credentials, the first page of 20. */
export const LONG_TOTAL = 1_204;
export const LONG_BY_REASON: Record<Reason, number> = { refused: 154, no_lookup: 450, unexpected: 150, unreachable: 150, invalid: 150, pending: 150 };
export const LONG_PAGE: UnresolvedCredential[] = Array.from({ length: 20 }, (_, i) => {
  const base = ROWS[i % ROWS.length] ?? ROW_REFUSED;
  const hex = (0x1a00 + i * 37).toString(16);
  return { ...base, credentialId: `cred_long_${i}`, keyHint: `${(base.keyHint ?? "sk").split("…")[0] ?? "sk"}…${hex}`, modelCalls: 2_400 - i * 97 };
});

// --- the credential drawer (handoff §11V.1, CompAttribution CredentialDrawer/*) ---------------------------------

// Each day at the viewer's midnight, as the sheet's axis reads (`Nov 17`).
const days = (calls: number[]): Schemas["CredentialDay"][] => calls.map((n, i) => ({ t: nov(17 + i, 0, 0), calls: n, modelCalls: n }));

/** The refused inference-only token, with its 37 sessions. */
export const DRAWER_WITH_SESSIONS: UnresolvedCredential = { ...ROW_REFUSED, calls: 1_140, sessions: 37 };
export const DRAWER_WITH_SESSIONS_DETAIL: Pick<Schemas["CredentialDetail"], "callsByDay" | "lookups"> = {
  callsByDay: days([0, 0, 0, 0, 0, 0, 0, 0, 96, 180, 172, 168, 190, 176]),
  lookups: [
    { at: dec1(10, 52), outcome: "refused", httpStatus: 403 },
    { at: nov(25, 9, 14), outcome: "refused", httpStatus: 403 },
  ],
};
/** An API key's script: no sessions. */
export const DRAWER_NO_SESSIONS: UnresolvedCredential = {
  ...ROW_NO_LOOKUP_ORG_ONLY,
  client: { name: "curl", version: "8.7.1" },
  calls: 236,
  modelCalls: 229,
  sessions: 0,
  firstSeen: nov(17, 11, 20),
  lastSeen: nov(30, 22, 15),
};
export const DRAWER_NO_SESSIONS_DETAIL: Pick<Schemas["CredentialDetail"], "callsByDay" | "lookups"> = {
  callsByDay: days([12, 18, 20, 16, 17, 21, 19, 15, 18, 16, 14, 17, 20, 13]),
  lookups: [{ at: nov(17, 11, 20), outcome: "org_only", httpStatus: null }],
};

/** The Type menu's entries (§11V.7): CompAttribution's types with credentials without a person, `Other or unknown` last. */
export const TYPE_OPTIONS: { provider: AttributionProvider; type: CredentialType; count: number }[] = [
  { provider: "anthropic", type: "claude_code_sign_in", count: 2 },
  { provider: "anthropic", type: "inference_only_token", count: 1 },
  { provider: "anthropic", type: "api_key", count: 1 },
  { provider: "anthropic", type: "cloud_session_worker", count: 1 },
  { provider: "anthropic", type: "other", count: 3 },
  { provider: "openai", type: "chatgpt_sign_in", count: 1 },
  { provider: "openai", type: "openai_api_key", count: 2 },
];
