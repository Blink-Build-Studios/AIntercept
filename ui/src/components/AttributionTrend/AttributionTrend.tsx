import { binLabel, shareOf, trendTip, type AttributionBin, type TrendBin } from "../../lib/attribution";
import { formatShare } from "../../lib/format";
import { useRovingFocus } from "../../lib/rovingFocus";
import { formatDay, formatTime } from "../../lib/time";
import { SHARE_FILL } from "../ShareBar/ShareBar";
import { Tooltip } from "../Tooltip/Tooltip";
import "../ShareBar/ShareBar.css";
import "./AttributionTrend.css";

export type AttributionTrendProps = {
  bins: AttributionBin[];
  /** Hour bins for a range of 48 h or less (24h), day bins otherwise. */
  bin: TrendBin;
  /** px (340 in the headline). */
  width?: number;
};

/** The plot's height and its fixed scale: 0–10% (handoff §11U Trend). */
export const TREND_HEIGHT = 56;
export const TREND_MAX_PCT = 10;
const PX_PER_PCT = TREND_HEIGHT / TREND_MAX_PCT;

/** A bin's bars in px: org only on top, unattributed below; clipped to the scale, unattributed first. */
function heights(b: AttributionBin) {
  const org = (shareOf(b.orgOnly, b.modelCalls) ?? 0) * PX_PER_PCT;
  const un = (shareOf(b.unattributed, b.modelCalls) ?? 0) * PX_PER_PCT;
  if (org + un <= TREND_HEIGHT) return { org, un, clipped: false };
  const unClipped = Math.min(un, TREND_HEIGHT);
  return { org: TREND_HEIGHT - unClipped, un: unClipped, clipped: true };
}

/** An axis time: `Nov 17` for days, `11:00` for hours. */
const axisLabel = (t: string, bin: TrendBin) => (bin === "day" ? formatDay(t) : formatTime(t, new Date(t)));

/**
 * "By day · share without a person" (handoff §11U Trend): one bar per bin of what is *not* named,
 * so taller is worse and a regression is a step up. The unattributed hatch at the bottom, org only
 * (--ink-muted) on top, on a fixed 0–10% scale; a bin over 10% is clipped with a 2px --danger cap.
 * A bin with everything named is a 1px --ink baseline; one with no traffic a 1px --line one.
 * Bins are one tab stop (←/→); each says its shares in its tooltip.
 */
export function AttributionTrend({ bins, bin, width = 340 }: AttributionTrendProps) {
  const roving = useRovingFocus({ group: "timeline", orientation: "horizontal" });
  const unnamed = bins.map((b) => ({ b, pct: shareOf(b.orgOnly + b.unattributed, b.modelCalls) }));
  const peak = unnamed.reduce<(typeof unnamed)[number] | null>((m, x) => (x.pct !== null && (m?.pct ?? -1) < x.pct ? x : m), null);
  const per = bin === "day" ? "day" : "hour";
  const summary = peak?.pct ? `Share without a person by ${per}, peak ${formatShare(peak.pct)} (${binLabel(peak.b.t, bin)})` : `Share without a person by ${per}: no model calls without a person`;
  const ends = bins.length ? [bins[0], bins[Math.floor(bins.length / 2)], bins[bins.length - 1]] : [];
  return (
    <div className="attr-trend" style={{ width }}>
      <div className="attr-trend-title type-key text-ink-faint">{`By ${per} · share without a person`}</div>
      <div className="attr-trend-body">
        <div aria-hidden className="attr-trend-y text-ink-faint">
          <span>10%</span>
          <span>5%</span>
          <span>0</span>
        </div>
        <div className="attr-trend-plot">
          <div aria-hidden className="attr-trend-grid">
            <span className="attr-trend-gridline" style={{ bottom: TREND_HEIGHT / 2 }} />
            <span className="attr-trend-gridline" style={{ bottom: TREND_HEIGHT }} />
          </div>
          <div ref={roving.ref} {...roving.props} role="group" aria-label={summary} className="attr-trend-bins" style={{ height: TREND_HEIGHT }}>
            {bins.map((b) => {
              const tip = trendTip(b, bin);
              const empty = b.modelCalls <= 0;
              const h = heights(b);
              return (
                <Tooltip key={b.t} kind="mark" content={{ body: tip }}>
                  <span role="img" aria-label={tip} data-roving className={`attr-trend-bin ${empty ? "attr-trend-bin-empty" : ""}`} style={{ height: TREND_HEIGHT }}>
                    {h.clipped && <span aria-hidden className="attr-trend-cap bg-danger" />}
                    {h.org > 0 && <span aria-hidden className={`attr-trend-part ${SHARE_FILL.org}`} style={{ height: h.org }} />}
                    {h.un > 0 && <span aria-hidden className={`attr-trend-part ${SHARE_FILL.unattributed}`} style={{ height: h.un }} />}
                    {empty && <span aria-hidden className="attr-trend-base bg-line" />}
                    {!empty && h.org + h.un === 0 && <span aria-hidden className="attr-trend-base bg-ink" />}
                  </span>
                </Tooltip>
              );
            })}
          </div>
        </div>
      </div>
      {ends.length > 0 && (
        <div aria-hidden className="attr-trend-x text-ink-faint">
          {ends.map((b, i) => (
            <span key={i}>{b ? axisLabel(b.t, bin) : ""}</span>
          ))}
        </div>
      )}
    </div>
  );
}
