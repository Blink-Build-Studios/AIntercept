// Parity specimens for AttributionBreakdown (CompAttribution.dc.html): the attribution sheet, measured by `make parity`.
import type { Meta, StoryObj } from "@storybook/react";
import { CompAttributionSheet } from "../AttributionHeadline/CompAttribution.canvas.stories";

const meta = { title: "Canvas/Attribution/AttributionBreakdown", parameters: { layout: "fullscreen" } } satisfies Meta;
export default meta;

export const Canvas: StoryObj = { render: () => <CompAttributionSheet /> };
