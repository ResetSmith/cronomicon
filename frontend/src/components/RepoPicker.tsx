import { useEffect, useState } from "react";
import { api, fetchCapabilities } from "../api/client";
import { agenciesFor, useMyAccess } from "../api/access";
import { useGet } from "../hooks";
import { c } from "../theme";
import { GLOBAL_AGENCY, agencyLabel } from "../globalName";

/**
 * The repositories of definitions (2.4.0 I3: every agency has one, Global's
 * included), for the screens that work on one at a time (R8): History → Git
 * sync, Schedule pushes, Scripts.
 *
 * useRepos reads GET /git-repo-names: the repositories whose history the
 * caller may read (Global's for everyone, an agency's for its people), ids and
 * names only. useRepoConnections reads GET /git-repos, the connections the
 * caller may configure (configureApp), with their URLs.
 */
export interface RepoRow {
  id: string;
  agencyId: string;
  agencyName?: string;
  repoUrl?: string;
  writeBranch?: string;
  /** 2.4.2 (question 55): what the caller's sync would answer. */
  canSync?: boolean;
}

/** The label a repository goes by on the screens: its agency's name. */
export const repoLabel = (r: RepoRow) => agencyLabel(r.agencyId, r.agencyName) + (r.agencyId === GLOBAL_AGENCY ? "" : "'s");

const byGlobalThenName = (a: RepoRow, b: RepoRow) =>
  a.agencyId === GLOBAL_AGENCY ? -1 : b.agencyId === GLOBAL_AGENCY ? 1 : (a.agencyName ?? "").localeCompare(b.agencyName ?? "");

export function useRepos(): { repos: RepoRow[]; loading: boolean } {
  const q = useGet<{ items?: RepoRow[] }>(() => api.GET("/git-repo-names") as never, []);
  return { repos: [...(q.data?.items ?? [])].sort(byGlobalThenName), loading: q.loading };
}

export function useRepoConnections(): { repos: RepoRow[]; loading: boolean } {
  const q = useGet<{ items?: RepoRow[] }>(() => api.GET("/git-repos") as never, []);
  return { repos: [...(q.data?.items ?? [])].sort(byGlobalThenName), loading: q.loading };
}

/**
 * useRepoAdmin answers whether the caller administers a repository (may sync
 * it): what the server says on the repository's row (canSync, 2.4.2, question
 * 55); for a server that does not say, a global administrator every one and
 * anyone else those of the agencies they hold configureApp on (GR-9).
 */
export function useRepoAdmin(): (agencyId: string | undefined) => boolean {
  const access = useMyAccess();
  const { repos } = useRepos();
  const [global, setGlobal] = useState(false);
  useEffect(() => {
    let cancelled = false;
    void fetchCapabilities().then((caps) => {
      if (!cancelled) setGlobal(!!caps.configureAppGlobal);
    });
    return () => {
      cancelled = true;
    };
  }, []);
  const mine = new Set(agenciesFor(access ?? null, "configureApp").map((a) => a.id));
  return (agencyId) => {
    const flagged = repos.find((r) => r.agencyId === agencyId)?.canSync;
    if (flagged !== undefined) return flagged;
    return global || (!!agencyId && agencyId !== GLOBAL_AGENCY && mine.has(agencyId));
  };
}

/**
 * RepoSelect — "Repository: [Global ▾]". With `all`, a first option for every
 * repository ("" as its value). Hidden when there is one repository and no
 * `all`: there is nothing to choose.
 */
export function RepoSelect({
  repos,
  value,
  onChange,
  all,
  label = "Repository",
}: {
  repos: RepoRow[];
  value: string;
  onChange: (id: string) => void;
  all?: string;
  label?: string;
}) {
  // One repository: nothing to choose, and "every repository" is that one. With
  // the agency switcher (2.4.4) a person works in one agency, which has one.
  if (repos.length <= 1) return null;
  return (
    <label style={{ display: "inline-flex", alignItems: "center", gap: 6, fontSize: c.fontXs, color: c.textSec, whiteSpace: "nowrap" }}>
      {label}
      <select
        aria-label={label}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        style={{
          padding: "7px 10px",
          borderRadius: c.radiusChip,
          border: `1px solid ${c.border}`,
          background: c.panelInput,
          color: c.text,
          fontSize: c.fontXs,
          fontFamily: c.sans,
        }}
      >
        {all && <option value="">{all}</option>}
        {repos.map((r) => (
          <option key={r.id} value={r.id}>
            {repoLabel(r)}
          </option>
        ))}
      </select>
    </label>
  );
}
