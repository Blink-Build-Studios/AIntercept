import { deltaLine } from "../../lib/attribution";

export type DeltaPtsProps = {
  /** This range's share to a person, as a percentage; null without traffic. */
  current: number | null;
  /** The previous range's share (equal length, before this one); null without earlier traffic. */
  previous: number | null;
  /** The window's label, as in `vs previous 14d`. */
  range: string;
};

/**
 * The change in share against the previous range (handoff §11U Delta). A drop of 1.0 pt or more
 * leads with `▼ 3.0 pts` in --danger at 600, the page's only --danger; anything else is one
 * muted line.
 */
export function DeltaPts({ current, previous, range }: DeltaPtsProps) {
  const d = deltaLine(current, previous, range);
  return (
    <span className="type-data">
      {d.lead && (
        <>
          <span className="delta-lead type-data-strong text-danger">{d.lead}</span>{" "}
        </>
      )}
      <span className="delta-text text-ink-muted">{d.text}</span>
    </span>
  );
}
