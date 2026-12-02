// Parity specimens: the canvas's own content for each EmptyState data-spec
// (CompStates.dc.html; the attribution ones CompAttribution.dc.html), measured by `make parity`.
import type { Meta, StoryObj } from "@storybook/react";
import { allAttributedBody, unresolvedNoMatchTitle } from "../../lib/attribution";
import type { ReactNode } from "react";
import { Button } from "../Button/Button";
import { Chip } from "../Chip/Chip";
import { EmptyState } from "./EmptyState";

// The canvas specimens fill a 696px column (CompAttribution's, 1344px).
const P = ({ spec, width = 696, children }: { spec: string; width?: number; children: ReactNode }) => (
  <div data-parity={spec} className="inline-grid items-start p-4" style={{ gridTemplateColumns: `${width}px` }}>
    {children}
  </div>
);

export default { title: "Canvas/Chrome/EmptyState", parameters: { layout: "padded" } } satisfies Meta;

export const Canvas: StoryObj = {
  render: () => (
    <div className="flex flex-col items-start gap-3">
      <P spec="EmptyState/emptyRange">
        <EmptyState
          chip={<Chip tone="range">range Oct 30 02:00 – 08:00</Chip>}
          title="No Claude Code activity in this range"
          body="No sessions were open and no requests from this person reached the proxy."
          actions={
            <>
              <Button>Clear range</Button>
              <Button>nearest later →</Button>
            </>
          }
        />
      </P>
      <P spec="EmptyState/noFilterMatches">
        <EmptyState compact title="No requests match “status=529”" actions={<Button>Clear filter</Button>} />
      </P>
      <P spec="EmptyState/allAttributed" width={1344}>
        <EmptyState compact title="Every credential has a name" body={allAttributedBody(48_210)} />
      </P>
      <P spec="EmptyState/unresolvedNoMatch" width={1344}>
        <EmptyState compact title={unresolvedNoMatchTitle({ q: "b812", reason: "refused" })} actions={<Button>Clear filters</Button>} />
      </P>
      <P spec="EmptyState/noTrafficAttribution" width={1344}>
        <EmptyState
          compact
          title="No model calls in this range"
          body="Attribution starts with the first model call through the proxy. Try a longer range."
          actions={<Button>Show all time</Button>}
        />
      </P>
    </div>
  ),
};
