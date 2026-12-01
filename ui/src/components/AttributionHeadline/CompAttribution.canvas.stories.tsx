// Parity specimens: CompAttribution.dc.html (handoff §11U) with the sheet's own content, measured
// by `make parity`. Every Canvas/Attribution/* story renders this sheet; specimens nested inside
// another (a headline's bar and trend, a table's rows and chips) are tagged where they render.
// The EmptyState, ErrorState and Pagination specimens are on those components' own canvas stories.
import type { Meta, StoryObj } from "@storybook/react";
import { fn } from "@storybook/test";
import type { CSSProperties, ReactNode } from "react";
import { ParityTags, type ParityTarget } from "../../test/ParityTag";
import { AttributionBreakdown } from "../AttributionBreakdown/AttributionBreakdown";
import { AttributionNotice } from "../AttributionNotice/AttributionNotice";
import { columnVars } from "../DataTable/DataTable";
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
  EMPTY,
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
/** A row alone, on the unresolved table's columns, with its hairline. */
const Row = ({ spec, children }: { spec: string; children: ReactNode }) => (
  <div style={{ width: WIDTH, ...columnVars(UNRESOLVED_COLUMNS), "--dt-min-width": `${UNRESOLVED_MIN_WIDTH}px` } as CSSProperties}>
    <div role="table" aria-label="Credentials without a person" data-parity={spec} className="dt-grid">
      {children}
    </div>
  </div>
);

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
          <UnresolvedFilters byReason={BY_REASON} active={null} q="" sort="modelCalls" onReason={fn()} onQuery={fn()} />
        </P>
        <P spec="UnresolvedTable/default">
          <UnresolvedTable rows={ROWS} total={ROWS.length} page={1} sort="modelCalls" directories={DIRECTORIES} onPage={fn()} now={NOW} />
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
        <P spec="UnresolvedTable/loading">
          <UnresolvedTable rows={[]} total={0} page={1} sort="modelCalls" directories={DIRECTORIES} onPage={fn()} loading />
        </P>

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
