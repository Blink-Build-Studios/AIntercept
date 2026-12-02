// Parity: the CredentialDrawerHeaderNoSessions specimens on the CompAttribution sheet (handoff §11V.1).
import type { Meta, StoryObj } from "@storybook/react";
import { CompAttributionSheet } from "../AttributionHeadline/CompAttribution.canvas.stories";

export default { title: "Canvas/Attribution/CredentialDrawerHeaderNoSessions", parameters: { layout: "fullscreen" } } satisfies Meta;

export const Canvas: StoryObj = { render: () => <CompAttributionSheet /> };
