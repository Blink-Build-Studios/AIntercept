import type { Meta, StoryObj } from "@storybook/react";
import { AttributionNotice } from "./AttributionNotice";

const meta = {
  title: "Components/Attribution/AttributionNotice",
  component: AttributionNotice,
  parameters: { layout: "padded" },
  args: { href: "#attribution", range: "14d" },
  decorators: [(Story) => <div style={{ width: 1344 }}>{Story()}</div>],
} satisfies Meta<typeof AttributionNotice>;
export default meta;
type Story = StoryObj<typeof meta>;

/** ▼ 3.0 pts: a --line-strong border, the drop in --danger. */
export const Regression: Story = { args: { share: 96.0838, previousShare: 99.1, unresolvedCredentials: 8 } };
export const Steady: Story = { args: { share: 99.21, previousShare: 99.1, unresolvedCredentials: 3 } };
export const Complete: Story = { args: { share: 100, previousShare: 100, unresolvedCredentials: 0 } };
export const Loading: Story = { args: { share: null, previousShare: null, unresolvedCredentials: 0, loading: true } };
/** Narrow (People at 390px): the line wraps. */
export const Narrow: Story = { args: { share: 96.0838, previousShare: 99.1, unresolvedCredentials: 8 }, decorators: [(Story) => <div style={{ width: 358 }}>{Story()}</div>] };
