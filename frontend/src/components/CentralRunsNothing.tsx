import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { useAgencyOptional } from "../agency";
import { GLOBAL_AGENCY } from "../api/access";
import { allReadable, api } from "../api/client";
import { useGet } from "../hooks";
import { AlertBanner } from "./ui";
import { c } from "../theme";

// 2.5.3 CA-12 — Central is the installation's administration and runs nothing
// (CA-1): it stays in the switcher as "<name> · administration", and its work
// pages say so in one empty state, with no create actions. The change log,
// Activity, Notices and Settings show the installation's as before.
//
// What Central still held at the upgrade (CA-17) is listed by the
// central_holds_work notice, one finding per kind, and its way out is made on
// the work page of that kind (move it to an agency, or delete it): while a kind
// is held, its page shows those rows under a banner instead of the empty state.

/** useInCentral reports whether the agency in use is Central (not on the
 * All-agencies Dashboard, and never outside the provider). */
export function useInCentral(): boolean {
  const ag = useAgencyOptional();
  return !!ag && !ag.onOverview && ag.agency === GLOBAL_AGENCY;
}

type Notice = { kind: string; subject: string; agencyId?: string; resolvedAt?: string | null };

/** useCentralHolds answers which of the kinds Central still holds (the open
 * central_holds_work findings, `central:<kind>`), and whether that is known
 * yet. Asked only in Central and only for kinds given. */
export function useCentralHolds(kinds: string[]): { held: string[]; known: boolean } {
  const inCentral = useInCentral();
  const ask = inCentral && kinds.length > 0;
  const q = useGet<Notice[]>(
    () => (ask ? api.GET("/notices") : Promise.resolve({ data: [] as Notice[], error: undefined })) as never,
    [ask, kinds.join(",")],
  );
  if (!ask) return { held: [], known: true };
  const open = Array.isArray(q.data) ? q.data : [];
  const held = kinds.filter((k) =>
    open.some((n) => n.kind === "central_holds_work" && n.subject === `central:${k}` && !n.resolvedAt),
  );
  return { held, known: !q.loading };
}

// 2.6.2 — in Central a page that can only say "runs nothing" is not offered:
// the sidebar leaves it out, and so do the tab bars and Settings. A page stays
// while Central still holds rows of a kind it lists (CA-17: that page is where
// they are moved out or deleted), and its address still opens it, so a link
// lands on the empty state rather than nowhere.

/** The sidebar entries that are work pages, and the kinds each lists. */
export const CENTRAL_WORK_PAGES: Record<string, string[]> = {
  "/scripts": [],
  "/jobs": ["job"],
  "/workflows": ["workflow"],
  "/env-vars": ["secret", "env-var", "ssh-credential"],
  "/runners": ["runner"],
};

/** useCentralHides answers which sidebar entries to leave out: none outside
 * Central; in Central, every work page holding nothing (all of them until
 * what Central holds is known, so a held page appears and nothing vanishes). */
export function useCentralHides(): Set<string> {
  const inCentral = useInCentral();
  const { held } = useCentralHolds(inCentral ? [...new Set(Object.values(CENTRAL_WORK_PAGES).flat())] : []);
  if (!inCentral) return new Set();
  return new Set(Object.entries(CENTRAL_WORK_PAGES).filter(([, kinds]) => !kinds.some((k) => held.includes(k))).map(([to]) => to));
}

/** CentralRunsNothing is the empty state of a work page while in Central. */
export function CentralRunsNothing() {
  const ag = useAgencyOptional();
  const name = ag?.agencyName ?? "Administration";
  // Before the first agency exists (CA-16) there is none to switch to.
  const none = !!ag && !ag.choices.some((ch) => ch.kind === "agency" && ch.id !== GLOBAL_AGENCY);
  if (none) {
    return (
      <div
        role="status"
        data-testid="central-runs-nothing"
        style={{
          padding: "48px 24px",
          textAlign: "center",
          border: `1px dashed ${c.borderStrong}`,
          borderRadius: c.radiusSurface,
          background: c.panel,
          color: c.textSec,
          fontSize: c.fontBody,
        }}
      >
        <div style={{ color: c.text, fontWeight: 600, marginBottom: 6 }}>There is no agency yet.</div>
        <div style={{ fontSize: c.fontSm }}>
          {name} runs nothing: work happens in an agency. A global administrator creates the first one on the{" "}
          <Link to={`/?agency=overview`} style={{ color: c.primary }}>All-agencies Dashboard</Link>.
        </div>
      </div>
    );
  }
  return (
    <div
      role="status"
      data-testid="central-runs-nothing"
      style={{
        padding: "48px 24px",
        textAlign: "center",
        border: `1px dashed ${c.borderStrong}`,
        borderRadius: c.radiusSurface,
        background: c.panel,
        color: c.textSec,
        fontSize: c.fontBody,
      }}
    >
      <div style={{ color: c.text, fontWeight: 600, marginBottom: 6 }}>{name} runs nothing. Switch to an agency to work.</div>
      <div style={{ fontSize: c.fontSm }}>
        {name} is the installation's administration: its notices, change log, Activity and Settings are here.
      </div>
    </div>
  );
}

/** CentralLeftovers is the banner over what Central still holds from before 2.5.3. */
export function CentralLeftovers() {
  const name = useAgencyOptional()?.agencyName ?? "Administration";
  return (
    <AlertBanner type="warning">
      <span data-testid="central-leftovers">
        {name} runs nothing. What is listed here is left from before 2.5.3 and no longer runs: move each to the agency whose
        work it is, or delete it.{" "}
        <Link to="/notices" style={{ color: c.primary, fontWeight: 600 }}>
          Notices
        </Link>{" "}
        lists each and its way out.
      </span>
    </AlertBanner>
  );
}

// What each held kind is called, for the Dashboard's banner.
const HELD_NOUN: Record<string, string> = {
  job: "jobs",
  workflow: "workflows",
  schedule: "schedules",
  scope: "scopes",
  secret: "secrets",
  "env-var": "variables",
  "ssh-credential": "SSH keys",
  host: "host records",
  runner: "agents",
  repository: "its old repository",
};

/**
 * CentralHoldsBanner is on every Dashboard while Central still holds work from
 * before 2.5.3 (question 214): with one agency a global administrator starts
 * in it, and Central's own notice, which says what stopped and how to move it
 * out, is listed only while working in Central. Read naming no agency, so the
 * server answers every notice the caller administers: Central's reach global
 * administrators only, so nobody else sees the banner.
 */
export function CentralHoldsBanner() {
  const ag = useAgencyOptional();
  const q = useGet<Notice[]>(
    () => (ag ? api.GET("/notices", { headers: allReadable }) : Promise.resolve({ data: [] as Notice[] })) as never,
    [!!ag],
  );
  const held = (Array.isArray(q.data) ? q.data : [])
    .filter((n) => n.kind === "central_holds_work" && n.agencyId === GLOBAL_AGENCY && !n.resolvedAt)
    .map((n) => HELD_NOUN[n.subject.replace(/^central:/, "")] ?? "work");
  if (!ag || held.length === 0) return null;
  const name = ag.globalName ?? "Administration";
  const list = held.length === 1 ? held[0] : `${held.slice(0, -1).join(", ")} and ${held[held.length - 1]}`;
  return (
    <AlertBanner type="warning">
      <span data-testid="central-holds-banner">
        {name} still holds {list}, which stopped running in 2.5.3.{" "}
        <Link to={`/notices?agency=${GLOBAL_AGENCY}`} style={{ color: c.primary, fontWeight: 600 }}>
          Review them →
        </Link>
      </span>
    </AlertBanner>
  );
}

/** CentralGate renders a work page; in Central, the page under a banner while
 * Central still holds one of `holds`, else the empty state. */
export function CentralGate({ holds = [], children }: { holds?: string[]; children: ReactNode }) {
  const inCentral = useInCentral();
  const { held, known } = useCentralHolds(holds);
  if (!inCentral) return <>{children}</>;
  if (!known) return null;
  if (held.length === 0) return <CentralRunsNothing />;
  return (
    <>
      <CentralLeftovers />
      {children}
    </>
  );
}
