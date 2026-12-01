import {
  PROVIDER_NAME,
  REASON_FILTER_ORDER,
  REASON_LABEL,
  SORT_LABEL,
  providerTypeLabel,
  type AttributionProvider,
  type CredentialType,
  type Reason,
  type UnresolvedSort,
} from "../../lib/attribution";
import { formatCount } from "../../lib/format";
import { Button } from "../Button/Button";
import { FilterChip } from "../FilterChip/FilterChip";
import { TextInput } from "../TextInput/TextInput";
import "./UnresolvedFilters.css";

export type UnresolvedFiltersProps = {
  /** Credentials per reason, over the other filters (`unresolved.byReason`): the chips' counts. */
  byReason: Record<Reason, number>;
  /** The reason filter; null is All. */
  active: Reason | null;
  /** Search on key hint and client. */
  q: string;
  /** Set from the breakdown's links; shown as a removable chip. */
  provider?: AttributionProvider | null;
  type?: CredentialType | null;
  sort: UnresolvedSort;
  onReason: (reason: Reason | null) => void;
  onQuery: (q: string) => void;
  /** Clears the provider and type filter. */
  onClearScope?: () => void;
};

const sentence = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

/**
 * The unresolved list's filters (handoff §11U, CompAttribution UnresolvedFilters): search on key
 * hint and client; the reason, one at a time, with counts (All first, the ink fill when on); the
 * provider and type from the breakdown links; the sort, said on the right. All live in the URL.
 */
export function UnresolvedFilters({ byReason, active, q, provider, type, sort, onReason, onQuery, onClearScope }: UnresolvedFiltersProps) {
  const all = REASON_FILTER_ORDER.reduce((n, r) => n + byReason[r], 0);
  const scope = provider ? (type ? providerTypeLabel(provider, type) : PROVIDER_NAME[provider]) : null;
  const option = (key: string, label: string, n: number, on: boolean, pick: () => void) => (
    <Button key={key} pressed={on} className="reason-filter" onClick={pick}>
      {label} <span className="reason-filter-count">{formatCount(n)}</span>
    </Button>
  );
  return (
    <div className="unresolved-filters">
      <span className="unresolved-search">
        <TextInput id="unresolved-q" label="Search credentials" hideLabel placeholder="key hint or client…" value={q} onChange={onQuery} />
      </span>
      {scope && <FilterChip tone="neutral" label={scope} onRemove={onClearScope} removeLabel={`Remove filter: ${scope}`} />}
      <span id="unresolved-reason-label" className="unresolved-reason-label type-key text-ink-faint">
        Reason
      </span>
      <span role="group" aria-labelledby="unresolved-reason-label" className="unresolved-reasons">
        {option("all", "All", all, active === null, () => onReason(null))}
        {REASON_FILTER_ORDER.map((r) => option(r, sentence(REASON_LABEL[r]), byReason[r], active === r, () => onReason(active === r ? null : r)))}
      </span>
      <span className="flex-1" />
      <span className="type-data text-ink-muted">{`sorted by ${SORT_LABEL[sort]}`}</span>
    </div>
  );
}
