import { directoryNoticeCopy, type AttributionProvider } from "../../lib/attribution";
import "./DirectoryNotice.css";

export type DirectoryNoticeProps = {
  /** Providers with API-key traffic whose admin directory isn't configured (`directories[].configured = false`). */
  providers: AttributionProvider[];
  /** How to add an admin key: the setup docs (§11U open question 1: no settings page yet). */
  href: string;
};

/**
 * Above the attribution headline while a provider's API keys can be named by organization only
 * (handoff §11U): a neutral notice naming the providers, with a link to the setup docs. Not
 * dismissible: it goes when the directory is configured.
 */
export function DirectoryNotice({ providers, href }: DirectoryNoticeProps) {
  if (!providers.length) return null;
  const { title, body } = directoryNoticeCopy(providers);
  return (
    <div role="note" className="directory-notice border border-line-strong bg-bg">
      <span className="type-data-strong text-ink">{title}</span>{" "}
      <span className="type-body text-ink-muted">{body}</span>{" "}
      <span className="flex-1" />
      <a href={href} className="link type-data">
        how to add an admin key ›
      </a>
    </div>
  );
}
