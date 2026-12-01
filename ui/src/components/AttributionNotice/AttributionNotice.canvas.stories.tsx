// Parity specimens for AttributionNotice (CompAttribution.dc.html): the attribution sheet, measured by `make parity`.
import type { Meta, StoryObj } from "@storybook/react";
import { CompAttributionSheet } from "../AttributionHeadline/CompAttribution.canvas.stories";

const meta = { title: "Canvas/Attribution/AttributionNotice", parameters: { layout: "fullscreen" } } satisfies Meta;
export default meta;

export const Canvas: StoryObj = { render: () => <CompAttributionSheet /> };
