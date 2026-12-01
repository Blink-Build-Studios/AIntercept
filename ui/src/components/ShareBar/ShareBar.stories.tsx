import type { Meta, StoryObj } from "@storybook/react";
import { REGRESSION, TYPE_GAP_SMALL } from "../AttributionHeadline/specimens";
import { ShareBar } from "./ShareBar";

const meta = {
  title: "Components/Attribution/ShareBar",
  component: ShareBar,
  parameters: { layout: "padded" },
  decorators: [(Story) => <div style={{ width: 560 }}>{Story()}</div>],
} satisfies Meta<typeof ShareBar>;
export default meta;
type Story = StoryObj<typeof meta>;

/** The headline's bar: 12px, the container's width. */
export const Default: Story = { args: { person: REGRESSION.person, orgOnly: REGRESSION.orgOnly, unattributed: REGRESSION.unattributed } };
/** Everything to a person: all ink. */
export const Complete: Story = { args: { person: 48_210, orgOnly: 0, unattributed: 0 } };
/** Inside a breakdown row: 180 × 8; the 24 unattributed calls still show (at least 2px). */
export const Row: Story = { args: { ...{ person: TYPE_GAP_SMALL.counts.person, orgOnly: 0, unattributed: TYPE_GAP_SMALL.counts.unattributed }, width: 180, height: 8 } };
/** No traffic: an empty track. */
export const NoTraffic: Story = { args: { person: 0, orgOnly: 0, unattributed: 0 } };
