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
 * types under it. A provider with no traffic is one muted line, `Google · no traffic in this range`.
 */
export function BreakdownProviderRow({ label, counts, unresolvedCredentials, href }: BreakdownProviderRowProps) {
  if (counts.modelCalls <= 0) {
    return (
      <div role="row" className="dt-row breakdown-none type-data text-ink-muted">
        <span role="cell">{`${label} · no traffic in this range`}</span>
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
