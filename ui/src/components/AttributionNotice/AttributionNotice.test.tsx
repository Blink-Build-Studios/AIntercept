import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { AttributionNotice } from "./AttributionNotice";

const text = (el: HTMLElement) => el.textContent?.replace(/\s+/g, " ").trim();

describe("AttributionNotice (handoff §11U Notice copy, People)", () => {
  it("regression: a line-strong border and the drop in --danger", () => {
    const { container } = render(<AttributionNotice share={96.0838} previousShare={99.1} unresolvedCredentials={8} range="14d" href="/attribution?window=14d" />);
    const note = screen.getByRole("note");
    expect(note.className).toContain("border-line-strong");
    expect(container.querySelector(".text-danger")?.textContent).toBe("▼ 3.0 pts");
    expect(text(note)).toBe("96.1% of model calls attributed to a person ▼ 3.0 pts vs previous 14d · 8 credentials without a person attribution ›");
    expect(screen.getByRole("link").getAttribute("href")).toBe("/attribution?window=14d");
  });

  it("steady: no --danger", () => {
    const { container } = render(<AttributionNotice share={99.2} previousShare={99.1} unresolvedCredentials={3} range="14d" href="#" />);
    expect(container.querySelector(".text-danger")).toBeNull();
    expect(screen.getByRole("note").className).not.toContain("border-line-strong");
    expect(text(screen.getByRole("note"))).toBe("99.2% of model calls attributed to a person ▲ 0.1 pts vs previous 14d · 3 credentials without a person attribution ›");
  });

  it("complete: one muted line", () => {
    render(<AttributionNotice share={100} previousShare={100} unresolvedCredentials={0} range="14d" href="#" />);
    expect(text(screen.getByRole("note"))).toBe("✓ 100% of model calls attributed to a person attribution ›");
  });

  it("loading: busy placeholders, no link yet", () => {
    const { container } = render(<AttributionNotice loading share={null} previousShare={null} unresolvedCredentials={0} range="14d" href="#" />);
    expect(container.querySelector("[aria-busy='true']")).not.toBeNull();
    expect(screen.queryByRole("link")).toBeNull();
  });
});
