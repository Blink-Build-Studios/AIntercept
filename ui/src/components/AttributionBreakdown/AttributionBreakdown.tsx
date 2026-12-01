import { CREDENTIAL_TYPE_NAME, CREDENTIAL_TYPE_ORDER, PROVIDER_NAME, PROVIDER_ORDER, type AttributionCounts, type AttributionProvider, type CredentialType } from "../../lib/attribution";
import { DataTable } from "../DataTable/DataTable";
import { SkeletonBar } from "../Skeleton/Skeleton";
import { BREAKDOWN_COLUMNS, BREAKDOWN_MIN_WIDTH, BreakdownRow } from "./BreakdownRow";
import { BreakdownProviderRow } from "./BreakdownProviderRow";
import "./AttributionBreakdown.css";

/** One provider's totals and its credential types. Mirrors §11U `byProvider[]`; to be the generated type. */
export type BreakdownProviderData = {
  provider: AttributionProvider;
  counts: AttributionCounts;
  types: { type: CredentialType; counts: AttributionCounts; unresolvedCredentials: number }[];
};

export type AttributionBreakdownProps = {
  providers: BreakdownProviderData[];
  /** The list below filtered to a provider, or a provider and type (the "Without a person" links). */
  hrefFor?: (provider: AttributionProvider, type?: CredentialType) => string;
  loading?: boolean;
};

/** The loading rows' bars (CompAttribution AttributionBreakdown/loading). */
const SKELETON_WIDTHS = [180, 160, 120, 200, 140];

/**
 * "By provider and credential type" (handoff §11U Breakdown). Providers in a fixed order, each
 * with its credential types in the brief's order; types with no traffic are left out, a provider
 * with none is one muted line. Not sortable: the list below is where to sort.
 */
export function AttributionBreakdown({ providers, hrefFor, loading }: AttributionBreakdownProps) {
  const table = (rows: React.ReactNode) => (
    <DataTable columns={BREAKDOWN_COLUMNS} minWidth={BREAKDOWN_MIN_WIDTH} label="Model calls by provider and credential type">
      {rows}
    </DataTable>
  );
  if (loading) {
    return (
      <div aria-busy="true">
        {table(
          SKELETON_WIDTHS.map((w, i) => (
            <div key={i} role="row" className="dt-row breakdown-skeleton">
              <span role="cell">
                <SkeletonBar width={w} />
              </span>
              <span role="cell" className="breakdown-skeleton-gap" />
              <span role="cell">
                <SkeletonBar width={180} height={8} faint />
              </span>
            </div>
          )),
        )}
      </div>
    );
  }
  const byProvider = new Map(providers.map((p) => [p.provider, p]));
  return table(
    PROVIDER_ORDER.map((provider) => {
      const p = byProvider.get(provider);
      const counts = p?.counts ?? { modelCalls: 0, person: 0, orgOnly: 0, unattributed: 0 };
      const types = CREDENTIAL_TYPE_ORDER.flatMap((type) => p?.types.filter((t) => t.type === type && t.counts.modelCalls > 0) ?? []);
      const unresolved = types.reduce((n, t) => n + t.unresolvedCredentials, 0);
      return [
        <BreakdownProviderRow key={provider} label={PROVIDER_NAME[provider]} counts={counts} unresolvedCredentials={unresolved} href={hrefFor?.(provider)} />,
        ...(counts.modelCalls > 0
          ? types.map((t) => (
              <BreakdownRow key={`${provider}-${t.type}`} label={CREDENTIAL_TYPE_NAME[t.type]} counts={t.counts} unresolvedCredentials={t.unresolvedCredentials} href={hrefFor?.(provider, t.type)} />
            ))
          : []),
      ];
    }),
  );
}
