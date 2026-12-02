import { describe, expect, it } from "vitest";
import {
  CREDENTIAL_TYPE_ORDER,
  PROVIDER_ORDER,
  REASONS,
  allAttributedBody,
  credentialCount,
  clientUnknown,
  credentialHref,
  deltaLine,
  directoryNoticeCopy,
  isNew,
  lookupLine,
  noticeCopy,
  plainText,
  reasonLine,
  shareBarLabel,
  shareOf,
  trendTip,
  unresolvedNoMatchTitle,
  type ReasonDetail,
  type ReasonInput,
} from "./attribution";

// Times are built in the viewer's zone, as lib/time formats them (handoff §3.3).
const at = (h: number, m: number, day = 30) => new Date(2026, 10, day, h, m).toISOString();
const NOW = new Date(2026, 10, 30, 11, 0);

const row = (over: Partial<ReasonInput> & { detail?: ReasonDetail } = {}): ReasonInput => ({
  reason: "no_lookup",
  provider: "anthropic",
  credentialType: "claude_code_sign_in",
  serviceAccount: false,
  otherKind: null,
  reasonDetail: over.detail ?? {},
  ...over,
});
const why = (r: ReasonInput, configured = true) => plainText(reasonLine(r, configured, NOW).why);
const action = (r: ReasonInput, configured = true) => reasonLine(r, configured, NOW).action;

// Handoff §11U "Reason lines": one test per row of the table, with every variable set,
// then the same row with each variable missing (its clause drops; never an empty slot).
describe("reasonLine (handoff §11U Reason lines, CompAttribution)", () => {
  it("pending: when the lookup started; no action", () => {
    const r = row({ reason: "pending", detail: { lastAttemptAt: at(10, 57) } });
    expect(why(r)).toBe("Lookup in progress, started 10:57.");
    expect(action(r)).toBeNull();
    expect(why(row({ reason: "pending" }))).toBe("Lookup in progress.");
  });

  it("unreachable: timeout, tries so far and the next attempt", () => {
    const r = row({ reason: "unreachable", detail: { timeoutS: 10, attempts: 4, nextAttemptAt: at(11, 5) } });
    expect(why(r)).toBe("Anthropic didn’t answer the lookup (timeout after 10 s). Retrying; 4 tries so far, next at 11:05.");
    expect(action(r)).toBe("Nothing to do unless it stays unreachable for a day.");
  });

  it("unreachable: an HTTP 5xx in place of the timeout", () => {
    const r = row({ reason: "unreachable", provider: "openai", credentialType: "chatgpt_sign_in", detail: { httpStatus: 503, attempts: 2, nextAttemptAt: at(11, 5) } });
    expect(why(r)).toBe("OpenAI didn’t answer the lookup (HTTP 503). Retrying; 2 tries so far, next at 11:05.");
  });

  it("unreachable: each missing variable drops its clause", () => {
    expect(why(row({ reason: "unreachable" }))).toBe("Anthropic didn’t answer the lookup. Retrying.");
    expect(why(row({ reason: "unreachable", detail: { attempts: 1 } }))).toBe("Anthropic didn’t answer the lookup. Retrying; 1 try so far.");
    expect(why(row({ reason: "unreachable", detail: { nextAttemptAt: at(11, 5) } }))).toBe("Anthropic didn’t answer the lookup. Retrying; next at 11:05.");
    expect(why(row({ reason: "unreachable", detail: { timeoutS: 10 } }))).toBe("Anthropic didn’t answer the lookup (timeout after 10 s). Retrying.");
  });

  it("unreachable: a next attempt on another day carries its date", () => {
    const r = row({ reason: "unreachable", detail: { attempts: 9, nextAttemptAt: at(9, 0, 29) } });
    expect(why(r)).toBe("Anthropic didn’t answer the lookup. Retrying; 9 tries so far, next at Nov 29 09:00.");
  });

  it("refused: the status, and the command as code", () => {
    const r = row({ reason: "refused", credentialType: "inference_only_token", detail: { httpStatus: 403 } });
    const line = reasonLine(r, true, NOW);
    expect(plainText(line.why)).toBe("Anthropic refused the lookup (403): this token can’t read its own profile, as with claude setup-token and the Agent SDK.");
    expect(line.why).toContainEqual({ code: "claude setup-token" });
    expect(line.action).toBe("Give this job an API key instead, so the admin directory can name its owner.");
    expect(why(row({ reason: "refused" }))).toBe("Anthropic refused the lookup: this token can’t read its own profile, as with claude setup-token and the Agent SDK.");
  });

  it("invalid: the status; calls failed too", () => {
    const r = row({ reason: "invalid", provider: "openai", credentialType: "chatgpt_sign_in", detail: { httpStatus: 401 } });
    expect(why(r)).toBe("OpenAI rejected the credential (401): it was revoked or has expired. Calls made with it failed too.");
    expect(action(r)).toBe("Find who still uses it from its traffic, then have them sign in again.");
    expect(why(row({ reason: "invalid", provider: "openai" }))).toBe("OpenAI rejected the credential: it was revoked or has expired. Calls made with it failed too.");
  });

  it("unexpected: needs an AIntercept update", () => {
    const r = row({ reason: "unexpected", provider: "openai", credentialType: "openai_api_key" });
    expect(why(r)).toBe("OpenAI answered the lookup in a shape AIntercept doesn’t recognize.");
    expect(action(r)).toBe("Nothing to do here; this needs an AIntercept update. Report it with the key hint.");
  });

  it("no_lookup · API key · directory not configured", () => {
    const r = row({ credentialType: "api_key" });
    expect(why(r, false)).toBe("API keys name only their organization until an Anthropic admin key is added.");
    expect(action(r, false)).toBe("Add an Anthropic admin key to name the person behind each API key.");
    const o = row({ provider: "openai", credentialType: "openai_api_key" });
    expect(why(o, false)).toBe("API keys name only their organization until an OpenAI admin key is added.");
    expect(action(o, false)).toBe("Add an OpenAI admin key to name the person behind each API key.");
  });

  it("no_lookup · API key · directory configured", () => {
    const r = row({ credentialType: "api_key" });
    expect(why(r, true)).toBe("The admin directory lists no person for this key: it belongs to a service account or a removed user.");
    expect(action(r, true)).toBe("Check the key’s owner in the Anthropic console.");
  });

  it("no_lookup · OpenAI service-account key", () => {
    const r = row({ provider: "openai", credentialType: "openai_api_key", serviceAccount: true });
    expect(why(r, true)).toBe("The OpenAI admin directory lists no person for this key: it is a service-account key.");
    expect(action(r, true)).toBe("Nothing to do if a service owns it; to name a person, use a project key that belongs to a user.");
    // Without the directory, the not-configured line comes first: the directory hasn't been asked.
    expect(why(r, false)).toBe("API keys name only their organization until an OpenAI admin key is added.");
  });

  it("other: what kind of credential it is picks the line, whatever the reason (§11V.9)", () => {
    const other = (otherKind: ReasonInput["otherKind"], reason: ReasonInput["reason"] = "no_lookup") => row({ credentialType: "other", otherKind, reason });
    expect(why(other("no_credential"))).toBe("These calls carry no credential, so there is nothing to look up.");
    expect(action(other("no_credential"))).toBe("Open its traffic to see what sends them.");
    expect(why(other("unrecognized"))).toBe("AIntercept doesn’t recognize this kind of credential, so it has no lookup for it.");
    expect(action(other("unrecognized"))).toBe("Nothing to do here; report the client if its calls should be named.");
    expect(why(other("not_recorded", "pending"))).toBe("No lookup has been recorded for this credential yet.");
    expect(action(other("not_recorded", "pending"))).toBe("Nothing to do; it is looked up on its next call.");
  });

  it("no_lookup · cloud-session worker", () => {
    const r = row({ credentialType: "cloud_session_worker" });
    expect(why(r)).toBe("No Anthropic endpoint names the owner of a cloud-session worker token yet. Its organization is known.");
    expect(action(r)).toBe("Nothing to do yet. Named automatically once a lookup exists.");
  });

  it("no_lookup · any other type: the provider and the type, mid-sentence", () => {
    expect(why(row())).toBe("No Anthropic endpoint names the owner of a Claude Code sign-in yet.");
    expect(why(row({ credentialType: "inference_only_token" }))).toBe("No Anthropic endpoint names the owner of an inference-only token yet.");
    expect(why(row({ credentialType: "claude_ai_session" }))).toBe("No Anthropic endpoint names the owner of a claude.ai / desktop session yet.");
    expect(why(row({ provider: "openai", credentialType: "chatgpt_sign_in" }))).toBe("No OpenAI endpoint names the owner of a ChatGPT sign-in yet.");
    expect(action(row())).toBe("Nothing to do yet. Named automatically once a lookup exists.");
  });

  it("never prints an empty slot, for every reason, type, directory and missing detail", () => {
    const details: ReasonDetail[] = [{}, { httpStatus: 503 }, { attempts: 0 }, { timeoutS: 10, attempts: 3, nextAttemptAt: at(11, 5), lastAttemptAt: at(10, 50), httpStatus: 500 }];
    for (const reason of REASONS)
      for (const provider of PROVIDER_ORDER)
        for (const credentialType of CREDENTIAL_TYPE_ORDER)
          for (const configured of [true, false])
            for (const detail of details) {
              const line = reasonLine(row({ reason, provider, credentialType, detail }), configured, NOW);
              for (const text of [plainText(line.why), line.action ?? ""]) {
                expect(text, `${reason} ${provider} ${credentialType}`).not.toMatch(/\{|\}|undefined|null|NaN|\(\)|\s{2}|\s[.,;:]|^\s|\s$/);
              }
              expect(plainText(line.why)).toMatch(/\.$/);
            }
  });

  it("0 attempts is no attempt: the clause drops", () => {
    expect(why(row({ reason: "unreachable", detail: { attempts: 0 } }))).toBe("Anthropic didn’t answer the lookup. Retrying.");
  });
});

describe("shares (handoff §11U Percent)", () => {
  it("a share of model calls; none without traffic", () => {
    expect(shareOf(46_322, 48_210)).toBeCloseTo(96.0838, 3);
    expect(shareOf(0, 0)).toBeNull();
  });

  it("the ShareBar's label names the three parts", () => {
    expect(shareBarLabel({ modelCalls: 48_210, person: 46_322, orgOnly: 691, unattributed: 1_197 })).toBe("96.1% to a person, 1.4% org only, 2.5% unattributed");
    expect(shareBarLabel({ modelCalls: 48_210, person: 48_210, orgOnly: 0, unattributed: 0 })).toBe("100% to a person, 0% org only, 0% unattributed");
    expect(shareBarLabel({ modelCalls: 31_204, person: 31_180, orgOnly: 0, unattributed: 24 })).toBe("99.9% to a person, 0% org only, <0.1% unattributed");
    expect(shareBarLabel({ modelCalls: 0, person: 0, orgOnly: 0, unattributed: 0 })).toBe("no model calls");
  });
});

describe("deltaLine (handoff §11U Delta)", () => {
  it("a drop of 1.0 pt or more leads in --danger, then the previous share", () => {
    expect(deltaLine(96.0838, 99.1, "14d")).toEqual({ kind: "drop", lead: "▼ 3.0 pts", text: "vs previous 14d (99.1%)" });
    expect(deltaLine(98.1, 99.1, "14d").kind).toBe("drop");
  });

  it("the 1.0 pt threshold is on the shown delta", () => {
    // −0.96 shows as ▼ 1.0 pts, so it is a drop: the color never disagrees with the number.
    expect(deltaLine(98.14, 99.1, "14d")).toEqual({ kind: "drop", lead: "▼ 1.0 pts", text: "vs previous 14d (99.1%)" });
    expect(deltaLine(98.16, 99.1, "14d")).toEqual({ kind: "smallDrop", lead: null, text: "▼ 0.9 pts vs previous 14d (99.1%)" });
  });

  it("a smaller drop or any rise is one muted line", () => {
    expect(deltaLine(99.2, 99.3, "14d")).toEqual({ kind: "smallDrop", lead: null, text: "▼ 0.1 pts vs previous 14d (99.3%)" });
    expect(deltaLine(90.7, 90.6, "14d")).toEqual({ kind: "rise", lead: null, text: "▲ 0.1 pts vs previous 14d (90.6%)" });
    expect(deltaLine(99, 94, "7d")).toEqual({ kind: "rise", lead: null, text: "▲ 5.0 pts vs previous 7d (94.0%)" });
  });

  it("no change, no earlier traffic, no traffic", () => {
    expect(deltaLine(100, 100, "14d")).toEqual({ kind: "same", lead: null, text: "= same as previous 14d" });
    expect(deltaLine(99.12, 99.14, "14d").kind).toBe("same");
    expect(deltaLine(96.1, null, "14d")).toEqual({ kind: "noPrevious", lead: null, text: "no earlier traffic to compare" });
    expect(deltaLine(null, 99.1, "14d")).toEqual({ kind: "empty", lead: null, text: "nothing to compare" });
  });

  it("the notice's form leaves out the previous share", () => {
    expect(deltaLine(96.0838, 99.1, "14d", false)).toEqual({ kind: "drop", lead: "▼ 3.0 pts", text: "vs previous 14d" });
    expect(deltaLine(99.2, 99.1, "14d", false).text).toBe("▲ 0.1 pts vs previous 14d");
  });
});

describe("noticeCopy (handoff §11U Notice copy, People)", () => {
  it("regression", () => {
    expect(noticeCopy({ share: 96.0838, previousShare: 99.1, unresolvedCredentials: 8, range: "14d" })).toEqual({
      kind: "regression",
      share: "96.1% of model calls attributed to a person",
      lead: "▼ 3.0 pts",
      rest: "vs previous 14d · 8 credentials without a person",
    });
  });

  it("steady", () => {
    expect(noticeCopy({ share: 99.2, previousShare: 99.1, unresolvedCredentials: 3, range: "14d" })).toEqual({
      kind: "steady",
      share: "99.2% of model calls attributed to a person",
      lead: null,
      rest: "▲ 0.1 pts vs previous 14d · 3 credentials without a person",
    });
    expect(noticeCopy({ share: 99.2, previousShare: null, unresolvedCredentials: 1, range: "7d" }).rest).toBe("no earlier traffic to compare · 1 credential without a person");
    expect(noticeCopy({ share: 99.2, previousShare: 99.2, unresolvedCredentials: 0, range: "24h" }).rest).toBe("= same as previous 24h");
  });

  it("complete", () => {
    expect(noticeCopy({ share: 100, previousShare: 96, unresolvedCredentials: 0, range: "14d" })).toEqual({
      kind: "complete",
      share: "✓ 100% of model calls attributed to a person",
      lead: null,
      rest: "",
    });
  });
});

describe("directoryNoticeCopy (handoff §11U DirectoryNotice)", () => {
  it("one provider", () => {
    expect(directoryNoticeCopy(["anthropic"])).toEqual({
      title: "Admin directory not configured · Anthropic",
      body: "Anthropic API keys are named by organization only. An admin key lets AIntercept look up the person behind each key.",
    });
  });
  it("two providers", () => {
    expect(directoryNoticeCopy(["anthropic", "openai"])).toEqual({
      title: "Admin directory not configured · Anthropic and OpenAI",
      body: "Anthropic API keys and OpenAI API keys are named by organization only. An admin key lets AIntercept look up the person behind each key.",
    });
  });
  it("in the fixed provider order, whatever order they come in", () => {
    expect(directoryNoticeCopy(["openai", "anthropic"]).title).toBe("Admin directory not configured · Anthropic and OpenAI");
  });
});

describe("trendTip (handoff §11U Trend tooltip)", () => {
  it("a day bin", () => {
    const t = new Date(2026, 10, 26).toISOString();
    expect(trendTip({ t, modelCalls: 3_410, person: 3_205, orgOnly: 55, unattributed: 150 }, "day")).toBe(
      "Nov 26 · 94.0% to a person · 1.6% org only · 4.4% unattributed · 3,410 model calls",
    );
  });
  it("an hour bin names its hour", () => {
    const t = new Date(2026, 10, 30, 14).toISOString();
    expect(trendTip({ t, modelCalls: 1, person: 1, orgOnly: 0, unattributed: 0 }, "hour")).toBe("Nov 30 14:00 · 100% to a person · 0% org only · 0% unattributed · 1 model call");
  });
  it("a bin with no traffic", () => {
    const t = new Date(2026, 10, 26).toISOString();
    expect(trendTip({ t, modelCalls: 0, person: 0, orgOnly: 0, unattributed: 0 }, "day")).toBe("Nov 26 · no model calls");
  });
});

describe("the unresolved list", () => {
  it("links by credentialId, never the key hint: the Work tab, or All requests (§11V.12)", () => {
    expect(credentialHref("cred_7c21")).toBe("/people/unattributed?credential=cred_7c21&tab=work");
    expect(credentialHref("a b/c", "requests")).toBe("/people/unattributed?credential=a%20b%2Fc&tab=requests");
  });

  it("NEW: first seen at or after 24 h before now (§11V.3)", () => {
    expect(isNew(at(10, 57), NOW)).toBe(true);
    expect(isNew(new Date(NOW.getTime() - 24 * 3_600_000).toISOString(), NOW)).toBe(true);
    expect(isNew(new Date(NOW.getTime() - 24 * 3_600_000 - 1).toISOString(), NOW)).toBe(false);
  });

  it("names a lookup's outcome, its status after it (the drawer's Lookups, §11V)", () => {
    expect(lookupLine({ at: at(10, 52), outcome: "refused", httpStatus: 403 }, "inference_only_token")).toBe("refused · 403");
    expect(lookupLine({ at: at(10, 52), outcome: "org_only" }, "api_key")).toBe("no person in the admin directory");
    expect(lookupLine({ at: at(10, 52), outcome: "org_only", httpStatus: null }, "inference_only_token")).toBe("organization only");
  });

  it("a client the API can't name is unknown: shown as — with its reason", () => {
    expect(clientUnknown({ name: "unknown" })).toBe(true);
    expect(clientUnknown({ name: "curl" })).toBe(false);
  });

  it("counts credentials", () => {
    expect(credentialCount(1)).toBe("1 credential");
    expect(credentialCount(1_204)).toBe("1,204 credentials");
  });

  it("empty states", () => {
    expect(allAttributedBody(48_210)).toBe("All 48,210 model calls in this range are attributed to a person.");
    expect(unresolvedNoMatchTitle({ q: "b812", reason: "refused" })).toBe("No credentials match “b812” and REFUSED");
    expect(unresolvedNoMatchTitle({ q: "", reason: "no_lookup", provider: "openai", type: "openai_api_key" })).toBe("No credentials match NO LOOKUP and OpenAI · OpenAI API key");
    expect(unresolvedNoMatchTitle({ q: "curl" })).toBe("No credentials match “curl”");
    expect(unresolvedNoMatchTitle({})).toBe("No credentials match these filters");
  });
});
