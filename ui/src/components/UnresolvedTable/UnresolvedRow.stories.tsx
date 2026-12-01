import type { Meta, StoryObj } from "@storybook/react";
import type { CSSProperties } from "react";
import {
  NOW,
  ROW_INVALID,
  ROW_NO_DIRECTORY,
  ROW_NO_LOOKUP_ORG_ONLY,
  ROW_NO_LOOKUP_SERVICE_KEY,
  ROW_NO_LOOKUP_WORKER,
  ROW_PENDING,
  ROW_REFUSED,
  ROW_UNEXPECTED,
  ROW_UNREACHABLE,
} from "../AttributionHeadline/specimens";
import { columnVars } from "../DataTable/DataTable";
import { UNRESOLVED_COLUMNS, UNRESOLVED_MIN_WIDTH } from "./UnresolvedTable";
import { UnresolvedRow } from "./UnresolvedRow";

const meta = {
  title: "Components/Attribution/UnresolvedRow",
  component: UnresolvedRow,
  parameters: { layout: "padded" },
  decorators: [
    (Story) => (
      <div role="table" aria-label="Credentials without a person" className="dt-grid" style={{ width: 1344, ...columnVars(UNRESOLVED_COLUMNS), "--dt-min-width": `${UNRESOLVED_MIN_WIDTH}px` } as CSSProperties}>
        {Story()}
      </div>
    ),
  ],
  args: { now: NOW, directoryConfigured: true },
} satisfies Meta<typeof UnresolvedRow>;
export default meta;
type Story = StoryObj<typeof meta>;

/** One row per reason, as CompAttribution draws them. */
export const Refused: Story = { args: { row: ROW_REFUSED } };
export const NoLookupWorker: Story = { args: { row: ROW_NO_LOOKUP_WORKER } };
export const NoLookupOrgOnly: Story = { args: { row: ROW_NO_LOOKUP_ORG_ONLY } };
export const Unexpected: Story = { args: { row: ROW_UNEXPECTED } };
export const NoLookupServiceKey: Story = { args: { row: ROW_NO_LOOKUP_SERVICE_KEY } };
export const Unreachable: Story = { args: { row: ROW_UNREACHABLE } };
export const Invalid: Story = { args: { row: ROW_INVALID } };
/** First seen a few minutes ago: NEW. */
export const Pending: Story = { args: { row: ROW_PENDING } };
/** The whole row is the link: --surface-raised under the pointer. */
export const Hover: Story = { args: { row: ROW_REFUSED, "data-force": "hover" } };
/** Keyboard focus: the inset ring. */
export const Focus: Story = { args: { row: ROW_REFUSED, "data-force": "focus" } };
/** An Anthropic API key while the admin directory isn't configured. */
export const NoDirectory: Story = { args: { row: ROW_NO_DIRECTORY, directoryConfigured: false } };
/** A credential with no session to show: a row, not a link (handoff §11U; its target is a Design question). */
export const NoLink: Story = { args: { row: ROW_PENDING, href: null } };
