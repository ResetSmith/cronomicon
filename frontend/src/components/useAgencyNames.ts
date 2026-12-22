import { useEffect, useState } from "react";
import { AGENCY_REFRESH_EVENT, api } from "../api/client";
import { useGet, rows } from "../hooks";
import { agencyLabel } from "../globalName";

// 2.7.2 (F10) — the agencies the caller may read, by id, for a screen that
// names agencies it is not choosing between (an owner, a calendar's agency).
// One hook for what three screens fetched and looked up apart. It reads
// /agencies again when the agency context does (AGENCY_REFRESH_EVENT); each
// mount fetches, as before, so a test's mock is never another test's.
export function useAgencyNames(): (id: string | null | undefined) => string {
  const [bump, setBump] = useState(0);
  useEffect(() => {
    const again = () => setBump((n) => n + 1);
    window.addEventListener(AGENCY_REFRESH_EVENT, again);
    return () => window.removeEventListener(AGENCY_REFRESH_EVENT, again);
  }, []);
  const q = useGet<unknown>(() => api.GET("/agencies"), [bump]);
  const list = rows<{ id: string; name?: string | null }>(q.data);
  return (id) => agencyLabel(id, id ? list.find((a) => a.id === id)?.name : null);
}
