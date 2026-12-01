import type { Meta, StoryObj } from "@storybook/react";
import type { CSSProperties, ReactNode } from "react";
import { BREAKDOWN, BREAKDOWN_COMPLETE } from "../AttributionHeadline/specimens";
import { columnVars } from "../DataTable/DataTable";
import { BreakdownProviderRow } from "./BreakdownProviderRow";
import { BREAKDOWN_COLUMNS, BREAKDOWN_MIN_WIDTH } from "./BreakdownRow";

/** A row inside its table's columns. */
const InTable = ({ children }: { children: ReactNode }) => (
  <div role="table" aria-label="Model calls by provider and credential type" className="dt border border-line bg-surface" style={{ width: 1344, ...columnVars(BREAKDOWN_COLUMNS), "--dt-min-width": `${BREAKDOWN_MIN_WIDTH}px` } as CSSProperties}>
    <div className="dt-grid">{children}</div>
  </div>
);

const meta = {
  title: "Components/Attribution/BreakdownProviderRow",
  component: BreakdownProviderRow,
  parameters: { layout: "padded" },
  decorators: [(Story) => <InTable>{Story()}</InTable>],
} satisfies Meta<typeof BreakdownProviderRow>;
export default meta;
type Story = StoryObj<typeof meta>;

const [anthropic, openai] = BREAKDOWN;
const unresolved = (p: (typeof BREAKDOWN)[number] | undefined) => p?.types.reduce((n, t) => n + t.unresolvedCredentials, 0) ?? 0;

/** A provider's totals on --surface-raised, at 600. */
export const Default: Story = { args: { label: "Anthropic", counts: anthropic?.counts ?? BREAKDOWN_COMPLETE[0]!.counts, unresolvedCredentials: unresolved(anthropic), href: "#unresolved" } };
export const Openai: Story = { args: { label: "OpenAI", counts: openai?.counts ?? BREAKDOWN_COMPLETE[1]!.counts, unresolvedCredentials: unresolved(openai), href: "#unresolved" } };
export const Complete: Story = { args: { label: "Anthropic", counts: BREAKDOWN_COMPLETE[0]!.counts, unresolvedCredentials: 0 } };
/** No traffic: one muted line. */
export const NoTraffic: Story = { args: { label: "Google", counts: { modelCalls: 0, person: 0, orgOnly: 0, unattributed: 0 }, unresolvedCredentials: 0 } };
