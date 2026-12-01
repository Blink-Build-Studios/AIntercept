import "../Chip/Chip.css";
import "./ChannelSwatch.css";

/**
 * Every product's request channels (Codex adds metrics, usage & account, catalog: handoff §11L.6), each on a Wire
 * channel colour. The channels are the endpoint catalog's (aintercept/internal/events/endpoints.json); `unknown` is
 * a request it doesn't name. `other` is the shared bucket of a person's All agents requests (§11M 3.3): whatever
 * isn't model, analytics or account & usage, on --line-strong.
 */
export type Channel =
  | "model"
  | "analytics"
  | "flags"
  | "count"
  | "account"
  | "skills"
  | "metrics"
  | "usage"
  | "catalog"
  | "search"
  | "session_events"
  | "session"
  | "content"
  | "browser"
  | "config"
  | "admin"
  | "auth"
  | "infra"
  | "unknown"
  | "other";

/** A channel's fill (swatches, timeline bars). */
export const CHANNEL_FILL: Record<Channel, string> = {
  model: "bg-ch-model",
  analytics: "bg-ch-analytics",
  flags: "bg-ch-flags",
  count: "bg-ch-count",
  account: "bg-ch-account",
  skills: "bg-ch-skills",
  metrics: "bg-ch-count",
  usage: "bg-ch-account",
  catalog: "bg-ch-flags",
  search: "bg-ch-skills",
  session_events: "bg-ch-model",
  session: "bg-ch-skills",
  content: "bg-ch-skills",
  browser: "bg-ch-flags",
  config: "bg-ch-flags",
  admin: "bg-ch-account",
  auth: "bg-ch-account",
  infra: "bg-line-strong",
  unknown: "bg-line-strong",
  other: "bg-line-strong",
};

/** Text in a channel's color (titles, kind labels). */
export const CHANNEL_TEXT: Record<Channel, string> = {
  model: "text-ch-model",
  analytics: "text-ch-analytics",
  flags: "text-ch-flags",
  count: "text-ch-count",
  account: "text-ch-account",
  skills: "text-ch-skills",
  metrics: "text-ch-count",
  usage: "text-ch-account",
  catalog: "text-ch-flags",
  search: "text-ch-skills",
  session_events: "text-ch-model",
  session: "text-ch-skills",
  content: "text-ch-skills",
  browser: "text-ch-flags",
  config: "text-ch-flags",
  admin: "text-ch-account",
  auth: "text-ch-account",
  infra: "text-ink-faint",
  unknown: "text-ink-faint",
  other: "text-ink-faint",
};

/** Each channel's chip label. */
export const CHANNEL_LABEL: Record<Channel, string> = {
  model: "model",
  analytics: "analytics",
  flags: "flags",
  count: "count",
  account: "account",
  skills: "skills",
  metrics: "metrics",
  usage: "usage",
  catalog: "catalog",
  search: "search",
  session_events: "session events",
  session: "sessions",
  content: "content",
  browser: "browser",
  config: "config",
  admin: "admin",
  auth: "auth",
  infra: "infra",
  unknown: "unknown",
  other: "other",
};

export type ChannelSwatchProps = { channel: Channel; size?: "regular" | "small"; label?: string };

/**
 * An 8px square naming the channel something came from (handoff §6.2). Always
 * next to a label: pass `label` to render the pair (mono data, 6px gap), or
 * place the bare square beside one.
 */
export function ChannelSwatch({ channel, size = "regular", label }: ChannelSwatchProps) {
  const square = (
    <span
      aria-hidden
      className={`inline-block flex-none rounded-sm ${CHANNEL_FILL[channel]} ${size === "small" ? "chip-dot" : "size-2"}`}
    />
  );
  if (label === undefined) return square;
  return (
    <span className="channel-swatch-label type-data text-ink">
      {square}
      {label}
    </span>
  );
}
