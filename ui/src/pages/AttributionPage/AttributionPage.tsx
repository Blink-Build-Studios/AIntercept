import { aboutProducts, aboutState } from "../../api/hooks/aboutState";
import { useAttributionPage } from "../../api/hooks/useAttributionPage";
import { useCredentialDrawer } from "../../api/hooks/useCredentialDrawer";
import { delayedSince } from "../../api/hooks/useLive";
import { CREDENTIAL_TYPE_ORDER, PROVIDER_ORDER, REASONS, type AttributionProvider, type CredentialType, type Reason } from "../../lib/attribution";
import { useDocumentTitle } from "../../lib/useDocumentTitle";
import { AttributionScreen } from "../../screens/AttributionScreen/AttributionScreen";
import { useUrlState } from "../useUrlState";

const pick = <T extends string>(v: string | undefined, of: readonly T[]): T | null => (v && (of as readonly string[]).includes(v) ? (v as T) : null);
/** How to add an admin key: the setup docs (handoff §11U open question 1: no settings page yet). */
const DIRECTORY_HELP = "https://github.com/Blink-Build-Studios/aintercept/blob/main/docs/PROVIDERS.md#3-identity-aintercept-internal-identity";

/** `/attribution` (handoff §11U, §11V): the window, the list's filters and page, and the open drawer in the URL; polled live. */
export function AttributionPage() {
  const [url, set] = useUrlState();
  useDocumentTitle("Attribution");
  const win = url.win ?? "14d";
  const filters = {
    reason: pick<Reason>(url.reason, REASONS),
    provider: pick<AttributionProvider>(url.provider, PROVIDER_ORDER),
    type: pick<CredentialType>(url.type, CREDENTIAL_TYPE_ORDER),
    q: url.q ?? "",
  };
  const d = useAttributionPage({ win, reason: filters.reason ?? undefined, provider: filters.provider ?? undefined, type: filters.type ?? undefined, q: filters.q, page: url.page });
  const drawer = useCredentialDrawer(url.cred, d.range);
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
  // The drawer opens on the list's row, or on its own detail after a reload (the row may be on another page).
  const row = d.data.data?.data.unresolved.rows.find((r) => r.credentialId === url.cred) ?? drawer.detail.data?.data;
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
      onScope={(provider, type) => set({ provider, type })}
      onClearScope={() => set({ provider: undefined, type: undefined })}
      onClearFilters={() => set({ reason: undefined, provider: undefined, type: undefined, q: undefined })}
      onPage={(page) => set({ page })}
      scopeHref={scope}
      onOpenCredential={(r) => set({ cred: r.credentialId })}
      drawer={url.cred && row ? { row, detail: drawer.detail, onRetry: drawer.retry, onClose: () => set({ cred: undefined }) } : null}
      onShowAllTime={() => set({ win: "all" })}
      directoryHelpHref={DIRECTORY_HELP}
      peopleHref={`/people${win === "14d" ? "" : `?win=${win}`}`}
      banner={banner}
      now={now}
      about={aboutState(url.about, set, d.live.status?.data, aboutProducts(undefined))}
    />
  );
}
