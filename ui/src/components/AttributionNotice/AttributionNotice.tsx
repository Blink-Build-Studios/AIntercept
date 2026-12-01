import { noticeCopy } from "../../lib/attribution";
import { SkeletonBar } from "../Skeleton/Skeleton";
import "./AttributionNotice.css";

export type AttributionNoticeProps = {
  /** The window's share of model calls attributed to a person, as a percentage (`/overview.attribution.share`); null without traffic. */
  share: number | null;
  /** The previous range's (`previousShare`); null without earlier traffic. */
  previousShare: number | null;
  /** Credentials without a person in the window. */
  unresolvedCredentials: number;
  /** `/attribution`, with the same range. */
  href: string;
  /** The window's label (`14d`), for `vs previous 14d`. */
  range: string;
  loading?: boolean;
};

/**
 * Attribution on the People page (handoff §11U), in UnattributedNotice's slot, shown once there
 * is traffic. A regression (a drop of 1.0 pt or more) takes a --line-strong border and the drop in
 * --danger; steady keeps the share in ink and the rest muted; complete is one muted line.
 */
export function AttributionNotice({ share, previousShare, unresolvedCredentials, href, range, loading }: AttributionNoticeProps) {
  if (loading) {
    return (
      <div aria-busy="true" className="attr-notice border border-line bg-surface">
        <SkeletonBar width={280} />
        <SkeletonBar width={360} height={10} faint />
      </div>
    );
  }
  if (share === null) return null;
  const n = noticeCopy({ share, previousShare, unresolvedCredentials, range });
  return (
    <div role="note" className={`attr-notice border bg-surface ${n.kind === "regression" ? "border-line-strong" : "border-line"}`}>
      {n.kind === "complete" ? (
        <span className="type-data text-ink-muted">{n.share}</span>
      ) : (
        <>
          <span className="type-data-strong text-ink">{n.share}</span>{" "}
          {n.lead && <span className="type-data-strong text-danger">{n.lead}</span>}{" "}
          {n.rest && <span className="type-body text-ink-muted">{n.rest}</span>}
        </>
      )}{" "}
      {/* Whitespace between the items only for the text's sake (screen readers, copying); flex drops it. */}
      <span className="flex-1" />
      <a href={href} className="link type-data">
        attribution ›
      </a>
    </div>
  );
}
