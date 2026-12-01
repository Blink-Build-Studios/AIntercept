import { shareBarLabel } from "../../lib/attribution";
import "./ShareBar.css";

export type SharePart = "person" | "org" | "unattributed";

export type ShareBarProps = {
  person: number;
  orgOnly: number;
  unattributed: number;
  /** px; default: the container's width (the headline). Breakdown rows use 180. */
  width?: number;
  /** px: 12 in the headline, 8 in breakdown rows. */
  height?: number;
};

/** A part's fill, also the legend's swatch: --ink, --ink-muted, or the --ink-faint hatch with its outline. */
export const SHARE_FILL: Record<SharePart, string> = { person: "share-person bg-ink", org: "share-org bg-ink-muted", unattributed: "share-unattributed" };

/** A 10px legend swatch for one part (AttributionHeadline's legend). */
export function ShareSwatch({ part }: { part: SharePart }) {
  return <span aria-hidden className={`share-swatch ${SHARE_FILL[part]}`} />;
}

/**
 * Model calls by how far they are attributed (handoff §11U ShareBar): to a person, org only,
 * unattributed, in that order, 1px apart; a non-zero part is at least 2px. One image, named
 * by its three shares. No traffic: an empty --skeleton track.
 */
export function ShareBar({ person, orgOnly, unattributed, width, height = 12 }: ShareBarProps) {
  const modelCalls = person + orgOnly + unattributed;
  const style = { width: width ?? "100%", height };
  const label = shareBarLabel({ modelCalls, person, orgOnly, unattributed });
  if (modelCalls <= 0) return <span role="img" aria-label={label} className="share-bar share-bar-empty bg-skeleton" style={style} />;
  const parts: [SharePart, number][] = [
    ["person", person],
    ["org", orgOnly],
    ["unattributed", unattributed],
  ];
  return (
    <span role="img" aria-label={label} className="share-bar" style={style}>
      {parts
        .filter(([, n]) => n > 0)
        .map(([part, n]) => (
          <span key={part} className={`share-part ${SHARE_FILL[part]}`} style={{ flexGrow: n }} />
        ))}
    </span>
  );
}
