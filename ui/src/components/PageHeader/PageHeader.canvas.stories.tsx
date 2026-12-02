// Parity specimens: the canvas's own content for each PageHeader data-spec (CompDensity.dc.html), measured
// against the canvas by `make parity`. A top-level page sets title and subtitle on one baseline; a sub-page
// stacks them (handoff §11V.10).
import type { Meta, StoryObj } from "@storybook/react";
import type { ReactNode } from "react";
import { PageHeader } from "./PageHeader";

const P = ({ spec, children }: { spec: string; children: ReactNode }) => (
  <div data-parity={spec} className="inline-grid items-start" style={{ gridTemplateColumns: "1344px" }}>
    {children}
  </div>
);

export default { title: "Canvas/Chrome/PageHeader", parameters: { layout: "fullscreen" } } satisfies Meta;

export const Canvas: StoryObj = {
  render: () => (
    <div className="flex flex-col items-start gap-3">
      <P spec="PageHeader/peopleWindow">
        <PageHeader title="People" subtitle="active in the last 14 days · Oct 25 – Nov 8 · counts below cover that window only" />
      </P>
      <P spec="PageHeader/unattributed">
        <PageHeader stacked title="Unattributed traffic" subtitle="8 sessions with no account or device identity · Nov 2 – Nov 8 · same layout as a person page; identity stats show —" />
      </P>
    </div>
  ),
};
