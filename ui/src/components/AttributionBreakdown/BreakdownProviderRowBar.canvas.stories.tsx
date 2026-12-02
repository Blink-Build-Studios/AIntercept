// Parity: the BreakdownProviderRowBar specimen on the CompAttribution sheet (handoff §11U), measured by `make parity`.
import type { Meta, StoryObj } from "@storybook/react";
import { CompAttributionSheet } from "../AttributionHeadline/CompAttribution.canvas.stories";

export default { title: "Canvas/Attribution/BreakdownProviderRowBar", parameters: { layout: "fullscreen" } } satisfies Meta;

export const Canvas: StoryObj = { render: () => <CompAttributionSheet /> };
