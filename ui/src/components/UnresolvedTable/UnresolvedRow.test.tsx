import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { plainText, reasonLine } from "../../lib/attribution";
import { NOW, ROWS, ROW_NO_DIRECTORY, ROW_PENDING, ROW_REFUSED, ROW_UNEXPECTED } from "../AttributionHeadline/specimens";
import { TooltipProvider } from "../Tooltip/Tooltip";
import { UnresolvedRow } from "./UnresolvedRow";

const draw = (ui: React.ReactElement) =>
  render(
    <TooltipProvider>
      <div role="table" aria-label="Credentials without a person">
        {ui}
      </div>
    </TooltipProvider>,
  ).container;

describe("UnresolvedRow (handoff §11U Unresolved rows, Secrets)", () => {
  it("links to the credential's traffic by its opaque id, on the Sessions tab", () => {
    draw(<UnresolvedRow row={ROW_REFUSED} directoryConfigured now={NOW} />);
    expect(screen.getByRole("row").getAttribute("href")).toBe("/people/unattributed?credential=cred_01_refused&tab=sessions");
  });

  it("a credential with no session to show (null href) is a row, not a link, and has no ›", () => {
    const c = draw(<UnresolvedRow row={ROW_PENDING} directoryConfigured now={NOW} href={null} />);
    expect(c.querySelector("a")).toBeNull();
    expect(screen.getByRole("row").textContent).not.toContain("›");
  });

  it("shows the key hint exactly as sent and nothing else of the credential, in text, attributes or the link", () => {
    for (const row of ROWS) {
      const hint = row.keyHint ?? "";
      const c = draw(<UnresolvedRow row={row} directoryConfigured now={NOW} />);
      const html = c.innerHTML;
      expect(c.textContent).toContain(hint);
      // The hint appears once, as text; never in an attribute (the link, a label, a tooltip).
      expect(html.split(hint)).toHaveLength(2);
      expect(c.querySelector("a")?.getAttribute("href")).not.toContain(hint.split("…")[0]);
      c.remove();
    }
  });

  it("line 1: hint, client and version, organization or —, model calls, seen times, the reason chip and org only / no name", () => {
    const c = draw(<UnresolvedRow row={ROW_NO_DIRECTORY} directoryConfigured={false} now={NOW} />);
    const line = c.querySelector(".unresolved-line1")?.textContent ?? "";
    expect(line).toContain("sk-ant-api…b812");
    expect(line).toContain("anthropic-sdk-python 0.42.0");
    expect(line).toContain("Northwind Labs");
    expect(line).toContain("1,180");
    expect(line).toContain("Nov 17 11:03");
    expect(line).toContain("10:55");
    expect(line).toContain("NO LOOKUP");
    expect(line).toContain("org only");
    const none = draw(<UnresolvedRow row={ROW_REFUSED} directoryConfigured now={NOW} />);
    expect(none.querySelector(".unresolved-org")?.textContent).toBe("—");
    expect(none.querySelector(".unresolved-line1")?.textContent).toContain("no name");
  });

  it("line 2: provider · type, the reason sentence and → the action, from the reason lines", () => {
    const c = draw(<UnresolvedRow row={ROW_NO_DIRECTORY} directoryConfigured={false} now={NOW} />);
    const line = reasonLine(ROW_NO_DIRECTORY, false, new Date(NOW));
    expect(c.querySelector(".unresolved-scope")?.textContent).toBe("Anthropic · API key");
    expect(c.querySelector(".unresolved-why")?.textContent).toBe(`${plainText(line.why)} → ${line.action ?? ""}`);
  });

  it("no action: the sentence alone (pending)", () => {
    const c = draw(<UnresolvedRow row={ROW_PENDING} directoryConfigured now={NOW} />);
    expect(c.querySelector(".unresolved-why")?.textContent).toBe("Lookup in progress, started 10:57.");
  });

  it("NEW only when first seen in the last 24 h", () => {
    expect(draw(<UnresolvedRow row={ROW_PENDING} directoryConfigured now={NOW} />).textContent).toContain("NEW");
    expect(draw(<UnresolvedRow row={ROW_UNEXPECTED} directoryConfigured now={NOW} />).querySelector(".unresolved-hint")?.textContent).toBe("sk-proj…e8d2");
  });
});
