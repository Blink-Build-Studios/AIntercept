import type { Meta, StoryObj } from "@storybook/react";
import { BREAKDOWN, BREAKDOWN_COMPLETE } from "../AttributionHeadline/specimens";
import { AttributionBreakdown } from "./AttributionBreakdown";

const meta = {
  title: "Components/Attribution/AttributionBreakdown",
  component: AttributionBreakdown,
  parameters: { layout: "padded" },
  args: { hrefFor: (provider, type) => `#unresolved?provider=${provider}${type ? `&type=${type}` : ""}` },
  decorators: [(Story) => <div style={{ width: 1344 }}>{Story()}</div>],
} satisfies Meta<typeof AttributionBreakdown>;
export default meta;
type Story = StoryObj<typeof meta>;

/** Anthropic and OpenAI with their gaps; Google with no traffic. */
export const Default: Story = { args: { providers: BREAKDOWN } };
/** Every type `✓ all named`. */
export const Complete: Story = { args: { providers: BREAKDOWN_COMPLETE } };
export const Loading: Story = { args: { providers: [], loading: true } };
/** Narrower than its 1,100px: the table scrolls sideways. */
export const Narrow: Story = { args: { providers: BREAKDOWN }, decorators: [(Story) => <div style={{ width: 720 }}>{Story()}</div>] };
