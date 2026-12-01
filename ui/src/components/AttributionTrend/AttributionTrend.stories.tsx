import type { Meta, StoryObj } from "@storybook/react";
import { TREND, TREND_CLIPPED, TREND_COMPLETE, TREND_EMPTY, TREND_HOURS } from "../AttributionHeadline/specimens";
import { AttributionTrend } from "./AttributionTrend";

const meta = { title: "Components/Attribution/AttributionTrend", component: AttributionTrend, parameters: { layout: "padded" }, args: { bin: "day" } } satisfies Meta<typeof AttributionTrend>;
export default meta;
type Story = StoryObj<typeof meta>;

/** 14 days; a step up on Nov 25. */
export const Default: Story = { args: { bins: TREND } };
/** Everything named: 1px --ink baselines. */
export const Complete: Story = { args: { bins: TREND_COMPLETE } };
/** No traffic: 1px --line baselines. */
export const Empty: Story = { args: { bins: TREND_EMPTY } };
/** A day over 10%: clipped, with the 2px --danger cap. */
export const Clipped: Story = { args: { bins: TREND_CLIPPED } };
/** 24h: hour bins. */
export const Hours: Story = { args: { bins: TREND_HOURS, bin: "hour" } };
