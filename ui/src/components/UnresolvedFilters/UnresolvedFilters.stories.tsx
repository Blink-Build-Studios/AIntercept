import type { Meta, StoryObj } from "@storybook/react";
import { fn } from "@storybook/test";
import { BY_REASON, LONG_BY_REASON } from "../AttributionHeadline/specimens";
import { UnresolvedFilters } from "./UnresolvedFilters";

const meta = {
  title: "Components/Attribution/UnresolvedFilters",
  component: UnresolvedFilters,
  parameters: { layout: "padded" },
  args: { byReason: BY_REASON, active: null, q: "", sort: "modelCalls", onReason: fn(), onQuery: fn(), onClearScope: fn() },
  decorators: [(Story) => <div style={{ width: 1344 }}>{Story()}</div>],
} satisfies Meta<typeof UnresolvedFilters>;
export default meta;
type Story = StoryObj<typeof meta>;

/** All, with each reason's count. */
export const Default: Story = {};
/** A reason, a search, and the provider and type from a breakdown link. */
export const Active: Story = { args: { active: "no_lookup", q: "curl", provider: "anthropic", type: "api_key" } };
/** Counts in the thousands; sorted by last seen. */
export const Long: Story = { args: { byReason: LONG_BY_REASON, sort: "lastSeen" } };
