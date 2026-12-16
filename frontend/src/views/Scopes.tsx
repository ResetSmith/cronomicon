import { useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { api, fetchCapabilities } from "../api/client";
import { useGet, rows } from "../hooks";
import { TabBar } from "./envvars/ui";
import { ScopesTab, type ScopeRow } from "./scopes/ScopesTab";
import { AgenciesTab } from "./scopes/AgenciesTab";
import { CentralGate, useCentralHolds, useInCentral } from "../components/CentralRunsNothing";

// Scopes — the WHERE primitive (hosts / execution environments). Promoted from a
// tab on Env Vars to its own top-level page (SC1); the Agencies catalog moved
// here with it (SC2). This mirrors the parent half of the old EnvVars host: it
// owns the GET /scopes fetch + the ConfigureApp capability and renders the
// Scopes and Agencies tabs.
// Tab slugs for ?tab= deep links (mirrors the Schedules surface). VU-14 needs them:
// two empty states elsewhere point at the Agencies catalog, and a link that lands on
// the Scopes tab and leaves the operator to find the right one is not an action.
//
// "membership" is not a tab any more (RB-22) but stays mapped: the matrix's job
// moved INTO the Agencies tab (each agency expands into an editable member list),
// so an old deep link should land there rather than silently falling to Scopes.
const SLUGS = ["scopes", "agencies"];

export function Scopes() {
  const [params, setParams] = useSearchParams();
  // 2.5.3 CA-12: Central owns no scope; it keeps the agency catalog, so there
  // the page opens on Agencies.
  const inCentral = useInCentral();
  const [tab, setTab] = useState(() => {
    const slug = params.get("tab") ?? (inCentral && !params.get("scope") ? "agencies" : SLUGS[0]);
    if (slug === "membership") return 1; // RB-22: the matrix's successor lives on Agencies
    return Math.max(0, SLUGS.indexOf(slug));
  });
  const select = (i: number) => {
    setTab(i);
    const next = new URLSearchParams(params);
    if (i === 0) next.delete("tab");
    else next.set("tab", SLUGS[i]);
    setParams(next, { replace: true });
  };
  // Switched into (or out of) Central on this page: Agencies there, Scopes
  // elsewhere, unless the address names a tab.
  useEffect(() => {
    if (params.get("tab")) return;
    setTab(inCentral ? 1 : 0);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [inCentral]);
  // Scope + agency writes require ConfigureApp (matching the server requirePerm
  // gates). Mutation controls are hidden when the caller lacks the permission.
  //
  // GC (v2.2.2) — `canConfig` is still "configureApp somewhere" and still decides
  // whether the mutation controls exist at all. `globalAdmin` is the narrower
  // fact the install-wide ones now need: the agency catalog, moving a scope
  // between agencies, and the GitLab re-sync all ask for one grant covering
  // every agency. An administrator of one agency keeps those controls, disabled
  // with the reason.
  const [canConfig, setCanConfig] = useState(false);
  const [globalAdmin, setGlobalAdmin] = useState(false);
  // 2.5.0 C5 (GA-1): an agency's group list is a global administrator's for
  // manageRoles, the permission that writes grants.
  const [rolesAdmin, setRolesAdmin] = useState(false);
  useEffect(() => {
    fetchCapabilities().then((caps) => {
      setCanConfig(caps.configureApp);
      setGlobalAdmin(!!caps.configureAppGlobal);
      setRolesAdmin(!!caps.manageRolesGlobal);
    });
  }, []);
  // ScopesTab is a controlled child: it renders the rows we fetch and bumps the
  // dep via refetch() after a mutation. AgenciesTab self-fetches and needs none.
  const [scopesDep, setScopesDep] = useState(0);
  const { data, error, loading } = useGet<unknown>(() => api.GET("/scopes"), [scopesDep]);
  const scopes = rows<ScopeRow>(data);
  // ?scope=<id> (ST-O, Q5): SSH Targets' "Open scope" link. The tab expands
  // that scope's row and brings it into view; the parameter is then dropped so
  // the page is the person's again (Jobs' ?job=, 2.5.2 OP-3). A switch of
  // agency drops it too: it is not a view parameter.
  const focusScope = params.get("scope") ?? undefined;
  const scopeFocused = () =>
    setParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete("scope");
        return next;
      },
      { replace: true },
    );

  const holdsScopes = useCentralHolds(inCentral ? ["scope"] : []).held.length > 0;

  return (
    <div>
      {/* 2.6.2 — in Central the Scopes tab can only say "runs nothing": it is
          offered while Central still holds scopes, or when the address names it. */}
      {inCentral && tab === 1 && !holdsScopes ? (
        <TabBar tabs={["Agencies"]} active={0} onChange={() => {}} />
      ) : (
        <TabBar tabs={["Scopes", "Agencies"]} active={tab} onChange={select} />
      )}
      {tab === 0 && (
        <CentralGate holds={["scope"]}>
          <ScopesTab scopes={scopes} loading={loading} error={error} refetch={() => setScopesDep((n) => n + 1)} canEdit={canConfig} globalAdmin={globalAdmin} dep={scopesDep} focusId={focusScope} onFocused={scopeFocused} />
        </CentralGate>
      )}
      {/* RB-22 — the Membership matrix tab is gone. It was rows × 24 agency
          columns with a non-sticky name cell: scrolled right, you were ticking
          anonymous checkboxes — the same horizontal wall as the deleted Scope
          Restrictions grid, with far more rows. Its two jobs moved to where the
          question is actually asked: "what is in Tax?" is the Agencies tab (each
          row expands into an editable member list), and "which agencies hold this
          secret?" is an Agencies column on the entity's own catalog row. */}
      {tab === 1 && <AgenciesTab canEdit={canConfig} globalAdmin={globalAdmin} rolesAdmin={rolesAdmin} />}
    </div>
  );
}
