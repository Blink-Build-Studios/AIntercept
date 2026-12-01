import { aboutProducts, aboutState } from "../../api/hooks/aboutState";
import { useAttributionPage } from "../../api/hooks/useAttributionPage";
import { delayedSince } from "../../api/hooks/useLive";
import { CREDENTIAL_TYPE_ORDER, PROVIDER_ORDER, REASONS, credentialHref, type AttributionProvider, type CredentialType, type Reason, type UnresolvedSort } from "../../lib/attribution";
import { useDocumentTitle } from "../../lib/useDocumentTitle";
import { AttributionScreen } from "../../screens/AttributionScreen/AttributionScreen";
import { useUrlState } from "../useUrlState";

const SORTS: readonly UnresolvedSort[] = ["modelCalls", "firstSeen", "lastSeen"];
const pick = <T extends string>(v: string | undefined, of: readonly T[]): T | null => (v && (of as readonly string[]).includes(v) ? (v as T) : null);
/** How to add an admin key: the setup docs (handoff §11U open question 1: no settings page yet). */
const DIRECTORY_HELP = "https://github.com/Blink-Build-Studios/aintercept/blob/main/docs/PROVIDERS.md#3-identity-aintercept-internal-identity";

/** `/attribution` (handoff §11U): the window, the list's filters, sort and page in the URL; polled live. */
export function AttributionPage() {
  const [url, set] = useUrlState();
  useDocumentTitle("Attribution");
  const win = url.win ?? "14d";
  const filters = {
    reason: pick<Reason>(url.reason, REASONS),
    provider: pick<AttributionProvider>(url.provider, PROVIDER_ORDER),
    type: pick<CredentialType>(url.type, CREDENTIAL_TYPE_ORDER),
    q: url.q ?? "",
    sort: pick<UnresolvedSort>(url.sort, SORTS) ?? "modelCalls",
  };
  const d = useAttributionPage({ win, reason: filters.reason ?? undefined, provider: filters.provider ?? undefined, type: filters.type ?? undefined, q: filters.q, sort: url.sort, order: url.order, page: url.page });
  const now = d.meta?.asOf ?? new Date().toISOString();
  const delayed = delayedSince(d.meta, false);
  const banner = d.refresh.failed
    ? { kind: "refreshFailed" as const, since: d.refresh.since ?? now, retryInS: d.refresh.retryInS, onRetry: d.refresh.retry, retrying: d.refresh.retrying, now: new Date(now) }
    : delayed
      ? { kind: "delayed" as const, since: delayed, now: new Date(now) }
      : undefined;
  const scope = (provider: AttributionProvider, type?: CredentialType) => {
    const p = new URLSearchParams(window.location.search);
    p.set("provider", provider);
    if (type) p.set("type", type);
    else p.delete("type");
    p.delete("page");
    return `/attribution?${p.toString()}#unresolved`;
  };
  return (
    <AttributionScreen
      window={{ value: win, onChange: (w) => set({ win: w === "14d" ? undefined : w }), pending: d.data.status === "refetching" ? win : null }}
      range={{ from: d.range.from, to: now }}
      updated={d.updated}
      data={d.data}
      onRetry={d.retry}
      filters={filters}
      onReason={(reason) => set({ reason: reason ?? undefined })}
      onQuery={(q) => set({ q }, { replace: true })}
      onClearScope={() => set({ provider: undefined, type: undefined })}
      onClearFilters={() => set({ reason: undefined, provider: undefined, type: undefined, q: undefined })}
      onPage={(page) => set({ page })}
      scopeHref={scope}
      // A credential with no session has nothing on the person page to show yet (a Design question).
      credentialHref={(r) => (r.sessions > 0 ? credentialHref(r.credentialId) : null)}
      onShowAllTime={() => set({ win: "all" })}
      directoryHelpHref={DIRECTORY_HELP}
      peopleHref={`/people${win === "14d" ? "" : `?win=${win}`}`}
      banner={banner}
      now={now}
      about={aboutState(url.about, set, d.live.status?.data, aboutProducts(undefined))}
    />
  );
}
