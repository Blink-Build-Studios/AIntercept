import type { Meta, StoryObj } from "@storybook/react";
import { fn } from "@storybook/test";
import { DRAWER_NO_SESSIONS, DRAWER_NO_SESSIONS_DETAIL, DRAWER_WITH_SESSIONS, DRAWER_WITH_SESSIONS_DETAIL, NOW, ROW_OTHER_NO_CREDENTIAL } from "../AttributionHeadline/specimens";
import { CredentialDrawer } from "./CredentialDrawer";

const meta = {
  title: "Components/Attribution/CredentialDrawer",
  component: CredentialDrawer,
  parameters: { layout: "padded" },
  args: { row: DRAWER_WITH_SESSIONS, detail: DRAWER_WITH_SESSIONS_DETAIL, directoryConfigured: true, now: NOW, onClose: fn() },
} satisfies Meta<typeof CredentialDrawer>;
export default meta;
type Story = StoryObj<typeof meta>;

/** A refused inference-only token with sessions: Work and All requests. */
export const WithSessions: Story = {};
/** An API key's script: no sessions, so All requests alone and why. */
export const NoSessions: Story = { args: { row: DRAWER_NO_SESSIONS, detail: DRAWER_NO_SESSIONS_DETAIL } };
/** The calls with no credential: no hint, no lookups. */
export const NoCredential: Story = { args: { row: ROW_OTHER_NO_CREDENTIAL, detail: { callsByDay: DRAWER_NO_SESSIONS_DETAIL.callsByDay, lookups: [] } } };
/** Open on the list's row while its lookups and days load. */
export const Loading: Story = { args: { detail: undefined } };
/** Its lookups and days failed to load: the inline error, Retry; the row's facts stay. */
export const Error: Story = { args: { detail: undefined, error: { message: "Query failed", queryId: "q_sample", onRetry: fn() } } };
