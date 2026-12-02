import { type AttributionCounts } from "../../lib/attribution";
import { BreakdownCells } from "./BreakdownRow";
import "./AttributionBreakdown.css";

export type BreakdownProviderRowProps = {
  /** The provider's name (`Anthropic`). */
  label: string;
  /** The provider's totals over its credential types. */
  counts: AttributionCounts;
  /** Its credentials in the list without a person. */
  unresolvedCredentials: number;
  /** The list below, filtered to this provider. */
  href?: string;
};

/**
 * A provider's totals (handoff §11U Breakdown): a --surface-raised row at 600, its credential
 * types under it. A provider with no traffic (§11V.5, `BreakdownProviderRow/noTraffic`) is a raised
 * row too: its name (600) in the first cell, and one muted cell `no traffic in this range` spanning the rest.
 */
export function BreakdownProviderRow({ label, counts, unresolvedCredentials, href }: BreakdownProviderRowProps) {
  if (counts.modelCalls <= 0) {
    return (
      <div role="row" className="dt-row breakdown-none bg-surface-raised type-data text-ink">
        <span role="cell" className="type-data-strong">
          {label}
        </span>
        <span role="cell" className="breakdown-none-note text-ink-muted">
          no traffic in this range
        </span>
      </div>
    );
  }
  return (
    <div role="row" className="dt-row breakdown-provider bg-surface-raised type-data-strong text-ink">
      <span role="cell">
        <span>{label}</span>
      </span>
      <BreakdownCells counts={counts} unresolved={unresolvedCredentials} href={href} />
    </div>
  );
}
