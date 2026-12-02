// Parity specimens: the canvas's own content for ErrorState/loadFailed (CompStates.dc.html)
// and ErrorState/attribution (CompAttribution.dc.html), measured by `make parity`.
import type { Meta, StoryObj } from "@storybook/react";
import { ErrorState } from "./ErrorState";

export default { title: "Canvas/Chrome/ErrorState", parameters: { layout: "padded" } } satisfies Meta;

// The canvas specimens fill a 616px column (CompAttribution's, 1344px).
export const Canvas: StoryObj = {
  render: () => (
    <div className="flex flex-col items-start">
      <div data-parity="ErrorState/loadFailed" className="inline-grid items-start p-4" style={{ gridTemplateColumns: "616px" }}>
        <ErrorState
          title="Couldn’t load this session"
          body="The query timed out after 30 s. Capture isn’t affected: the proxy keeps recording."
          meta="11:31:02 · upstream timeout · query q_8f…"
          onRetry={() => {}}
          back={{ label: "← Back to person", href: "#person" }}
        />
      </div>
      {/* The attribution page's first load failed (§11V.4: the loadFailed form, back to People). */}
      <div data-parity="ErrorState/attribution" className="inline-grid items-start p-4" style={{ gridTemplateColumns: "1344px" }}>
        <ErrorState
          title="Couldn’t load attribution"
          body="The query timed out after 30 s. Capture isn’t affected: the proxy keeps recording."
          meta="10:58:12 · upstream timeout · query q_4e…"
          onRetry={() => {}}
          back={{ label: "← Back to people", href: "#people" }}
        />
      </div>
    </div>
  ),
};
