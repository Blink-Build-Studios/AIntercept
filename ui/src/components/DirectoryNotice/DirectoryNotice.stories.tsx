import type { Meta, StoryObj } from "@storybook/react";
import { DirectoryNotice } from "./DirectoryNotice";

const meta = {
  title: "Components/Attribution/DirectoryNotice",
  component: DirectoryNotice,
  parameters: { layout: "padded" },
  args: { href: "#docs-admin-key" },
  decorators: [(Story) => <div style={{ width: 1344 }}>{Story()}</div>],
} satisfies Meta<typeof DirectoryNotice>;
export default meta;
type Story = StoryObj<typeof meta>;

/** One provider's API keys named by organization only. */
export const NotConfigured: Story = { args: { providers: ["anthropic"] } };
export const TwoProviders: Story = { args: { providers: ["anthropic", "openai"] } };
