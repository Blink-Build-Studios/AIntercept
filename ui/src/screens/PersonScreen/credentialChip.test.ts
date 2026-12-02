import { describe, expect, it } from "vitest";
import { credentialChip } from "./PersonScreen";

describe("credentialChip (§11V.13)", () => {
  it("names the credential by its hint and type, from meta.filter.credential", () => {
    expect(credentialChip({ credentialId: "kh-1", keyHint: "sk-ant…a3f9", credentialType: "api_key" })).toBe("credential sk-ant…a3f9 · API key");
  });
  it("reads `none` for the calls with no credential", () => {
    expect(credentialChip({ credentialId: "none", keyHint: null, credentialType: "other" })).toBe("credential none · Other or unknown");
  });
  it("names the filter alone until the API answers", () => {
    expect(credentialChip(undefined)).toBe("credential");
  });
});
