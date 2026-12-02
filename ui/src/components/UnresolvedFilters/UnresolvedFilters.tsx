import { useId, useRef, useState, type KeyboardEvent } from "react";
import {
  CREDENTIAL_TYPE_NAME,
  PROVIDER_NAME,
  REASON_FILTER_ORDER,
  REASON_LABEL,
  providerTypeLabel,
  type AttributionProvider,
  type CredentialType,
  type Reason,
} from "../../lib/attribution";
import { formatCount } from "../../lib/format";
import { Button } from "../Button/Button";
import { FilterChip } from "../FilterChip/FilterChip";
import { TextInput } from "../TextInput/TextInput";
import "./UnresolvedFilters.css";

/** One entry of the Type menu: a provider's credential type and its credentials without a person. */
export type TypeOption = { provider: AttributionProvider; type: CredentialType; count: number };

export type UnresolvedFiltersProps = {
  /** Credentials per reason, over the other filters (`unresolved.byReason`): the chips' counts. */
  byReason: Record<Reason, number>;
  /** The reason filter; null is All. */
  active: Reason | null;
  /** Search on key hint and client. */
  q: string;
  /** The provider and type filter (the Type menu, or a breakdown link), shown as a removable chip. */
  provider?: AttributionProvider | null;
  type?: CredentialType | null;
  /** The Type menu's entries, in the breakdown's order (`Other or unknown` included). */
  types?: TypeOption[];
  onReason: (reason: Reason | null) => void;
  onQuery: (q: string) => void;
  /** Sets the provider and type filter (the Type menu). */
  onScope?: (provider: AttributionProvider, type: CredentialType) => void;
  /** Clears the provider and type filter. */
  onClearScope?: () => void;
  /** Opens the Type menu, for stories. */
  menuOpen?: boolean;
};

const sentence = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

/**
 * The unresolved list's filters (handoff §11U, §11V.7; CompAttribution UnresolvedFilters): search on key hint and
 * client; the Type menu (a listbox of provider · type with counts) and the removable chip it, or a breakdown link,
 * sets; the reason, one at a time, with counts (All first, the ink fill when on; a reason with no credentials
 * isn't offered unless it's the one set, as AttributionFiltered draws it); the list's fixed order, said on
 * the right (no sort control). All live in the URL.
 */
export function UnresolvedFilters({
  byReason,
  active,
  q,
  provider,
  type,
  types = [],
  onReason,
  onQuery,
  onScope,
  onClearScope,
  menuOpen = false,
}: UnresolvedFiltersProps) {
  const all = REASON_FILTER_ORDER.reduce((n, r) => n + byReason[r], 0);
  const scope = provider ? (type ? providerTypeLabel(provider, type) : PROVIDER_NAME[provider]) : null;
  const option = (key: string, label: string, n: number, on: boolean, pick: () => void) => (
    <Button key={key} pressed={on} className="reason-filter" onClick={pick}>
      {label} <span className="reason-filter-count">{formatCount(n)}</span>
    </Button>
  );
  return (
    <div className="unresolved-filters">
      <span className="unresolved-search">
        <TextInput id="unresolved-q" label="Search credentials" hideLabel placeholder="key hint or client…" value={q} onChange={onQuery} />
      </span>
      <TypeMenu label={scope ?? "all"} types={types} provider={provider ?? null} type={type ?? null} onScope={onScope} onClear={onClearScope} open={menuOpen} />
      {scope && <FilterChip tone="neutral" caps={false} label={scope} onRemove={onClearScope} removeLabel={`Remove filter: ${scope}`} />}
      <span id="unresolved-reason-label" className="unresolved-reason-label type-key text-ink-faint">
        Reason
      </span>
      <span role="group" aria-labelledby="unresolved-reason-label" className="unresolved-reasons">
        {option("all", "All", all, active === null, () => onReason(null))}
        {REASON_FILTER_ORDER.filter((r) => byReason[r] > 0 || active === r).map((r) =>
          option(r, sentence(REASON_LABEL[r]), byReason[r], active === r, () => onReason(active === r ? null : r)),
        )}
      </span>
      <span className="flex-1" />
      <span className="type-data text-ink-muted">most model calls first</span>
    </div>
  );
}

/**
 * `Type: all ▾` (§11V.7): a button that opens a listbox of the provider · type entries with their counts. Arrow
 * keys move, Enter or a click picks, Esc or leaving it closes it and gives focus back to the button.
 */
function TypeMenu({
  label,
  types,
  provider,
  type,
  onScope,
  onClear,
  open: forced,
}: {
  label: string;
  types: TypeOption[];
  provider: AttributionProvider | null;
  type: CredentialType | null;
  onScope?: (provider: AttributionProvider, type: CredentialType) => void;
  onClear?: () => void;
  open: boolean;
}) {
  const [open, setOpen] = useState(forced);
  const entries: ({ all: true } | ({ all: false } & TypeOption))[] = [{ all: true }, ...types.map((t) => ({ all: false as const, ...t }))];
  const selected = Math.max(
    0,
    entries.findIndex((e) => (e.all ? provider === null : e.provider === provider && e.type === type)),
  );
  const [focus, setFocus] = useState(selected);
  const id = useId();
  const button = useRef<HTMLButtonElement>(null);
  const close = () => {
    setOpen(false);
    button.current?.focus();
  };
  const pick = (i: number) => {
    const e = entries[i];
    if (!e) return;
    if (e.all) onClear?.();
    else onScope?.(e.provider, e.type);
    close();
  };
  const onKey = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key === "ArrowDown") setFocus((f) => Math.min(entries.length - 1, f + 1));
    else if (e.key === "ArrowUp") setFocus((f) => Math.max(0, f - 1));
    else if (e.key === "Home") setFocus(0);
    else if (e.key === "End") setFocus(entries.length - 1);
    else if (e.key === "Enter" || e.key === " ") pick(focus);
    else if (e.key === "Escape") close();
    else return;
    e.preventDefault();
  };
  return (
    <span className="type-menu">
      <button
        ref={button}
        type="button"
        className="btn type-label rounded-sm type-menu-button"
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={open ? `${id}-list` : undefined}
        onClick={() => {
          setFocus(selected);
          setOpen((o) => !o);
        }}
      >
        {`Type: ${label} ▾`}
      </button>
      {open && (
        <div
          id={`${id}-list`}
          role="listbox"
          aria-label="Credential type"
          aria-activedescendant={`${id}-${focus}`}
          tabIndex={-1}
          className="type-menu-list bg-surface border border-line-strong type-data"
          onKeyDown={onKey}
          onBlur={(e) => {
            if (!e.currentTarget.contains(e.relatedTarget)) setOpen(false);
          }}
          ref={(el) => {
            if (el && !forced) el.focus();
          }}
        >
          {entries.map((e, i) => (
            // eslint-disable-next-line jsx-a11y/click-events-have-key-events -- the listbox's keys pick (onKey)
            <div
              key={e.all ? "all" : `${e.provider}-${e.type}`}
              id={`${id}-${i}`}
              role="option"
              tabIndex={-1}
              aria-selected={i === selected}
              data-active={i === focus || undefined}
              className="type-menu-option"
              onClick={() => pick(i)}
              onMouseEnter={() => setFocus(i)}
            >
              <span>{e.all ? "All types" : `${PROVIDER_NAME[e.provider]} · ${CREDENTIAL_TYPE_NAME[e.type]}`}</span>
              {!e.all && <span className="text-ink-faint">{formatCount(e.count)}</span>}
            </div>
          ))}
        </div>
      )}
    </span>
  );
}
