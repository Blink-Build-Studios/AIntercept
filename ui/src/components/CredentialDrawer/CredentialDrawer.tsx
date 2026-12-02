import { useLayoutEffect, useRef, type KeyboardEvent, type ReactNode } from "react";
import type { Schemas } from "../../api/types";
import { CLIENT_UNKNOWN_REASON, clientLabel, clientUnknown, credentialHref, lookupLine, providerTypeLabel, reasonLine, type UnresolvedCredential } from "../../lib/attribution";
import { trapTab } from "../../lib/focusTrap";
import { formatCount } from "../../lib/format";
import { formatDay, formatTime } from "../../lib/time";
import { unknownAttrs, unknownTip } from "../../lib/unknown";
import { Button } from "../Button/Button";
import { InlineError } from "../InlineError/InlineError";
import { ReasonChip } from "../ReasonChip/ReasonChip";
import { SkeletonBar } from "../Skeleton/Skeleton";
import { Tooltip } from "../Tooltip/Tooltip";
import "./CredentialDrawer.css";

export type CredentialDrawerProps = {
  /** The list's row: the drawer opens on it at once (header, reason, credential, traffic). */
  row: UnresolvedCredential;
  /** Endpoint #20's calls by day and lookups; undefined while loading. */
  detail?: Pick<Schemas["CredentialDetail"], "callsByDay" | "lookups">;
  /** The detail failed to load: its message and query id, Retry. */
  error?: { message: string; queryId?: string; onRetry: () => void };
  /** The row's provider has its admin directory configured: picks the `no_lookup` line. */
  directoryConfigured: boolean;
  /** ISO; times are against it. */
  now: string;
  onClose: () => void;
  /** A dialog over the page: focus moves in, Tab stays in, Esc closes, focus goes back to the row. Off for a specimen. */
  modal?: boolean;
};

const NO_SESSIONS = "No sessions: this credential’s calls (chat, the desktop app’s poller, or scripts) don’t open one. Its requests are all in All requests.";
const BAR_PX = 40;

/** A key/value row (CompAttribution CredentialDrawer): a 120px key, the value beside it. */
function Row({ k, children }: { k: string; children: ReactNode }) {
  return (
    <div className="credential-row type-data">
      <span className="credential-row-k type-key text-ink-faint">{k}</span>
      <span className="credential-row-v">{children}</span>
    </div>
  );
}

/** `Nov 25 09:14 → 10:52`: the second time without its day when it's the same day. */
function seen(first: string, last: string, now: Date): string {
  return `${formatTime(first, now)} → ${formatTime(last, now)}`;
}

/** The calls by day: muted bars on a baseline, the first, middle (`Nov 24` of 14) and last days below (§11V.1). */
function CallsByDay({ days }: { days: Schemas["CredentialDay"][] }) {
  const max = Math.max(1, ...days.map((d) => d.calls));
  const total = days.reduce((n, d) => n + d.calls, 0);
  const label = `${formatCount(total)} ${total === 1 ? "call" : "calls"} over ${formatCount(days.length)} ${days.length === 1 ? "day" : "days"}`;
  const marks = days.length ? [days[0], days[Math.floor(days.length / 2)], days[days.length - 1]] : [];
  return (
    <>
      <div className="credential-bars" role="img" aria-label={label}>
        {days.map((d) => (
          <div key={d.t} className="credential-bar">
            <div className="credential-bar-fill" style={{ height: Math.round((d.calls / max) * BAR_PX) }} />
            <div className="credential-bar-base" />
          </div>
        ))}
      </div>
      <div className="credential-axis text-ink-faint">
        {marks.map((d, i) => (
          <span key={i}>{d ? formatDay(d.t) : ""}</span>
        ))}
      </div>
    </>
  );
}

/**
 * The credential drawer (handoff §11V.1, CompAttribution CredentialDrawer): every unresolved row opens it. The
 * header (hint, ReasonChip, `org only · <org>` or `no name`, close), why there is no name and what to do, the
 * credential, client, organization, when it was seen, its traffic and latest lookups, its calls by day, and its
 * links: `Work · N sessions ›` with sessions, `All requests · N ›` always. With no sessions it says why.
 */
export function CredentialDrawer({ row: r, detail, error, directoryConfigured, now, onClose, modal = false }: CredentialDrawerProps) {
  const at = new Date(now);
  const line = reasonLine(r, directoryConfigured, at);
  const opener = useRef<Element | null>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  useLayoutEffect(() => {
    if (!modal) return;
    opener.current = document.activeElement;
    heading.current?.focus();
    return () => (opener.current instanceof HTMLElement ? opener.current.focus() : undefined);
  }, [modal]);
  const onKey = (e: KeyboardEvent<HTMLElement>) => {
    if (!modal) return;
    if (e.key === "Escape") return onClose();
    trapTab(e);
  };
  const name = r.keyHint ?? "no credential";
  return (
    // eslint-disable-next-line jsx-a11y/no-noninteractive-element-interactions -- the dialog's own keys (Esc, Tab)
    <section role="dialog" aria-modal={modal || undefined} aria-label={`Credential ${name}`} className="credential-drawer bg-surface" onKeyDown={onKey}>
      <div className="credential-header bg-surface-raised">
        <h2 ref={heading} tabIndex={-1} className={`type-data-strong ${r.keyHint ? "text-ink" : "credential-no-hint text-ink-muted"}`}>
          {name}
        </h2>
        <ReasonChip reason={r.reason} />
        <span className="type-data text-ink-muted">{r.attribution === "org_only" ? `org only${r.org ? ` · ${r.org.name}` : ""}` : "no name"}</span>
        <span className="flex-1" />
        <Button variant="icon" aria-label="Close" onClick={onClose}>
          ×
        </Button>
      </div>
      <div className="credential-why">
        <span className="type-key text-ink-faint">Why there is no name</span>
        <span className="type-body text-ink">
          {line.why.map((s, i) =>
            typeof s === "string" ? (
              s
            ) : (
              <code key={i} className="unresolved-code bg-surface-raised">
                {s.code}
              </code>
            ),
          )}
        </span>
        {line.action && <span className="type-body text-ink-muted">{`→ ${line.action}`}</span>}
      </div>
      <Row k="Credential">{`${providerTypeLabel(r.provider, r.credentialType)} · ${r.host}`}</Row>
      <Row k="Client">
        {clientUnknown(r.client) ? (
          <Tooltip content={unknownTip("Client", CLIENT_UNKNOWN_REASON)}>
            <span className="text-ink-faint" {...unknownAttrs(CLIENT_UNKNOWN_REASON)}>
              —
            </span>
          </Tooltip>
        ) : (
          clientLabel(r.client)
        )}
      </Row>
      <Row k="Organization">{r.org ? r.org.name : <span className="text-ink-faint">—</span>}</Row>
      <Row k="Seen">{seen(r.firstSeen, r.lastSeen, at)}</Row>
      <Row k="Traffic">{`${formatCount(r.calls)} ${r.calls === 1 ? "call" : "calls"} · ${formatCount(r.modelCalls)} model ${r.modelCalls === 1 ? "call" : "calls"} · ${formatCount(r.sessions)} ${r.sessions === 1 ? "session" : "sessions"}`}</Row>
      {detail ? (
        detail.lookups.length > 0 && (
          <Row k="Lookups">
            {detail.lookups.map((l) => (
              <div key={`${l.at}-${l.outcome}`} className="credential-lookup">
                <span className="credential-lookup-at text-ink-muted">{formatTime(l.at, at)}</span>
                <span>{lookupLine(l, r.credentialType)}</span>
              </div>
            ))}
          </Row>
        )
      ) : (
        <Row k="Lookups">{error ? <span className="text-ink-faint">—</span> : <SkeletonBar width={200} faint />}</Row>
      )}
      <div className="credential-days">
        <div className="type-key text-ink-faint credential-days-k">Calls by day</div>
        {error ? (
          <InlineError message={error.message} queryId={error.queryId} onRetry={error.onRetry} />
        ) : detail ? (
          <CallsByDay days={detail.callsByDay} />
        ) : (
          <div className="credential-bars" aria-hidden>
            <SkeletonBar width={520} height={41} faint />
          </div>
        )}
      </div>
      <div className="credential-links">
        <div className="credential-link-row">
          {r.sessions > 0 && <Button href={credentialHref(r.credentialId, "work")}>{`Work · ${formatCount(r.sessions)} ${r.sessions === 1 ? "session" : "sessions"} ›`}</Button>}
          <Button href={credentialHref(r.credentialId, "requests")}>{`All requests · ${formatCount(r.calls)} ›`}</Button>
        </div>
        {r.sessions === 0 && <p className="text-ink-muted credential-no-sessions">{NO_SESSIONS}</p>}
      </div>
    </section>
  );
}
