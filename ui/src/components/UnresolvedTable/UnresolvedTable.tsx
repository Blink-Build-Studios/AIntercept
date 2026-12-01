import type { ReactNode } from "react";
import { SORT_LABEL, type Directory, type UnresolvedCredential, type UnresolvedSort } from "../../lib/attribution";
import { DataTable, type Column } from "../DataTable/DataTable";
import { Pagination } from "../Pagination/Pagination";
import { SkeletonBar } from "../Skeleton/Skeleton";
import { UnresolvedRow } from "./UnresolvedRow";
import "./UnresolvedTable.css";

// CompAttribution's columns (handoff §11U). Line 1 of each row sits on them; line 2 spans the row.
export const UNRESOLVED_MIN_WIDTH = 1240;
export const UNRESOLVED_COLUMNS: Column[] = [
  { id: "credential", header: "Credential", width: 200 },
  { id: "client", header: "Client", width: 190 },
  { id: "org", header: "Organization", width: 150 },
  { id: "calls", header: "Model calls", width: 100, align: "right" },
  { id: "first", header: "First seen", width: 110 },
  { id: "last", header: "Last seen", width: 110 },
  { id: "why", header: "Why there is no name", width: "flex" },
];
export const UNRESOLVED_PAGE_SIZE = 20;

export type UnresolvedTableProps = {
  /** This page's rows, in the order the API sorted them (polling never reorders a page). */
  rows: UnresolvedCredential[];
  /** Rows matching the filters, over every page. */
  total: number;
  page: number;
  pageSize?: number;
  sort: UnresolvedSort;
  /** Each provider's admin directory: picks the `no_lookup` lines. */
  directories: Directory[];
  onPage: (page: number) => void;
  /** First load: skeleton rows. */
  loading?: boolean;
  /** A page is loading (Pagination's own pending state). */
  pageLoading?: boolean;
  /** Shown in the table's place with no rows (CompAttribution): EmptyState allAttributed or unresolvedNoMatch. */
  empty?: ReactNode;
  /** ISO; rows' times and NEW are against it. */
  now?: string;
  /** A row's link (default: its credential's traffic, `credentialHref`); null for none. */
  hrefFor?: (row: UnresolvedCredential) => string | null;
};

const NOUN = "credentials without a person";

/**
 * "Credentials without a person" (handoff §11U): UnresolvedRows on the table's columns, 20 a page,
 * sorted by model calls unless the URL says otherwise. Each row links to its credential's traffic.
 */
export function UnresolvedTable({ rows, total, page, pageSize = UNRESOLVED_PAGE_SIZE, sort, directories, onPage, loading, pageLoading, empty, now, hrefFor }: UnresolvedTableProps) {
  if (!loading && rows.length === 0 && empty) return <>{empty}</>;
  const configured = new Map(directories.map((d) => [d.provider, d.configured]));
  const pageCount = Math.max(1, Math.ceil(total / pageSize));
  const from = total === 0 ? 0 : (page - 1) * pageSize + 1;
  const to = Math.min(page * pageSize, total);
  const footer =
    loading || total === 0 ? undefined : (
      <Pagination
        page={page}
        pageCount={pageCount}
        from={from}
        to={to}
        total={total}
        noun={pageCount > 1 ? `${NOUN} · sorted by ${SORT_LABEL[sort]}` : NOUN}
        loading={pageLoading}
        onPage={onPage}
      />
    );
  const skeleton = Array.from({ length: 4 }, (_, i) => (
    <div key={i} role="row" className="dt-row unresolved-skeleton">
      <span role="cell">
        <SkeletonBar width={160} />
      </span>
      <span role="cell">
        <SkeletonBar width={150} faint />
      </span>
      <span role="cell" className="unresolved-skeleton-gap" />
      <span role="cell">
        <SkeletonBar width={360} faint />
      </span>
    </div>
  ));
  return (
    <DataTable columns={UNRESOLVED_COLUMNS} minWidth={UNRESOLVED_MIN_WIDTH} label="Credentials without a person" footer={footer} loading={loading} skeleton={skeleton}>
      {rows.map((r) => (
        <UnresolvedRow key={r.credentialId} row={r} directoryConfigured={configured.get(r.provider) ?? false} now={now} href={hrefFor?.(r)} />
      ))}
    </DataTable>
  );
}
