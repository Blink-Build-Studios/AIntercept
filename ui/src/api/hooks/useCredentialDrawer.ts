import { useQuery } from "@tanstack/react-query";
import { toRegion } from "../../lib/region";
import { getJson } from "../client";
import type { Schemas } from "../types";

/**
 * The credential drawer's detail (handoff §11V, endpoint #20): its calls by day over the window's range and its
 * latest lookups. Fetched while the drawer is open; the list's row draws it meanwhile.
 */
export function useCredentialDrawer(credentialId: string | undefined, range: { from?: string }) {
  const q = useQuery({
    queryKey: ["attribution", "credential", credentialId, range],
    queryFn: ({ signal }) =>
      getJson<Schemas["CredentialDetailResponse"]>(`/attribution/credentials/${encodeURIComponent(credentialId ?? "")}${range.from ? `?from=${encodeURIComponent(range.from)}` : ""}`, signal),
    enabled: !!credentialId,
    retry: false,
  });
  return { detail: toRegion(q), retry: () => void q.refetch() };
}
