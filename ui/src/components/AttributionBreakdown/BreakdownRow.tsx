import { credentialCount, shareOf, type AttributionCounts } from "../../lib/attribution";
import { formatCount, formatShare } from "../../lib/format";
import { unknownAttrs, unknownTip } from "../../lib/unknown";
import type { Column } from "../DataTable/DataTable";
import { ShareBar } from "../ShareBar/ShareBar";
import { Tooltip } from "../Tooltip/Tooltip";
import "./AttributionBreakdown.css";

// CompAttribution's columns (handoff §11U Breakdown). The table's min width is BREAKDOWN_MIN_WIDTH.
export const BREAKDOWN_MIN_WIDTH = 1100;
export const BREAKDOWN_COLUMNS: Column[] = [
  { id: "type", header: "Credential type", width: 260 },
  { id: "calls", header: "Model calls", width: 110, align: "right" },
  { id: "person", header: "To a person", width: 110, align: "right" },
  { id: "org", header: "Org only", width: 100, align: "right" },
  { id: "unattributed", header: "Unattributed", width: 110, align: "right" },
  { id: "share", header: "Share", width: 180 },
  { id: "without", header: "Without a person", width: "flex", align: "right" },
];
/** The ShareBar in each row: 180 × 8. */
const BAR = { width: 180, height: 8 };

/** `96.1% 46,322`: the share, then the count in --ink-faint; zero is a faint `0`, never a share. */
function ShareCell({ part, total }: { part: number; total: number }) {
  return (
    <span role="cell" className="dt-right">
      {part > 0 && `${formatShare(shareOf(part, total))} `}
      <span className="text-ink-faint">{formatCount(part)}</span>
    </span>
  );
}

/**
 * Without a person: the credentials in the list below, as a link that filters it (`2 credentials ›`);
 * `✓ all named` when every call has a person; `—` for org-only calls covered by another type's
 * credentials (§11U: never happens today).
 */
function WithoutCell({ counts, unresolved, href }: { counts: AttributionCounts; unresolved: number; href?: string }) {
  if (unresolved > 0) {
    const text = `${credentialCount(unresolved)} ›`;
    return (
      <span role="cell" className="dt-right">
        {href ? (
          <a href={href} className="link">
            {text}
          </a>
        ) : (
          text
        )}
      </span>
    );
  }
  if (counts.person === counts.modelCalls) {
    return (
      <span role="cell" className="dt-right">
        <span className="text-ink-muted">✓ all named</span>
      </span>
    );
  }
  const why = "org only through credentials listed under another type";
  return (
    <Tooltip content={unknownTip("Without a person", why)}>
      <span role="cell" className="dt-right text-ink-faint" {...unknownAttrs(why)}>
        —
      </span>
    </Tooltip>
  );
}

/** The cells every breakdown row shares, after its label. */
export function BreakdownCells({ counts, unresolved, href }: { counts: AttributionCounts; unresolved: number; href?: string }) {
  const total = counts.modelCalls;
  return (
    <>
      <span role="cell" className="dt-right">
        {formatCount(total)}
      </span>
      <ShareCell part={counts.person} total={total} />
      <ShareCell part={counts.orgOnly} total={total} />
      <ShareCell part={counts.unattributed} total={total} />
      <span role="cell">
        <ShareBar person={counts.person} orgOnly={counts.orgOnly} unattributed={counts.unattributed} {...BAR} />
      </span>
      <WithoutCell counts={counts} unresolved={unresolved} href={href} />
    </>
  );
}

export type BreakdownRowProps = {
  /** The credential type's name (`Claude Code sign-in`). */
  label: string;
  counts: AttributionCounts;
  /** Credentials of this type in the list without a person. */
  unresolvedCredentials: number;
  /** The list below, filtered to this provider and type. */
  href?: string;
};

/** One credential type under its provider (handoff §11U Breakdown): indented, `share count` cells, a 180px ShareBar. */
export function BreakdownRow({ label, counts, unresolvedCredentials, href }: BreakdownRowProps) {
  return (
    <div role="row" className="dt-row breakdown-row type-data text-ink">
      <span role="cell">
        <span className="breakdown-type">{label}</span>
      </span>
      <BreakdownCells counts={counts} unresolved={unresolvedCredentials} href={href} />
    </div>
  );
}
