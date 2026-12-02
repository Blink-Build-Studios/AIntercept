import type { Meta, StoryObj } from "@storybook/react";
import { fn } from "@storybook/test";
import { BY_REASON, LONG_BY_REASON, TYPE_OPTIONS } from "../AttributionHeadline/specimens";
import { UnresolvedFilters } from "./UnresolvedFilters";

const meta = {
  title: "Components/Attribution/UnresolvedFilters",
  component: UnresolvedFilters,
  parameters: { layout: "padded" },
  args: { byReason: BY_REASON, active: null, q: "", types: TYPE_OPTIONS, onReason: fn(), onQuery: fn(), onScope: fn(), onClearScope: fn() },
  decorators: [(Story) => <div style={{ width: 1344 }}>{Story()}</div>],
} satisfies Meta<typeof UnresolvedFilters>;
export default meta;
type Story = StoryObj<typeof meta>;

/** All, with each reason's count. */
export const Default: Story = {};
/** A reason, a search, and the provider and type from a breakdown link. */
export const Active: Story = { args: { active: "no_lookup", q: "curl", provider: "anthropic", type: "api_key" } };
/** The Type menu's provider and type set (§11V.7, UnresolvedFilters/typeSet): its chip removes it. */
export const TypeSet: Story = {
  args: { byReason: { ...BY_REASON, refused: 0, no_lookup: 1, unexpected: 0, unreachable: 0, invalid: 0, pending: 0 }, provider: "anthropic", type: "api_key" },
};
/** The Type menu open: each provider · type with its credentials without a person, `Other or unknown` too. */
export const TypeMenuOpen: Story = { args: { menuOpen: true } };
/** Counts in the thousands. */
export const Long: Story = { args: { byReason: LONG_BY_REASON } };
