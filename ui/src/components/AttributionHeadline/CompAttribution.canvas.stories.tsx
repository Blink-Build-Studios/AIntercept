// Parity specimens: CompAttribution.dc.html (handoff §11U, §11V) with the sheet's own content, measured
// by `make parity`. Every Canvas/Attribution/* story renders this sheet; specimens nested inside
// another (a headline's bar and trend, a table's rows and chips) are tagged where they render.
// The EmptyState, ErrorState and Pagination specimens are on those components' own canvas stories.
import type { Meta, StoryObj } from "@storybook/react";
import { fn } from "@storybook/test";
import type { CSSProperties, ReactNode } from "react";
import { ParityTags, type ParityTarget } from "../../test/ParityTag";
import { AttributionBreakdown } from "../AttributionBreakdown/AttributionBreakdown";
import { BREAKDOWN_COLUMNS, BREAKDOWN_MIN_WIDTH, BreakdownRow } from "../AttributionBreakdown/BreakdownRow";
import { CredentialDrawer } from "../CredentialDrawer/CredentialDrawer";
import { AttributionNotice } from "../AttributionNotice/AttributionNotice";
import { columnVars } from "../DataTable/DataTable";
import { CREDENTIAL_TYPE_NAME } from "../../lib/attribution";
import { DirectoryNotice } from "../DirectoryNotice/DirectoryNotice";
import { ReasonChip } from "../ReasonChip/ReasonChip";
import { UnresolvedFilters } from "../UnresolvedFilters/UnresolvedFilters";
import { UNRESOLVED_COLUMNS, UNRESOLVED_MIN_WIDTH, UnresolvedTable } from "../UnresolvedTable/UnresolvedTable";
import { UnresolvedRow } from "../UnresolvedTable/UnresolvedRow";
import { AttributionHeadline } from "./AttributionHeadline";
import {
  BREAKDOWN,
  BREAKDOWN_COMPLETE,
  BY_REASON,
  COMPLETE,
  DIRECTORIES,
  DRAWER_NO_SESSIONS,
  DRAWER_NO_SESSIONS_DETAIL,
  DRAWER_WITH_SESSIONS,
  DRAWER_WITH_SESSIONS_DETAIL,
  EMPTY,
  OTHER_ROWS,
  NOW,
  PREVIOUS_COMPLETE,
  PREVIOUS_REGRESSION,
  PREVIOUS_STEADY,
  REGRESSION,
  ROWS,
  ROW_NO_DIRECTORY,
  ROW_REFUSED,
  STEADY,
  TREND,
  TYPE_OPTIONS,
  TYPE_OTHER,
  TREND_COMPLETE,
  TREND_EMPTY,
} from "./specimens";

/** The sheet's column: 1440 less 48px each side. */
const WIDTH = 1344;
const P = ({ spec, children }: { spec: string; children: ReactNode }) => (
  <div data-parity={spec} className="grid items-start" style={{ gridTemplateColumns: `${WIDTH}px` }}>
    {children}
  </div>
);
/** An inline specimen (a chip): no box of its own. */
const I = ({ spec, children }: { spec: string; children: ReactNode }) => (
  <span data-parity={spec} className="contents">
    {children}
  </span>
);
/** A row alone, on the unresolved table's columns, with its hairline; `framed` in the sheet's 1px frame (§11V's rows). */
const Row = ({ spec, framed, children }: { spec: string; framed?: boolean; children: ReactNode }) => (
  <div
    className={framed ? "border border-line bg-surface" : undefined}
    style={{ width: WIDTH, boxSizing: "border-box", ...columnVars(UNRESOLVED_COLUMNS), "--dt-min-width": `${UNRESOLVED_MIN_WIDTH}px` } as CSSProperties}
  >
    <div role="table" aria-label="Credentials without a person" data-parity={spec} className="dt-grid">
      {children}
    </div>
  </div>
);

/** A breakdown row alone in the sheet's frame, on the breakdown's columns, with the table's hairline (tagged by TARGETS). */
const BreakdownAlone = ({ children }: { children: ReactNode }) => (
  <div
    className="breakdown-alone border border-line bg-surface"
    style={{ width: WIDTH, boxSizing: "border-box", ...columnVars(BREAKDOWN_COLUMNS), "--dt-min-width": `${BREAKDOWN_MIN_WIDTH}px` } as CSSProperties}
  >
    <div role="table" aria-label="Model calls by provider and credential type" className="dt-grid">
      {children}
    </div>
  </div>
);
/** The type `other`'s rows (§11V.9), in OTHER_ROWS' order. */
const OTHER = ["otherNoCredential", "otherUnrecognized", "otherNotRecorded"];
/** The typeSet filters' reason counts: the one API key, no lookup. */
const BY_REASON_TYPE_SET = { refused: 0, no_lookup: 1, unexpected: 0, unreachable: 0, invalid: 0, pending: 0 };

const nth = (spec: string, n: number) => `[data-parity='${spec}'] .dt-grid > [role='row']:nth-child(${n})`;
/** Rows of a table specimen, by position (the header is row 1), with their ShareBars. */
const rows = (table: string, names: (string | null)[], bars = true): ParityTarget[] =>
  names.flatMap((name, i) =>
    name === null
      ? []
      : [
          { spec: name, selector: nth(table, i + 2) },
          ...(bars ? [{ spec: `${name}Bar`, selector: `${nth(table, i + 2)} .share-bar` }] : []),
        ],
  );

const TARGETS: ParityTarget[] = [
  // Headlines: the delta, the bar and the trend inside each.
  { spec: "DeltaPts/drop", selector: "[data-parity='AttributionHeadline/regression'] .delta-lead" },
  { spec: "ShareBar/regression", selector: "[data-parity='AttributionHeadline/regression'] .share-bar" },
  { spec: "AttributionHeadline/regressionTrend", selector: "[data-parity='AttributionHeadline/regression'] .attr-trend" },
  { spec: "DeltaPts/smallDrop", selector: "[data-parity='AttributionHeadline/steady'] .delta-text" },
  { spec: "AttributionHeadline/steadyBar", selector: "[data-parity='AttributionHeadline/steady'] .share-bar" },
  { spec: "AttributionHeadline/steadyTrend", selector: "[data-parity='AttributionHeadline/steady'] .attr-trend" },
  { spec: "AttributionHeadline/completeBar", selector: "[data-parity='AttributionHeadline/complete'] .share-bar" },
  { spec: "AttributionHeadline/completeTrend", selector: "[data-parity='AttributionHeadline/complete'] .attr-trend" },
  { spec: "AttributionHeadline/emptyTrend", selector: "[data-parity='AttributionHeadline/empty'] .attr-trend" },
  // Breakdown rows, in the sheet's order.
  ...rows("AttributionBreakdown/default", [
    "BreakdownProviderRow",
    "BreakdownRow/gapSmall",
    "BreakdownRow/gap",
    "BreakdownRow/orgOnly",
    "BreakdownRow/complete",
    "BreakdownRow/orgOnlyAll",
    "BreakdownProviderRow/openai",
    "BreakdownRow/openai0",
    "BreakdownRow/openai1",
  ]),
  { spec: "BreakdownProviderRow/noTraffic", selector: nth("AttributionBreakdown/default", 11) },
  { spec: "BreakdownProviderRow/noTrafficComplete", selector: nth("AttributionBreakdown/complete", 11) },
  { spec: "BreakdownRow/other", selector: ".breakdown-alone .dt-grid > [role='row']" },
  { spec: "BreakdownRow/otherBar", selector: ".breakdown-alone .share-bar" },
  // The filters' Type menu button and the chip it sets.
  { spec: "UnresolvedFilters/defaultType", selector: "[data-parity='UnresolvedFilters/default'] .type-menu-button" },
  { spec: "UnresolvedFilters/typeSetType", selector: "[data-parity='UnresolvedFilters/typeSet'] .type-menu-button" },
  { spec: "UnresolvedFilters/typeSetChip", selector: "[data-parity='UnresolvedFilters/typeSet'] .filter-chip" },
  ...rows("AttributionBreakdown/complete", [
    "BreakdownProviderRowComplete",
    "BreakdownRow/gapSmallComplete",
    "BreakdownRow/gapComplete",
    "BreakdownRow/orgOnlyComplete",
    "BreakdownRow/completeComplete",
    "BreakdownRow/orgOnlyAllComplete",
    "BreakdownProviderRow/openaiComplete",
    "BreakdownRow/openai0Complete",
    "BreakdownRow/openai1Complete",
  ]),
  // Unresolved rows, one per reason, and their chips.
  ...["refused", "noLookupWorker", "noLookupOrgOnly", "unexpected", "noLookupServiceKey", "unreachable", "invalid", "pending"].flatMap((name, i) => [
    { spec: `UnresolvedRow/${name}`, selector: nth("UnresolvedTable/default", i + 2) },
    { spec: `UnresolvedRow/${name}Chip`, selector: `${nth("UnresolvedTable/default", i + 2)} .unresolved-reason .chip` },
  ]),
  { spec: "ReasonChip/inHover", selector: "[data-parity='UnresolvedRow/hover'] .unresolved-reason .chip" },
  { spec: "ReasonChip/inFocus", selector: "[data-parity='UnresolvedRow/focus'] .unresolved-reason .chip" },
  { spec: "ReasonChip/inNoDirectory", selector: "[data-parity='UnresolvedRow/noDirectory'] .unresolved-reason .chip" },
  // The type `other`'s rows (§11V.9), and their chips.
  ...OTHER.map((name) => ({ spec: `UnresolvedRow/${name}Chip`, selector: `[data-parity='UnresolvedRow/${name}'] .unresolved-reason .chip` })),
  // The drawer's header and its ReasonChip.
  { spec: "CredentialDrawerHeader", selector: "[data-parity='CredentialDrawer/withSessions'] .credential-header" },
  { spec: "CredentialDrawer/withSessionsChip", selector: "[data-parity='CredentialDrawer/withSessions'] .credential-header .chip" },
  { spec: "CredentialDrawerHeaderNoSessions", selector: "[data-parity='CredentialDrawer/noSessions'] .credential-header" },
  { spec: "CredentialDrawer/noSessionsChip", selector: "[data-parity='CredentialDrawer/noSessions'] .credential-header .chip" },
];

const hrefFor = () => "#unresolved";

/** CompAttribution, specimen by specimen. */
export function CompAttributionSheet() {
  return (
    <ParityTags targets={TARGETS}>
      <div className="flex flex-col items-start gap-3" style={{ padding: 48 }}>
        <P spec="AttributionHeadline/regression">
          <AttributionHeadline counts={REGRESSION} previous={PREVIOUS_REGRESSION} trend={TREND} bin="day" range="14d" />
        </P>
        <P spec="AttributionHeadline/steady">
          <AttributionHeadline counts={STEADY} previous={PREVIOUS_STEADY} trend={TREND} bin="day" range="14d" />
        </P>
        <P spec="AttributionHeadline/complete">
          <AttributionHeadline counts={COMPLETE} previous={PREVIOUS_COMPLETE} trend={TREND_COMPLETE} bin="day" range="14d" />
        </P>
        <P spec="AttributionHeadline/empty">
          <AttributionHeadline counts={EMPTY} previous={null} trend={TREND_EMPTY} bin="day" range="14d" />
        </P>
        <P spec="AttributionHeadline/loading">
          <AttributionHeadline counts={EMPTY} trend={[]} bin="day" range="14d" loading />
        </P>

        <P spec="AttributionBreakdown/default">
          <AttributionBreakdown providers={BREAKDOWN} hrefFor={hrefFor} />
        </P>
        <P spec="AttributionBreakdown/complete">
          <AttributionBreakdown providers={BREAKDOWN_COMPLETE} hrefFor={hrefFor} />
        </P>
        <BreakdownAlone>
          <BreakdownRow label={CREDENTIAL_TYPE_NAME[TYPE_OTHER.type]} counts={TYPE_OTHER.counts} unresolvedCredentials={TYPE_OTHER.unresolvedCredentials} href="#unresolved" />
        </BreakdownAlone>
        <P spec="AttributionBreakdown/loading">
          <AttributionBreakdown providers={[]} loading />
        </P>

        <div className="flex gap-2">
          <I spec="ReasonChip/no_lookup">
            <ReasonChip reason="no_lookup" />
          </I>
          <I spec="ReasonChip/refused">
            <ReasonChip reason="refused" />
          </I>
          <I spec="ReasonChip/invalid">
            <ReasonChip reason="invalid" />
          </I>
          <I spec="ReasonChip/unreachable">
            <ReasonChip reason="unreachable" />
          </I>
          <I spec="ReasonChip/unexpected">
            <ReasonChip reason="unexpected" />
          </I>
          <I spec="ReasonChip/pending">
            <ReasonChip reason="pending" />
          </I>
        </div>
        <P spec="UnresolvedFilters/default">
          <UnresolvedFilters byReason={BY_REASON} active={null} q="" types={TYPE_OPTIONS} onReason={fn()} onQuery={fn()} />
        </P>
        <P spec="UnresolvedFilters/typeSet">
          <UnresolvedFilters byReason={BY_REASON_TYPE_SET} active={null} q="" provider="anthropic" type="api_key" types={TYPE_OPTIONS} onReason={fn()} onQuery={fn()} onClearScope={fn()} />
        </P>
        <P spec="UnresolvedTable/default">
          <UnresolvedTable rows={ROWS} total={ROWS.length} page={1} directories={DIRECTORIES} onPage={fn()} now={NOW} />
        </P>
        <Row spec="UnresolvedRow/hover">
          <UnresolvedRow row={ROW_REFUSED} directoryConfigured now={NOW} data-force="hover" />
        </Row>
        <Row spec="UnresolvedRow/focus">
          <UnresolvedRow row={ROW_REFUSED} directoryConfigured now={NOW} data-force="focus" />
        </Row>
        <Row spec="UnresolvedRow/noDirectory">
          <UnresolvedRow row={ROW_NO_DIRECTORY} directoryConfigured={false} now={NOW} />
        </Row>
        {OTHER_ROWS.map((r, i) => (
          <Row key={r.credentialId} spec={`UnresolvedRow/${OTHER[i]}`} framed>
            <UnresolvedRow row={r} directoryConfigured now={NOW} />
          </Row>
        ))}
        <P spec="UnresolvedTable/loading">
          <UnresolvedTable rows={[]} total={0} page={1} directories={DIRECTORIES} onPage={fn()} loading />
        </P>

        <div className="flex items-start gap-6">
          <span data-parity="CredentialDrawer/withSessions" className="contents">
            <CredentialDrawer row={DRAWER_WITH_SESSIONS} detail={DRAWER_WITH_SESSIONS_DETAIL} directoryConfigured now={NOW} onClose={fn()} />
          </span>
          <span data-parity="CredentialDrawer/noSessions" className="contents">
            <CredentialDrawer row={DRAWER_NO_SESSIONS} detail={DRAWER_NO_SESSIONS_DETAIL} directoryConfigured now={NOW} onClose={fn()} />
          </span>
        </div>

        <P spec="AttributionNotice/regression">
          <AttributionNotice share={96.0838} previousShare={99.1} unresolvedCredentials={8} range="14d" href="#" />
        </P>
        <P spec="AttributionNotice/steady">
          <AttributionNotice share={99.21} previousShare={99.1} unresolvedCredentials={3} range="14d" href="#" />
        </P>
        <P spec="AttributionNotice/complete">
          <AttributionNotice share={100} previousShare={100} unresolvedCredentials={0} range="14d" href="#" />
        </P>
        <P spec="AttributionNotice/loading">
          <AttributionNotice share={null} previousShare={null} unresolvedCredentials={0} range="14d" href="#" loading />
        </P>
        <P spec="DirectoryNotice/notConfigured">
          <DirectoryNotice providers={["anthropic"]} href="#" />
        </P>
        <P spec="DirectoryNotice/twoProviders">
          <DirectoryNotice providers={["anthropic", "openai"]} href="#" />
        </P>
      </div>
    </ParityTags>
  );
}

const meta = { title: "Canvas/Attribution/AttributionHeadline", parameters: { layout: "fullscreen" }, excludeStories: ["CompAttributionSheet"] } satisfies Meta;
export default meta;

export const Canvas: StoryObj = { render: () => <CompAttributionSheet /> };
