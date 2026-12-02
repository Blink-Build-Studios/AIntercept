import type { Meta, StoryObj } from "@storybook/react";
import type { CSSProperties, ReactNode } from "react";
import { CREDENTIAL_TYPE_NAME } from "../../lib/attribution";
import { TYPE_COMPLETE, TYPE_GAP, TYPE_GAP_SMALL, TYPE_ORG_ONLY, TYPE_ORG_ONLY_ALL, TYPE_OTHER, type BreakdownType } from "../AttributionHeadline/specimens";
import { columnVars } from "../DataTable/DataTable";
import { BREAKDOWN_COLUMNS, BREAKDOWN_MIN_WIDTH, BreakdownRow } from "./BreakdownRow";

/** A row inside its table's columns. */
const InTable = ({ children }: { children: ReactNode }) => (
  <div role="table" aria-label="Model calls by provider and credential type" className="dt border border-line bg-surface" style={{ width: 1344, ...columnVars(BREAKDOWN_COLUMNS), "--dt-min-width": `${BREAKDOWN_MIN_WIDTH}px` } as CSSProperties}>
    <div className="dt-grid">{children}</div>
  </div>
);

const meta = {
  title: "Components/Attribution/BreakdownRow",
  component: BreakdownRow,
  parameters: { layout: "padded" },
  decorators: [(Story) => <InTable>{Story()}</InTable>],
} satisfies Meta<typeof BreakdownRow>;
export default meta;
type Story = StoryObj<typeof meta>;

const of = (t: BreakdownType) => ({ label: CREDENTIAL_TYPE_NAME[t.type], counts: t.counts, unresolvedCredentials: t.unresolvedCredentials, href: "#unresolved" });

/** All unattributed: inference-only tokens. */
export const Gap: Story = { args: of(TYPE_GAP) };
/** A sliver unattributed: `<0.1%`, still at least 2px in the bar. */
export const GapSmall: Story = { args: of(TYPE_GAP_SMALL) };
/** Part org only: API keys without a person in the directory. */
export const OrgOnly: Story = { args: of(TYPE_ORG_ONLY) };
/** All org only: cloud-session workers. */
export const OrgOnlyAll: Story = { args: of(TYPE_ORG_ONLY_ALL) };
/** `✓ all named`. */
export const Complete: Story = { args: of(TYPE_COMPLETE) };
/** Org-only calls with no credential of this type listed: `—`, with its reason. */
export const Covered: Story = { args: { ...of(TYPE_ORG_ONLY), unresolvedCredentials: 0 } };
/** `Other or unknown` (§11V.9): the calls with no credential and the credentials no lookup knows, last in its provider. */
export const Other: Story = { args: of(TYPE_OTHER) };
