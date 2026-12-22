import { useState } from "react";
import { Link } from "react-router-dom";
import { api, csrfHeader, errMsg } from "../api/client";
import { useGet } from "../hooks";
import { AlertBanner, Btn, Disclosure, InlineLoading, Pager } from "../components/ui";
import { c } from "../theme";
import type { components } from "../api/schema";
import { globalAgencyName, GLOBAL_AGENCY } from "../globalName";
import { fmtStampFull } from "../utils/datetime";
import { agencyLabel } from "../globalName";
import { byCount } from "../utils/words";

// Notices — one inbox for standing conditions (LR-85, v2.3.0).
//
// A notice is something the installation can be in and the application does not
// create: what an upgrade left for a person to decide, or damage. Each belongs
// to an agency and is shown to whoever administers that agency (Global's to a
// global administrator, who therefore sees them all).
//
// A notice RESOLVES ITSELF when its cause is gone; the checks run when this
// page is opened. Dismissing only hides one and records who did: it is for a
// condition that has been read and is being left as it is.

type Notice = components["schemas"]["Notice"];

/** What a kind is called, and where its remedy is made. Unknown kinds show their detail under a neutral title. */
const KINDS: Record<string, { title: string; to?: string; toLabel?: string; noun?: string }> = {
  agency_renamed: { title: "An agency was renamed by the upgrade", to: "/scopes?tab=agencies", toLabel: "Agencies" },
  shared_ownership: { title: "Shared by several agencies", to: "/scopes?tab=agencies", toLabel: "Agencies", noun: "row" },
  orphaned: { title: "In no agency", to: "/scopes?tab=agencies", toLabel: "Agencies", noun: "row" },
  retired_runner_pin: { title: "A runner-tag pin that could not be converted", to: "/scopes", toLabel: "Scopes" },
  scope_several_agencies: { title: "A scope in several agencies", to: "/scopes", toLabel: "Scopes" },
  target_host_outside_scope: { title: "A job's target host is not one of its scope's hosts", to: "/jobs", toLabel: "Jobs", noun: "job" },
  target_group_outside_scope: { title: "A job's target group is not in its scope's inventory", to: "/jobs", toLabel: "Jobs", noun: "job" },
  record_key_outside_owner: { title: "A host record names a key its owner cannot use", to: "/settings?tab=targets", toLabel: "SSH Targets", noun: "host record" },
  vault_path_outside_prefix: { title: "A Vault path outside its agency's prefixes", to: "/scopes?tab=agencies", toLabel: "Agencies" },
  legacy_placement: { title: "A runner that serves agencies it is not owned by", to: "/runners", toLabel: "Runners", noun: "runner" },
  // 2.5.0 C10.3: a global administrator takes the update by assigning again;
  // the detail names the files and those the agency changed in its copy.
  assignment_update_available: { title: "An assigned definition has changed in its origin", to: "/jobs", toLabel: "Jobs" },
  // 2.5.0 C6a: the remedy (stop the copy, delete its identity file, enrol it
  // afresh) is done on the copy's host; the detail says how.
  runner_identity_shared: { title: "Two agent processes share one runner's identity", to: "/runners", toLabel: "Runners" },
  runner_name_shared: { title: "Two runners of one agency share a name", to: "/runners", toLabel: "Runners" },
  schedule_binding_ambiguous: { title: "A schedule entry is tied to no schedule", to: "/schedules", toLabel: "Schedules" },
  git_sync_problems: { title: "A repository's last sync reported errors", to: "/settings?tab=repositories", toLabel: "Repositories" },
  schedule_gone: { title: "A schedule in use was removed from Git", to: "/schedules", toLabel: "Schedules" },
  workflow_spans_agencies: { title: "A workflow runs jobs of more than one agency", to: "/workflows", toLabel: "Workflows" },
  reaction_other_agency: { title: "A reaction watches another agency's definition", to: "/schedules?tab=reactions", toLabel: "Reactions" },
  // The built-in agency's name is read when the title is shown (a getter): this
  // table is built at import, before the name is known.
  global_credential_bound: { get title() { return `A job binds a secret, variable or key only ${globalAgencyName()} has`; }, to: "/env-vars", toLabel: "Env Vars" },
  global_host_record: { get title() { return `A host only ${globalAgencyName()} has a record for`; }, to: "/settings?tab=targets", toLabel: "SSH Targets", noun: "host" },
  // 2.5.1 SG-40: an agency may be created without one; its administrator connects it.
  agency_no_repository: { title: "An agency has no repository connected", to: "/settings?tab=repositories", toLabel: "Repositories" },
  // 2.5.0 C5 (GA-2): its delegates delete it in Users & Access; a global
  // administrator lists the group on Scopes → Agencies.
  grant_group_unlisted: { title: "A grant names a group its agency does not list", to: "/settings?tab=users", toLabel: "Users & Access", noun: "grant" },
  // 2.5.1 SG-28: the agency's own Vault did not answer.
  agency_vault_unreachable: { title: "An agency's own secret store cannot be used", to: "/settings?tab=agencyvault", toLabel: "Secret store" },
  // 2.5.8 SC-7: the agency's SSH certificate issuer could not sign. The link
  // becomes Settings → SSH certificates when that screen exists (SC6).
  agency_ssh_issuer_failing: { title: "An agency's SSH certificate issuer cannot sign", to: "/settings?tab=sshcerts", toLabel: "SSH certificates" },
  // 2.5.8 SC-3: a built-in CA's private key while backups are not encrypted.
  ssh_ca_in_plain_backups: { title: "An agency's SSH CA is in unencrypted backups", to: "/settings?tab=backups", toLabel: "Backups" },
  // 2.5.8 SC-25: runners with a certificate grant and no source addresses.
  cert_source_address_unset: { title: "Runners hold SSH certificate grants with no source addresses", to: "/runners", toLabel: "Runners" },
  retired_key_present: { title: "A static key a scope retired is back on a host", to: "/scopes", toLabel: "Scopes" },
  // 2.5.8 SC5g: a binary KRL the setup cannot add the agency's revoked keys to.
  revoked_keys_not_applied: { title: "A scope's hosts do not apply the agency's revoked SSH keys", to: "/scopes", toLabel: "Scopes" },
  // 2.5.8 SC-23. (SC-22's bastion_in_use went with bastions in 2.6.0.)
  key_binding_unused: { title: "Jobs on a certificate scope still bind an SSH key", to: "/jobs", toLabel: "Jobs" },
  global_script_job: { get title() { return `A job is built on a script of ${globalAgencyName()}'s repository`; }, to: "/jobs", toLabel: "Jobs" },
  global_schedule_bound: { get title() { return `A job or workflow is bound to a schedule of ${globalAgencyName()}'s`; }, to: "/schedules", toLabel: "Schedules" },
  schedule_entry_no_owner: { title: "A schedule entry with no owner no longer fires", to: "/schedules", toLabel: "Schedules" },
  may_run_on_agent: { title: "Shell jobs that ran from the server may now run on an agent", to: "/scopes", toLabel: "Scopes" },
  mixed_scope: { title: "Shell jobs that ran in two places may now run in either", to: "/scopes", toLabel: "Scopes" },
  may_run_on_server: { title: "Shell jobs that ran on agents may now run from the server", to: "/scopes", toLabel: "Scopes" },
  shell_job_requires: { title: "A shell job requires what no agent has", to: "/jobs", toLabel: "Jobs" },
  no_runner_for_shell_jobs: { title: "An agency's shell jobs have no runner", to: "/runners", toLabel: "Runners" },
  local_runner_host_keys: { title: "The local runner has no approved key for some hosts", to: "/runners", toLabel: "Runners" },
  host_key_conflict: { title: "Two records for one address had different host keys", to: "/settings?tab=targets", toLabel: "SSH Targets" },
  leftover_executor_key: { title: "Jobs in Git still declare an executor, which is ignored", to: "/scopes", toLabel: "Scopes" },
  project_job_no_checkout_agent: { title: "A job on a project has no agent that allows checkout", to: "/runners", toLabel: "Runners" },
  job_script_gone: { title: "A job's script was removed from Git", to: "/jobs", toLabel: "Jobs" },
  // 2.5.3 CA7: every job names a scope; one made before with none is listed.
  job_without_scope: { title: "Jobs built in the app have no scope", to: "/jobs", toLabel: "Jobs" },
  // 2.7.0: an agent on its own inventory beside scopes that name no runner.
  local_inventory_unbound_scopes: { title: "Scopes name no runner beside an agent on its own inventory", to: "/scopes", toLabel: "Scopes" },
  // 2.5.6 VP-4: Ansible Vault jobs that name no password, before 2.5.7 needs one.
  vault_password_unnamed: { title: "Ansible Vault jobs name no password", to: "/jobs", toLabel: "Jobs" },
  // 2.7.2 B1: a reaction's minimum interval outlives the runs it is measured from.
  reaction_interval_unanchored: { title: "Reactions wait longer between fires than runs are kept", to: "/schedules?tab=reactions", toLabel: "Reactions" },
  // 2.6.1 HO-10: a mark to hand a definition over to the repository has waited.
  handover_waiting: { title: "Definitions marked to be handed over are waiting for their files", to: "/jobs", toLabel: "Jobs" },
  // 2.6.1 HO5: a definition a return kept in the app with something to check.
  returned_to_check: { title: "Definitions kept in the app have something to check in the editor", to: "/jobs", toLabel: "Jobs" },
  // 2.5.7 RK3: keys by runner.
  key_unrestricted: { title: "SSH keys can be handed to any of the agency's runners", to: "/env-vars?tab=keys", toLabel: "SSH Keys" },
  key_unassigned_in_use: { title: "An SSH key in use is assigned to no runner", to: "/env-vars?tab=keys", toLabel: "SSH Keys", noun: "key" },
  key_runner_gone: { title: "An SSH key is assigned to a runner that is gone", to: "/env-vars?tab=keys", toLabel: "SSH Keys", noun: "key" },
  runner_storage_on_disk: { title: "A runner writes delivered keys and secret files to disk", to: "/runners", toLabel: "Runners", noun: "runner" },
  runner_local_keys: { title: "A runner keeps SSH keys of its own", to: "/runners", toLabel: "Runners", noun: "runner" },
  runner_vault_file_ignored: { title: "A runner's own Ansible Vault password file is ignored", to: "/runners", toLabel: "Runners", noun: "runner" },
  // 2.5.3 (CA-17): one finding per kind of row Central still holds; its way
  // out is on the page of that kind (see HELD).
  central_holds_work: { title: "The administration still holds work that no longer runs" },
  // 2.5.3 CA-9: the local runner belongs to no agency, so it is off.
  local_runner_unassigned: { title: "The local runner belongs to no agency and is off", to: "/settings?tab=localrunner", toLabel: "Local runner" },
  // 2.5.3 CA-7: settings that configured Central's work are ignored.
  environment_settings_ignored: { title: "Environment settings that no longer apply are set", to: "/settings?tab=repositories", toLabel: "Repositories" },
  // 2.5.3 CA-28, CA-27: a copy of a Central calendar is behind, or its original is gone.
  calendar_update_available: { get title() { return `A calendar from ${globalAgencyName()} has an update`; }, to: "/schedules?tab=calendars", toLabel: "Calendars" },
  calendar_no_longer_offered: { get title() { return `A calendar from ${globalAgencyName()} is no longer offered`; }, to: "/schedules?tab=calendars", toLabel: "Calendars" },
};

/** Where each kind central_holds_work lists (subject `central:<kind>`) is moved
 * out or deleted: its work page, while working in Central (CA-12, CA-17). */
const HELD: Record<string, { to: string; toLabel: string }> = {
  job: { to: "/jobs", toLabel: "Jobs" },
  workflow: { to: "/workflows", toLabel: "Workflows" },
  schedule: { to: "/schedules?tab=catalog", toLabel: "Schedules" },
  scope: { to: "/scopes", toLabel: "Scopes" },
  secret: { to: "/env-vars", toLabel: "Env Vars" },
  "env-var": { to: "/env-vars", toLabel: "Env Vars" },
  "ssh-credential": { to: "/env-vars", toLabel: "Env Vars" },
  host: { to: "/settings?tab=targets", toLabel: "SSH Targets" },
  runner: { to: "/runners", toLabel: "Runners" },
  repository: { to: "/settings?tab=repositories", toLabel: "Repositories" },
};

/** kindOf is a notice's title and the page its remedy is made on. */
function kindOf(n: Notice): { title: string; to?: string; toLabel?: string; noun?: string } | undefined {
  const k = KINDS[n.kind];
  if (n.kind === "central_holds_work" && k) return { ...k, ...HELD[n.subject.replace(/^central:/, "")] };
  return k;
}

/**
 * bundles puts an agency's notices of one kind together, in the order the
 * kinds first appear (2.6.2): five hosts with the same condition were five
 * paragraphs that differed by a name. central_holds_work is never bundled:
 * each of its findings is a different kind of row with its own page (HELD).
 */
export function bundles(items: Notice[]): Notice[][] {
  const out = new Map<string, Notice[]>();
  for (const n of items) {
    const key = n.kind === "central_holds_work" ? `${n.kind}\u0000${n.id}` : n.kind;
    const b = out.get(key);
    if (b) b.push(n);
    else out.set(key, [n]);
  }
  return [...out.values()];
}

// A line of prose is held to a readable length; the card is as wide as it was.
const detailStyle = () => ({ fontSize: c.fontSm, color: c.text, lineHeight: 1.6, marginTop: 4, overflowWrap: "anywhere", maxWidth: "88ch" }) as const;
const seenStyle = () => ({ fontSize: c.fontXs, color: c.textSec, marginTop: 6 }) as const;

/** How many of an opened bundle's notices are shown at once. */
const BUNDLE_PAGE = 25;

export function Notices() {
  const [dep, setDep] = useState(0);
  const q = useGet<Notice[]>(() => api.GET("/notices"), [dep]);
  const [busy, setBusy] = useState<string | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const list = Array.isArray(q.data) ? q.data : [];

  // Which bundles of same-kind notices are open, by `<agency>:<kind>`.
  const [open, setOpen] = useState<Set<string>>(new Set());
  // An opened bundle is read a page at a time (2.6.2): its page, by the same key.
  const [pages, setPages] = useState<Record<string, number>>({});

  const dismiss = async (ns: Notice[]) => {
    setBusy(ns[0].id);
    setErr(null);
    const { error } = await api.POST("/notices/dismiss", { params: { header: csrfHeader }, body: { ids: ns.map((n) => n.id) } });
    setBusy(null);
    if (error) setErr(errMsg(error));
    else setDep((d) => d + 1);
  };

  const actions = { display: "flex", flexDirection: "column", gap: 6, alignItems: "stretch", flexShrink: 0 } as const;
  const dismissBtn = (ns: Notice[], ariaLabel: string, label: string) => (
    <Btn
      small
      onClick={() => dismiss(ns)}
      disabled={busy != null}
      ariaLabel={ariaLabel}
      title={
        byCount(ns.length, "Hide this notice and record that you did. It does not fix the condition, and it comes back if the condition does.", "Hide these notices and record that you did. It does not fix the conditions, and each comes back if its condition does.")
      }
    >
      {busy === ns[0].id ? "Dismissing…" : label}
    </Btn>
  );

  // Grouped by agency, Global first: its notices are about the installation.
  const groups = new Map<string, { name: string; items: Notice[] }>();
  for (const n of list) {
    const g = groups.get(n.agencyId) ?? { name: agencyLabel(n.agencyId, n.agencyName), items: [] };
    g.items.push(n);
    groups.set(n.agencyId, g);
  }
  const ordered = [...groups].sort(([a, ga], [b, gb]) => (a === GLOBAL_AGENCY ? -1 : b === GLOBAL_AGENCY ? 1 : ga.name.localeCompare(gb.name)));

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16, maxWidth: 980 }}>
      <div style={{ display: "flex", alignItems: "flex-start", gap: 12 }}>
        <p style={{ margin: 0, flex: 1, fontSize: c.fontSm, color: c.textSec, lineHeight: 1.6 }}>
          Conditions that need a person: what an upgrade left to decide, and anything found in a state the application does not
          create. A notice goes away by itself when its cause is put right. Dismissing hides one that has been read and is
          being left as it is, and records who dismissed it.
        </p>
        <Btn small onClick={() => setDep((d) => d + 1)} disabled={q.loading}>
          Refresh
        </Btn>
      </div>
      {err && <AlertBanner type="danger">{err}</AlertBanner>}
      {q.loading && <InlineLoading what="notices" />}
      {q.error && <AlertBanner type="danger">Could not load notices: {q.error}</AlertBanner>}
      {!q.loading && !q.error && list.length === 0 && (
        <div style={{ background: c.panel, border: `1px solid ${c.border}`, borderRadius: c.radiusSurface, padding: 20, color: c.textSec, fontSize: c.fontSm }}>
          Nothing needs attention. Notices appear here for the agencies you administer.
        </div>
      )}
      {ordered.map(([agencyId, g]) => (
        <section key={agencyId} aria-label={`Notices for ${g.name}`} style={{ background: c.panel, border: `1px solid ${c.border}`, borderRadius: c.radiusSurface, overflow: "hidden" }}>
          <div style={{ padding: "10px 16px", borderBottom: `1px solid ${c.border}`, fontFamily: c.sansCond, textTransform: "uppercase", letterSpacing: 0.6, fontSize: c.fontXs, color: c.textSec }}>
            {g.name} · {g.items.length}
          </div>
          {bundles(g.items).map((b, i) => {
            const first = b[0];
            const k = kindOf(first);
            const title = k?.title ?? "Notice";
            const top = { padding: "12px 16px", borderTop: i === 0 ? "none" : `1px solid ${c.borderLight}`, display: "flex", gap: 14, alignItems: "flex-start" } as const;
            const remedy = k?.to && (
              <Link to={k.to} style={{ textDecoration: "none" }} aria-label={`Open ${k.toLabel}`}>
                <Btn small>Open {k.toLabel}</Btn>
              </Link>
            );
            if (b.length === 1) {
              return (
                <div key={first.id} style={top}>
                  <div style={{ flex: 1, minWidth: 0 }}>
                    <div style={{ fontSize: c.fontBody, fontWeight: 600, color: c.text }}>{title}</div>
                    <div style={detailStyle()}>{first.detail}</div>
                    <div style={seenStyle()}>First seen {first.firstSeenAt ? fmtStampFull(first.firstSeenAt) : "—"}</div>
                  </div>
                  <div style={actions}>
                    {remedy}
                    {dismissBtn([first], `Dismiss: ${title}, ${g.name}`, "Dismiss")}
                  </div>
                </div>
              );
            }
            // Several notices of one kind: said once, counted, the rest behind
            // a disclosure. Each keeps its own detail and its own Dismiss.
            const key = `${agencyId}:${first.kind}`;
            const isOpen = open.has(key);
            const count = `${b.length} ${k?.noun ? `${k.noun}s` : "notices"}`;
            const page = Math.min(pages[key] ?? 0, Math.ceil(b.length / BUNDLE_PAGE) - 1);
            const from = page * BUNDLE_PAGE;
            return (
              <div key={key} style={{ ...top, flexDirection: "column", gap: 8 }} data-testid="notice-bundle">
                <div style={{ display: "flex", gap: 14, alignItems: "flex-start", width: "100%" }}>
                  <div style={{ flex: 1, minWidth: 0 }}>
                    <div style={{ fontSize: c.fontBody, fontWeight: 600, color: c.text, display: "flex", gap: 8, alignItems: "baseline", flexWrap: "wrap" }}>
                      {title}
                      <span style={{ fontSize: c.fontXs, fontWeight: 600, color: c.textSec, border: `1px solid ${c.border}`, borderRadius: c.radiusChip, padding: "1px 6px" }}>{count}</span>
                    </div>
                    {!isOpen && (
                      <>
                        <div style={detailStyle()}>{first.detail}</div>
                        <div style={seenStyle()}>The first of {b.length}. The others say the same of their own {k?.noun ?? "subject"}.</div>
                      </>
                    )}
                  </div>
                  <div style={actions}>
                    {remedy}
                    {dismissBtn(b, `Dismiss all ${b.length}: ${title}, ${g.name}`, `Dismiss all ${b.length}`)}
                  </div>
                </div>
                <div style={{ width: "100%" }}>
                  <Disclosure
                    title={isOpen ? `All ${b.length}` : `Show all ${b.length}`}
                    summary={isOpen ? "" : `${b.length - 1} more`}
                    tone="quiet"
                    open={isOpen}
                    onToggle={() =>
                      setOpen((prev) => {
                        const next = new Set(prev);
                        if (next.has(key)) next.delete(key);
                        else next.add(key);
                        return next;
                      })
                    }
                  >
                    {b.slice(from, from + BUNDLE_PAGE).map((n, i) => {
                      const bi = from + i;
                      return (
                      <div key={n.id} style={{ display: "flex", gap: 14, alignItems: "flex-start", padding: "8px 10px", borderTop: i === 0 ? "none" : `1px solid ${c.borderLight}` }}>
                        <div style={{ flex: 1, minWidth: 0 }}>
                          <div style={{ ...detailStyle(), marginTop: 0 }}>{n.detail}</div>
                          <div style={seenStyle()}>First seen {n.firstSeenAt ? fmtStampFull(n.firstSeenAt) : "—"}</div>
                        </div>
                        {dismissBtn([n], `Dismiss: ${title}, ${g.name}, ${bi + 1} of ${b.length}`, "Dismiss")}
                      </div>
                      );
                    })}
                    {b.length > BUNDLE_PAGE && (
                      <Pager
                        pager={{ page, pageSize: BUNDLE_PAGE, setPage: (p) => setPages((prev) => ({ ...prev, [key]: p })), setPageSize: () => {} }}
                        page={page}
                        total={b.length}
                        noun={k?.noun ? `${k.noun}s` : "notices"}
                        sizes={[BUNDLE_PAGE]}
                      />
                    )}
                  </Disclosure>
                </div>
              </div>
            );
          })}
        </section>
      ))}
    </div>
  );
}
