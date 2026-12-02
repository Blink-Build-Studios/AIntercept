import { CLIENT_UNKNOWN_REASON, clientLabel, clientUnknown, isNew, providerTypeLabel, reasonLine, type UnresolvedCredential } from "../../lib/attribution";
import { formatCount } from "../../lib/format";
import { formatTime } from "../../lib/time";
import { timeTip } from "../../lib/tips";
import { unknownAttrs, unknownTip } from "../../lib/unknown";
import { Chip } from "../Chip/Chip";
import { ReasonChip } from "../ReasonChip/ReasonChip";
import { Tooltip } from "../Tooltip/Tooltip";
import "./UnresolvedTable.css";

export type UnresolvedRowProps = {
  row: UnresolvedCredential;
  /** Whether the row's provider has its admin directory configured: picks the `no_lookup` line. */
  directoryConfigured: boolean;
  /** Opens the credential drawer (handoff §11V.1): a click, or Enter on the focused row. */
  onOpen?: (row: UnresolvedCredential) => void;
  /** Its drawer is open. */
  selected?: boolean;
  /** ISO; times and NEW are against it (default: now). */
  now?: string;
  "data-force"?: "hover" | "focus";
};

/**
 * One credential without a person (handoff §11U Unresolved rows, §11V), two lines. Line 1: the key hint
 * (600, `NEW` if first seen in the last 24 h), client and version, organization or `—`, model
 * calls, first and last seen, the ReasonChip and `org only` / `no name`, `›`. Line 2: `provider ·
 * type` under the hint, then why there is no name (--ink) and `→ what to do` (--ink-muted). The
 * whole row opens the credential drawer (its links go to the credential's traffic). The calls with no credential
 * show `no credential`, muted, in the hint's place; a client the API can't name is `—`. Only `keyHint` of the
 * credential is ever shown.
 */
export function UnresolvedRow({ row: r, directoryConfigured, onOpen, selected, now, "data-force": force }: UnresolvedRowProps) {
  const at = now ? new Date(now) : new Date();
  const line = reasonLine(r, directoryConfigured, at);
  const scope = providerTypeLabel(r.provider, r.credentialType);
  return (
    <div
      role="row"
      tabIndex={-1}
      data-roving
      aria-selected={selected || undefined}
      data-force={force}
      onClick={() => onOpen?.(r)}
      onKeyDown={(e) => {
        if (e.key === "Enter" && e.target === e.currentTarget) onOpen?.(r);
      }}
      className="dt-row dt-click unresolved-row text-ink"
    >
      <span role="none" className="unresolved-line1 type-data">
        <span role="cell" className="unresolved-hint type-data-strong">
          {r.keyHint ?? <span className="unresolved-no-credential text-ink-muted">no credential</span>}
          {isNew(r.firstSeen, at) && (
            <>
              {" "}
              <Chip>new</Chip>
            </>
          )}
        </span>
        {clientUnknown(r.client) ? (
          <Tooltip content={unknownTip("Client", CLIENT_UNKNOWN_REASON)}>
            <span role="cell" className="unresolved-client unresolved-clip" {...unknownAttrs(CLIENT_UNKNOWN_REASON)}>
              <span className="text-ink-faint">—</span>
            </span>
          </Tooltip>
        ) : (
          <span role="cell" className="unresolved-client unresolved-clip">
            {clientLabel(r.client)}
          </span>
        )}
        {r.org ? (
          <span role="cell" className="unresolved-org unresolved-clip">
            {r.org.name}
          </span>
        ) : (
          <Tooltip content={unknownTip("Organization", "the lookup named none")}>
            <span role="cell" className="unresolved-org unresolved-clip" {...unknownAttrs("the lookup named none")}>
              <span className="text-ink-faint">—</span>
            </span>
          </Tooltip>
        )}
        <span role="cell" className="dt-right">
          {formatCount(r.modelCalls)}
        </span>
        <Tooltip content={timeTip(r.firstSeen)}>
          <span role="cell" className="text-ink-muted">
            {formatTime(r.firstSeen, at)}
          </span>
        </Tooltip>
        <Tooltip content={timeTip(r.lastSeen)}>
          <span role="cell" className="text-ink-muted">
            {formatTime(r.lastSeen, at)}
          </span>
        </Tooltip>
        <span role="cell" className="unresolved-reason">
          <ReasonChip reason={r.reason} />
          <span className="text-ink-muted">{r.attribution === "org_only" ? "org only" : "no name"}</span>
          <span className="flex-1" />
          <span aria-hidden className="text-ink-faint">
            ›
          </span>
        </span>
      </span>
      <span role="none" className="unresolved-line2">
        <Tooltip kind="truncate" content={{ lead: scope }}>
          <span role="cell" className="unresolved-scope text-ink-faint">
            {scope}
          </span>
        </Tooltip>
        <span role="cell" className="unresolved-why text-ink">
          {line.why.map((s, i) =>
            typeof s === "string" ? (
              s
            ) : (
              <code key={i} className="unresolved-code bg-surface-raised">
                {s.code}
              </code>
            ),
          )}
          {line.action && (
            <>
              {" "}
              <span className="text-ink-muted">{`→ ${line.action}`}</span>
            </>
          )}
        </span>
      </span>
    </div>
  );
}
