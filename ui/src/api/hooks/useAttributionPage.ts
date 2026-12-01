import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { toRegion } from "../../lib/region";
import { getJson } from "../client";
import type { Schemas } from "../types";
import { TYPING_MS, useDebounced } from "./useDebounced";
import { useLive, useRefresh } from "./useLive";
import { windowRange } from "./usePeoplePage";
import { useSlow } from "./useSlow";

const qs = (o: Record<string, string | number | undefined>) => {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(o)) if (v !== undefined && v !== "") p.set(k, String(v));
  const s = p.toString();
  return s ? `?${s}` : "";
};

export type AttributionQuery = {
  win: string;
  reason?: string;
  provider?: string;
  type?: string;
  q: string;
  sort?: string;
  order?: string;
  page: number;
};

/**
 * The Attribution page's query (handoff §11U, endpoint #19): the window's range, as the People page's,
 * and the list's filters, sort and page; polled with the page's live state. A poll keeps the page it
 * shows (`page` is in the key), so polling never reorders it.
 */
export function useAttributionPage(a: AttributionQuery) {
  const typedQ = useDebounced(a.q, TYPING_MS);
  const live = useLive();
  const range = windowRange(a.win, Date.now());
  const params = { ...range, reason: a.reason, provider: a.provider, type: a.type, q: typedQ.trim(), sort: a.sort, order: a.order, page: a.page };
  const query = useQuery({
    queryKey: ["attribution", params],
    queryFn: ({ signal }) => getJson<Schemas["AttributionResponse"]>(`/attribution${qs(params)}`, signal),
    placeholderData: keepPreviousData,
    refetchInterval: live.refetchInterval,
    retry: false,
  });
  const refresh = useRefresh([query]);
  const slow = useSlow(query.isFetching, ["attribution"]);
  return {
    live,
    range,
    data: { ...toRegion(query), slow },
    meta: query.data?.meta,
    updated: {
      at: query.dataUpdatedAt ? new Date(query.dataUpdatedAt).toISOString() : null,
      updating: query.isFetching,
      failed: refresh.failed,
    },
    refresh,
    retry: () => void query.refetch(),
  };
}
