import { AboutThisData, type AboutState } from "../../components/AboutThisData/AboutThisData";
import type { Schemas } from "../../api/types";
import { AppBar } from "../../components/AppBar/AppBar";
import { AttributionBreakdown, type BreakdownProviderData } from "../../components/AttributionBreakdown/AttributionBreakdown";
import { AttributionHeadline } from "../../components/AttributionHeadline/AttributionHeadline";
import { Banner, type BannerProps } from "../../components/Banner/Banner";
import { Button } from "../../components/Button/Button";
import { CredentialDrawer } from "../../components/CredentialDrawer/CredentialDrawer";
import { DirectoryNotice } from "../../components/DirectoryNotice/DirectoryNotice";
import { EmptyState } from "../../components/EmptyState/EmptyState";
import { ErrorState } from "../../components/ErrorState/ErrorState";
import { PageHeader } from "../../components/PageHeader/PageHeader";
import { RegionState } from "../../components/RegionState/RegionState";
import { UnresolvedFilters, type TypeOption } from "../../components/UnresolvedFilters/UnresolvedFilters";
import { UnresolvedTable } from "../../components/UnresolvedTable/UnresolvedTable";
import { UpdatedAgo, type UpdatedAgoProps } from "../../components/UpdatedAgo/UpdatedAgo";
import {
  CREDENTIAL_TYPE_ORDER,
  PROVIDER_ORDER,
  allAttributedBody,
  binsOf,
  countsOf,
  unresolvedNoMatchTitle,
  type AttributionProvider,
  type CredentialType,
  type Reason,
  type UnresolvedCredential,
} from "../../lib/attribution";
import { formatCount } from "../../lib/format";
import { slowNotice, type Region } from "../../lib/region";
import { formatDayTime } from "../../lib/time";
import "./AttributionScreen.css";

/** The window presets, as the People page's (handoff §11U: the same window selector). */
export const ATTRIBUTION_WINDOWS = [
  { value: "24h", label: "24h" },
  { value: "7d", label: "7d" },
  { value: "14d", label: "14d" },
  { value: "all", label: "All" },
];

/** The list's filters, as the URL holds them (handoff §11U: every filter in the URL; §11V.7: no sort). */
export type AttributionFilters = {
  reason: Reason | null;
  provider: AttributionProvider | null;
  type: CredentialType | null;
  q: string;
};

/** The open credential drawer (handoff §11V.1): its row from the list, and endpoint #20's detail. */
export type CredentialDrawerState = {
  row: UnresolvedCredential;
  detail: Region<Schemas["CredentialDetailResponse"]>;
  onRetry: () => void;
  onClose: () => void;
};

export type AttributionScreenProps = {
  /** "About this data": the AppBar button and the drawer (`?about=1`). */
  about?: AboutState;
  /** The time window (24h | 7d | 14d | all), and the one whose request is in flight. */
  window: { value: string; onChange: (w: string) => void; pending?: string | null };
  /** The range the window covers, for the subtitle (`Nov 17 11:00 → Dec 1 10:58 · 14d`); `from` absent for All. */
  range: { from?: string; to: string };
  updated: UpdatedAgoProps;
  data: Region<Schemas["AttributionResponse"]>;
  onRetry: () => void;
  filters: AttributionFilters;
  onReason: (reason: Reason | null) => void;
  onQuery: (q: string) => void;
  /** Sets the provider and type filter (the Type menu). */
  onScope: (provider: AttributionProvider, type: CredentialType) => void;
  /** Clears the provider and type filter (the Type menu's chip). */
  onClearScope: () => void;
  /** Clears every filter of the list (its no-match state). */
  onClearFilters: () => void;
  onPage: (page: number) => void;
  /** The list filtered to a provider, or a provider and type (the breakdown's "Without a person" links). */
  scopeHref: (provider: AttributionProvider, type?: CredentialType) => string;
  /** Opens a row's credential drawer (a click, or Enter on the row). */
  onOpenCredential: (row: UnresolvedCredential) => void;
  /** The open drawer (`?cred=`); null when none is. */
  drawer?: CredentialDrawerState | null;
  /** The empty range's "Show all time". */
  onShowAllTime: () => void;
  /** How to add an admin key (the DirectoryNotice's link: the setup docs, §11U open question 1). */
  directoryHelpHref: string;
  peopleHref: string;
  /** Delayed data or a failed refresh (§5.3): the data stays. */
  banner?: BannerProps;
  /** "now", for the rows' times and NEW. */
  now: string;
};

const FOOTNOTE = "Counts are model calls. Each credential is looked up once, against its provider’s own account endpoint. Only key hints are shown, never the credential.";
const API_KEY_TYPES: ReadonlySet<string> = new Set(["api_key", "openai_api_key"]);

/** The API's `byProvider` as the breakdown's rows. */
export function breakdownOf(byProvider: Schemas["ProviderCounts"][]): BreakdownProviderData[] {
  return byProvider.map((p) => ({
    provider: p.provider,
    counts: countsOf(p),
    types: p.credentialTypes.map((t) => ({ type: t.credentialType, counts: countsOf(t), unresolvedCredentials: t.unresolvedCredentials })),
  }));
}

/** The Type menu's entries (§11V.7): each provider's types with credentials without a person, in the breakdown's order. */
export function typeOptions(byProvider: Schemas["ProviderCounts"][]): TypeOption[] {
  return PROVIDER_ORDER.flatMap((provider) =>
    CREDENTIAL_TYPE_ORDER.flatMap((type) => {
      const t = byProvider.find((p) => p.provider === provider)?.credentialTypes.find((x) => x.credentialType === type);
      return t && t.unresolvedCredentials > 0 ? [{ provider, type, count: t.unresolvedCredentials }] : [];
    }),
  );
}

/** The providers the DirectoryNotice names: API-key traffic in the range, and no admin directory (handoff §11U). */
export function unconfiguredDirectories(d: Schemas["Attribution"]): AttributionProvider[] {
  return d.directories
    .filter((dir) => !dir.configured)
    .map((dir) => dir.provider)
    .filter((p) => d.byProvider.some((x) => x.provider === p && x.credentialTypes.some((t) => API_KEY_TYPES.has(t.credentialType) && t.modelCalls > 0)));
}

/** `7 credential types · 2 providers`. */
function breakdownMeta(d: Schemas["Attribution"]): string {
  const types = d.byProvider.reduce((n, p) => n + p.credentialTypes.length, 0);
  const providers = d.byProvider.length;
  return `${formatCount(types)} credential ${types === 1 ? "type" : "types"} · ${formatCount(providers)} ${providers === 1 ? "provider" : "providers"}`;
}

/** The list's count (AttributionFiltered): `8`, or `1 of 8` when the filters keep fewer than every credential. */
function listMeta(d: Schemas["Attribution"], filtered: boolean): string {
  const every = d.byProvider.reduce((n, p) => n + p.credentialTypes.reduce((m, t) => m + t.unresolvedCredentials, 0), 0);
  return filtered && d.unresolved.total !== every ? `${formatCount(d.unresolved.total)} of ${formatCount(every)}` : formatCount(d.unresolved.total);
}

/** A section's title and its count (Attribution.dc.html): `By provider and credential type  7 credential types · 2 providers`. */
function SectionHead({ title, meta }: { title: string; meta: string }) {
  return (
    <div className="attribution-section-head">
      <h2 className="type-key text-ink">{title}</h2>
      <span className="type-data text-ink-faint">{meta}</span>
    </div>
  );
}

/**
 * The Attribution page (handoff §11U, §11V; Attribution.dc.html and its state boards): who is behind each model
 * call. The headline share and its trend, the breakdown by provider and credential type, and the credentials
 * without a person, filtered and paged by the URL; a row opens its credential's drawer over the page.
 */
export function AttributionScreen(p: AttributionScreenProps) {
  const d = p.data.data?.data;
  const meta = p.data.data?.meta;
  const win = p.window.value;
  // The range's label is the window's (§11V.8): `14d`; All has no previous range, so no delta.
  const rangeLabel = win === "all" ? null : win;
  const subtitle = p.range.from ? `${formatDayTime(p.range.from)} → ${formatDayTime(p.range.to)} · ${win}` : "all time";
  const loading = (
    <div className="attribution-body">
      <AttributionHeadline counts={{ modelCalls: 0, person: 0, orgOnly: 0, unattributed: 0 }} trend={[]} bin="day" range={rangeLabel} loading />
      <section className="attribution-section">
        <SectionHead title="By provider and credential type" meta="loading…" />
        <AttributionBreakdown providers={[]} loading />
      </section>
      <section className="attribution-section">
        <SectionHead title="Credentials without a person" meta="loading…" />
        <UnresolvedTable rows={[]} total={0} page={1} directories={[]} onPage={p.onPage} loading />
      </section>
    </div>
  );
  const filtered = !!(p.filters.reason || p.filters.provider || p.filters.type || p.filters.q);
  const failed = p.data.status === "error" && !d;
  const drawer = p.drawer;
  const drawerDetail = drawer?.detail.data?.data;
  return (
    <>
      <AppBar
        breadcrumb={[{ label: "people", href: p.peopleHref }, { label: "attribution" }]}
        window={{ ...p.window, options: ATTRIBUTION_WINDOWS, "aria-label": "Range" }}
        windowLabel="Range"
        updated={<UpdatedAgo {...p.updated} />}
        attribution={{ href: "/attribution", current: true }}
        onAbout={p.about?.onOpen}
      />
      {p.about?.open && <AboutThisData contentRetained={p.about.contentRetained} products={p.about.products} onClose={p.about.onClose} />}
      {p.banner && <Banner {...p.banner} page />}
      <PageHeader title="Attribution" subtitle={`who is behind each model call · ${subtitle}`} />
      <main className="attribution-screen page-enter">
        {failed && p.data.error ? (
          // The first load failed (§11V.4: ErrorState/loadFailed): its message and query id, Retry, back to People.
          <ErrorState
            title="Couldn’t load attribution"
            body={p.data.error.message}
            meta={p.data.error.queryId ? `query ${p.data.error.queryId}` : undefined}
            onRetry={p.onRetry}
            back={{ label: "← Back to people", href: p.peopleHref }}
          />
        ) : (
          <RegionState
            status={p.data.status === "empty" ? "ready" : p.data.status}
            slow={slowNotice(p.data, "attribution")}
            hasData={!!d}
            label="attribution"
            skeleton={loading}
            error={p.data.error && { ...p.data.error, title: "Couldn’t load attribution", onRetry: p.onRetry }}
          >
            {d && (
              <div className="attribution-body">
                {unconfiguredDirectories(d).length > 0 && <DirectoryNotice providers={unconfiguredDirectories(d)} href={p.directoryHelpHref} />}
                <AttributionHeadline
                  counts={countsOf(d.headline)}
                  previous={d.previous ? countsOf(d.previous) : null}
                  trend={binsOf(d.trend)}
                  bin={d.bin}
                  range={rangeLabel}
                />
                {d.headline.modelCalls === 0 ? (
                  <EmptyState
                    compact
                    title="No model calls in this range"
                    body="Attribution starts with the first model call through the proxy. Try a longer range."
                    actions={win === "all" ? undefined : <Button onClick={p.onShowAllTime}>Show all time</Button>}
                  />
                ) : (
                  <>
                    <section className="attribution-section" aria-label="By provider and credential type">
                      <SectionHead title="By provider and credential type" meta={breakdownMeta(d)} />
                      <AttributionBreakdown providers={breakdownOf(d.byProvider)} hrefFor={p.scopeHref} />
                    </section>
                    <section id="unresolved" className="attribution-section" aria-label="Credentials without a person">
                      <SectionHead title="Credentials without a person" meta={listMeta(d, filtered)} />
                      {(d.unresolved.total > 0 || filtered) && (
                        <UnresolvedFilters
                          byReason={d.unresolved.byReason}
                          active={p.filters.reason}
                          q={p.filters.q}
                          provider={p.filters.provider}
                          type={p.filters.type}
                          types={typeOptions(d.byProvider)}
                          onReason={p.onReason}
                          onQuery={p.onQuery}
                          onScope={p.onScope}
                          onClearScope={p.onClearScope}
                        />
                      )}
                      <UnresolvedTable
                        rows={d.unresolved.rows}
                        total={d.unresolved.total}
                        page={meta?.page ?? 1}
                        pageSize={meta?.pageSize ?? undefined}
                        directories={d.directories}
                        onPage={p.onPage}
                        pageLoading={p.data.status === "refetching"}
                        now={p.now}
                        onOpen={p.onOpenCredential}
                        selectedId={drawer?.row.credentialId ?? null}
                        empty={
                          filtered ? (
                            <EmptyState
                              compact
                              title={unresolvedNoMatchTitle({ q: p.filters.q, reason: p.filters.reason, provider: p.filters.provider, type: p.filters.type })}
                              actions={<Button onClick={p.onClearFilters}>Clear filters</Button>}
                            />
                          ) : (
                            <EmptyState compact title="Every credential has a name" body={allAttributedBody(d.headline.modelCalls)} />
                          )
                        }
                      />
                    </section>
                  </>
                )}
              </div>
            )}
          </RegionState>
        )}
        <p className="type-data text-ink-faint attribution-footnote">{FOOTNOTE}</p>
      </main>
      {drawer && (
        <>
          <div className="drawer-scrim" onClick={drawer.onClose} aria-hidden />
          <div className="attribution-drawer">
            <CredentialDrawer
              row={drawerDetail ?? drawer.row}
              detail={drawerDetail}
              error={drawer.detail.status === "error" && drawer.detail.error ? { ...drawer.detail.error, onRetry: drawer.onRetry } : undefined}
              directoryConfigured={d?.directories.find((x) => x.provider === drawer.row.provider)?.configured ?? false}
              now={p.now}
              onClose={drawer.onClose}
              modal
            />
          </div>
        </>
      )}
    </>
  );
}
