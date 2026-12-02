import { shareOf, type AttributionBin, type AttributionCounts, type TrendBin } from "../../lib/attribution";
import { formatCount, formatShare } from "../../lib/format";
import { AttributionTrend } from "../AttributionTrend/AttributionTrend";
import { DeltaPts } from "../DeltaPts/DeltaPts";
import { ShareBar, ShareSwatch, type SharePart } from "../ShareBar/ShareBar";
import { SkeletonBar } from "../Skeleton/Skeleton";
import "./AttributionHeadline.css";

export type AttributionHeadlineProps = {
  /** Model calls in the range, by how far they are attributed. */
  counts: AttributionCounts;
  /** The previous range of equal length; null when it had no traffic. */
  previous?: AttributionCounts | null;
  trend: AttributionBin[];
  /** Hour bins for 24h, day bins otherwise. */
  bin: TrendBin;
  /** The range's label (`14d`, client-side from the window, §11V.8), for `vs previous 14d`; null (All) hides the delta. */
  range: string | null;
  loading?: boolean;
};

const LEGEND: { part: SharePart; label: string; key: keyof AttributionCounts }[] = [
  { part: "person", label: "To a person", key: "person" },
  { part: "org", label: "Org only", key: "orgOnly" },
  { part: "unattributed", label: "Unattributed", key: "unattributed" },
];

/**
 * The attribution headline (handoff §11U, CompAttribution): the share of model calls attributed
 * to a person, big, with its counts and the change against the previous range; the ShareBar with
 * its three-part legend; and the trend of what is not named.
 */
export function AttributionHeadline({ counts, previous = null, trend, bin, range, loading }: AttributionHeadlineProps) {
  if (loading) {
    return (
      <div aria-busy="true" className="attr-headline attr-headline-loading border border-line bg-surface">
        <div className="attr-headline-number attr-headline-number-loading">
          <SkeletonBar width="70%" height={10} />
          <SkeletonBar width={120} height={34} />
          <SkeletonBar width="90%" height={10} faint />
        </div>
        <div className="attr-headline-share attr-headline-share-loading">
          <SkeletonBar width="100%" height={12} />
          <SkeletonBar width="60%" height={10} faint />
        </div>
        <SkeletonBar width={320} height={76} className="attr-headline-trend-skeleton" />
      </div>
    );
  }
  const total = counts.modelCalls;
  const share = shareOf(counts.person, total);
  const previousShare = previous ? shareOf(previous.person, previous.modelCalls) : null;
  return (
    <div className="attr-headline border border-line bg-surface">
      <div className="attr-headline-number">
        <span className="type-key text-ink-faint">Model calls attributed to a person</span>
        <span className="attr-headline-big text-ink">{formatShare(share)}</span>
        <span className="type-data text-ink-muted">{total > 0 ? `${formatCount(counts.person)} of ${formatCount(total)} model calls` : "no model calls in this range"}</span>
        {range !== null && <DeltaPts current={share} previous={previousShare} range={range} />}
        {total > 0 && counts.person === total && <div className="type-data text-ink-muted">✓ every model call has a person</div>}
      </div>
      <div className="attr-headline-share">
        {total > 0 ? (
          <>
            <ShareBar person={counts.person} orgOnly={counts.orgOnly} unattributed={counts.unattributed} />
            <div className="attr-legend">
              {LEGEND.map(({ part, label, key }) => (
                <div key={part} className="attr-legend-item">
                  <span className="type-key text-ink-faint">
                    <ShareSwatch part={part} />
                    {label}
                  </span>
                  <span className="attr-legend-share text-ink">{formatShare(shareOf(counts[key], total))}</span>
                  <span className="attr-legend-count text-ink-muted">{`${formatCount(counts[key])} model calls`}</span>
                </div>
              ))}
            </div>
          </>
        ) : (
          <>
            <ShareBar person={0} orgOnly={0} unattributed={0} />
            <div className="type-data text-ink-muted">To a person — · Org only — · Unattributed —</div>
          </>
        )}
      </div>
      <AttributionTrend bins={trend} bin={bin} />
    </div>
  );
}
