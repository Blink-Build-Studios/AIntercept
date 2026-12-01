import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { DeltaPts } from "./DeltaPts";

const text = (el: HTMLElement) => el.textContent?.replace(/\s+/g, " ").trim();

describe("DeltaPts (handoff §11U Delta)", () => {
  it("a drop of 1.0 pt or more: the points in --danger at 600, then the previous share muted", () => {
    const { container } = render(<DeltaPts current={96.0838} previous={99.1} range="14d" />);
    const lead = container.querySelector(".text-danger");
    expect(lead?.textContent).toBe("▼ 3.0 pts");
    expect(lead?.className).toContain("type-data-strong");
    expect(text(container)).toBe("▼ 3.0 pts vs previous 14d (99.1%)");
  });

  it("anything else is one muted line, never --danger", () => {
    for (const [current, previous, out] of [
      [99.2, 99.3, "▼ 0.1 pts vs previous 14d (99.3%)"],
      [90.7, 90.6, "▲ 0.1 pts vs previous 14d (90.6%)"],
      [100, 100, "= same as previous 14d"],
      [96.1, null, "no earlier traffic to compare"],
    ] as const) {
      const { container, unmount } = render(<DeltaPts current={current} previous={previous} range="14d" />);
      expect(container.querySelector(".text-danger")).toBeNull();
      expect(text(container)).toBe(out);
      unmount();
    }
  });
});
