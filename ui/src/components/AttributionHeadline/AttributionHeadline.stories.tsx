import type { Meta, StoryObj } from "@storybook/react";
import { AttributionHeadline } from "./AttributionHeadline";
import {
  COMPLETE,
  EMPTY,
  NO_DIRECTORY,
  PREVIOUS_COMPLETE,
  PREVIOUS_NO_DIRECTORY,
  PREVIOUS_REGRESSION,
  PREVIOUS_STEADY,
  REGRESSION,
  STEADY,
  TREND,
  TREND_COMPLETE,
  TREND_EMPTY,
  TREND_HOURS,
} from "./specimens";

const meta = {
  title: "Components/Attribution/AttributionHeadline",
  component: AttributionHeadline,
  parameters: { layout: "padded" },
  args: { bin: "day", range: "14d" },
  decorators: [(Story) => <div style={{ width: 1344 }}>{Story()}</div>],
} satisfies Meta<typeof AttributionHeadline>;
export default meta;
type Story = StoryObj<typeof meta>;

/** ▼ 3.0 pts against the previous 14 days: the only --danger on the page. */
export const Regression: Story = { args: { counts: REGRESSION, previous: PREVIOUS_REGRESSION, trend: TREND } };
export const Steady: Story = { args: { counts: STEADY, previous: PREVIOUS_STEADY, trend: TREND } };
/** 100%: `✓ every model call has a person`; nothing celebrates. */
export const Complete: Story = { args: { counts: COMPLETE, previous: PREVIOUS_COMPLETE, trend: TREND_COMPLETE } };
/** No model calls in the range. */
export const Empty: Story = { args: { counts: EMPTY, previous: null, trend: TREND_EMPTY } };
export const Loading: Story = { args: { counts: EMPTY, trend: [], loading: true } };
/** API keys named by organization only (Attribution noDirectory): a rise. */
export const NoDirectory: Story = { args: { counts: NO_DIRECTORY, previous: PREVIOUS_NO_DIRECTORY, trend: TREND } };
/** No earlier traffic to compare. */
export const NoPrevious: Story = { args: { counts: REGRESSION, previous: null, trend: TREND } };
/** 24h: the trend by hour. */
export const Hours: Story = { args: { counts: REGRESSION, previous: PREVIOUS_REGRESSION, trend: TREND_HOURS, bin: "hour", range: "24h" } };
/** Narrow: the trend wraps under the bar. */
export const Narrow: Story = { args: { counts: REGRESSION, previous: PREVIOUS_REGRESSION, trend: TREND }, decorators: [(Story) => <div style={{ width: 720 }}>{Story()}</div>] };
