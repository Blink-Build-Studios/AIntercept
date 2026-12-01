import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { TREND, TREND_CLIPPED, TREND_COMPLETE, TREND_EMPTY, TREND_HOURS } from "../AttributionHeadline/specimens";
import { TooltipProvider } from "../Tooltip/Tooltip";
import { AttributionTrend } from "./AttributionTrend";

const draw = (ui: React.ReactElement) => render(<TooltipProvider>{ui}</TooltipProvider>).container;
const bins = (c: HTMLElement) => [...c.querySelectorAll<HTMLElement>(".attr-trend-bin")];
const px = (el: Element | null) => parseFloat((el as HTMLElement | null)?.style.height ?? "0");

describe("AttributionTrend (handoff §11U Trend)", () => {
  it("one bar per bin of what is not named: org only on top, the unattributed hatch at the bottom, on a 0–10% scale over 56px", () => {
    const c = draw(<AttributionTrend bins={TREND} bin="day" />);
    expect(bins(c)).toHaveLength(14);
    const nov26 = bins(c)[9] as HTMLElement;
    const parts = [...nov26.querySelectorAll(".attr-trend-part")];
    expect(parts.map((p) => p.className.match(/share-(org|unattributed)\b/)?.[1])).toEqual(["org", "unattributed"]);
    expect(px(parts[0] ?? null)).toBeCloseTo(1.61 * 5.6, 0);
    expect(px(parts[1] ?? null)).toBeCloseTo(4.4 * 5.6, 0);
    expect(nov26.getAttribute("aria-label")).toBe("Nov 26 · 94.0% to a person · 1.6% org only · 4.4% unattributed · 3,410 model calls");
  });

  it("labels the first, middle and last bin", () => {
    const c = draw(<AttributionTrend bins={TREND} bin="day" />);
    expect([...c.querySelectorAll(".attr-trend-x span")].map((s) => s.textContent)).toEqual(["Nov 17", "Nov 24", "Nov 30"]);
    expect(c.querySelector(".attr-trend-title")?.textContent).toBe("By day · share without a person");
  });

  it("hour bins for 24h", () => {
    const c = draw(<AttributionTrend bins={TREND_HOURS} bin="hour" />);
    expect(c.querySelector(".attr-trend-title")?.textContent).toBe("By hour · share without a person");
    expect([...c.querySelectorAll(".attr-trend-x span")].map((s) => s.textContent)).toEqual(["11:00", "23:00", "10:00"]);
  });

  it("a bin over 10% is clipped to the scale with a 2px --danger cap", () => {
    const c = draw(<AttributionTrend bins={TREND_CLIPPED} bin="day" />);
    const clipped = bins(c)[10] as HTMLElement;
    const total = [...clipped.querySelectorAll(".attr-trend-part")].reduce((n, p) => n + px(p), 0);
    expect(total).toBeCloseTo(56, 5);
    expect(clipped.querySelector(".attr-trend-cap.bg-danger")).not.toBeNull();
    expect(c.querySelectorAll(".attr-trend-cap")).toHaveLength(1);
  });

  it("a bin with everything named is a 1px --ink baseline; a bin with no traffic a 1px --line one", () => {
    const done = draw(<AttributionTrend bins={TREND_COMPLETE} bin="day" />);
    expect(bins(done).every((b) => b.querySelector(".attr-trend-base.bg-ink"))).toBe(true);
    const none = draw(<AttributionTrend bins={TREND_EMPTY} bin="day" />);
    expect(bins(none).every((b) => b.querySelector(".attr-trend-base.bg-line") && !b.querySelector(".attr-trend-part"))).toBe(true);
  });
});
