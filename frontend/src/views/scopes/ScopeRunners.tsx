import { useEffect, useMemo, useState } from "react";
import { api, csrfHeader, errMsg } from "../../api/client";
import { useGet, rows } from "../../hooks";
import type { components } from "../../api/schema";
import { c } from "../../theme";
import { Link } from "react-router-dom";
import { isRunnerOnly } from "../../runtypes";
import { AlertBanner, Btn, InlineLoading, Modal, fieldLabelStyle } from "../../components/ui";
import { globalAgencyName } from "../../globalName";
import { byCount, count } from "../../utils/words";
import { isReachable, runnerStatusWord } from "../runners/status";

// Scope↔runner bindings — the UI (SB band).
//
// A scope may name the runners allowed to serve it. "Only this runner reaches
// this VLAN" is a fact about where a scope's HOSTS are, so it is set here, on
// the scope, by whoever may configure the app — not on each job that happens to
// target it, which is where the runner-tag pin this replaced used to put it.
//
// Three rules shape everything in this file, and all three are the server's:
//
//   - A scope with no bound runner is unrestricted: any runner that serves its
//     agency takes its runs — an agent, or the server as the local runner.
//   - A binding outlives its runner. A runner that has been deregistered is
//     still listed, still restricts the scope, and nothing can claim the scope's
//     runs until it is replaced. That is deliberate — the alternative is a
//     confined scope quietly reopening to its whole agency — so the UI's job is
//     to make the state LOUD, never to tidy it away.
//   - Binding changes more than dispatch. It decides WHICH machines take the
//     scope's runs, and each has its own keys and its own host-key trust; a
//     job that binds an SSH key needs an agent among them. So the dialog
//     previews before it saves. (Until 2.3.0 a binding also moved jobs between
//     two executors; there is one now.)

export type BoundRunner = components["schemas"]["BoundRunner"];
type Preview = components["schemas"]["ScopeRunnersPreview"];
type RetiredPin = components["schemas"]["RetiredRunnerPin"];

/** The slice of a scope row these components read. */
export interface BindableScope {
  id?: string;
  scope: string;
  agencies?: { id: string; name: string }[];
  boundRunners?: BoundRunner[];
  // 2.5.8 SC-8: how the scope's hosts are reached.
  sshAuth?: "key" | "certificate";
}

/** The slice of a runner row these components read. */
export interface RunnerLite {
  id?: string;
  name: string;
  status?: string | null;
  agencies?: { id: string; name: string }[];
  /** "server" for the local runner; an agent otherwise. */
  kind?: string;
}


/** True when the binding names a runner that could claim work right now. */
export const canServe = (b: BoundRunner) => b.registered && b.eligible && isReachable(b.status);

/** One phrase for why a bound runner is not serving; "" when it is. */
export function boundRunnerState(b: BoundRunner): string {
  if (!b.registered) return "deregistered";
  if (!b.eligible) return "not in this scope's agency";
  if (!isReachable(b.status)) return runnerStatusWord(b.status);
  return "";
}

/** The scope's agency by name ("Global" for one with none listed: where every scope without another agency is). */
export function scopePoolName(scope: BindableScope): string {
  const names = (scope.agencies ?? []).map((a) => a.name);
  return names.length === 0 ? globalAgencyName() : names.join(", ");
}

// A runner is eligible for a scope by the claim query's agency rule: it serves
// one of the scope's agencies (Global is one, since 2.3.0, and a scope with no
// other agency is in it). The server enforces it on save; this copy only
// decides what the picker offers, so an ineligible runner is shown disabled
// with the reason instead of being offered and then refused. A scope that
// lists no agency at all is damage, and no runner is eligible for it.
function eligibleFor(scope: BindableScope, runner: RunnerLite): boolean {
  const scopeAgencies = new Set((scope.agencies ?? []).map((a) => a.id));
  return (runner.agencies ?? []).some((a) => scopeAgencies.has(a.id));
}

const chip = (tone: "plain" | "warning"): React.CSSProperties => ({
  display: "inline-flex",
  alignItems: "center",
  gap: 6,
  padding: "2px 8px",
  borderRadius: c.radiusChip,
  fontSize: c.fontXs,
  fontFamily: c.mono,
  background: tone === "warning" ? c.warningBg : c.panel2,
  border: `1px solid ${tone === "warning" ? c.warning : c.border}`,
  color: c.text,
  whiteSpace: "nowrap",
});

// BoundRunnersCell is the catalog column. It answers one question at a glance —
// is this scope confined, and is anyone home — and leaves the detail to the row.
export function BoundRunnersCell({ bound }: { bound?: BoundRunner[] }) {
  const list = bound ?? [];
  if (list.length === 0) {
    return (
      <span
        title="Not bound — any runner eligible for this scope's agency may run its jobs."
        style={{ color: c.textSec, fontSize: c.fontXs, fontStyle: "italic", cursor: "help" }}
      >
        any eligible
      </span>
    );
  }
  const serving = list.filter(canServe).length;
  const label = list.length === 1 ? list[0].name : `${list[0].name} +${list.length - 1}`;
  const title =
    serving === 0
      ? `Bound to ${list.map((b) => b.name).join(", ")}, and none can claim work right now — this scope's runs are waiting.`
      : `Bound to ${list.map((b) => b.name).join(", ")} — ${serving} of ${list.length} able to claim work.`;
  return (
    <span title={title} style={{ display: "inline-flex", alignItems: "center", gap: 6, maxWidth: "100%" }}>
      {serving === 0 && (
        <span aria-label="No bound runner can claim work" style={{ color: c.warning, fontSize: c.fontSm }}>
          ⚠
        </span>
      )}
      <span style={{ ...chip(serving === 0 ? "warning" : "plain"), overflow: "hidden", textOverflow: "ellipsis" }}>{label}</span>
    </span>
  );
}

// ScopeRunnersField is the expanded-row section: what the scope is bound to, in
// words, and the way in to change it. Read-only for a caller who cannot
// configure the app, like every other scope write in this view.
export function ScopeRunnersField({
  scope,
  canEdit,
  onSaved,
  showEdit = true,
}: {
  scope: BindableScope;
  canEdit: boolean;
  onSaved: (message: string) => void;
  /** False where the caller offers Bind / Change itself (the Scopes panel's summary). */
  showEdit?: boolean;
}) {
  const [editing, setEditing] = useState(false);
  const [replacing, setReplacing] = useState<BoundRunner | null>(null);
  const bound = scope.boundRunners ?? [];
  const serving = bound.filter(canServe).length;

  return (
    <div style={{ marginTop: showEdit ? 12 : 0 }}>
      <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
        <span style={fieldLabelStyle("0")}>
          Runners{bound.length ? ` (${bound.length})` : ""}
        </span>
        {bound.length === 0 ? (
          <span style={{ color: c.textSec, fontSize: c.fontSm }}>
            Not bound — any runner that serves {scopePoolName(scope)} may take this scope's runs: its agents, and the
            local runner where it belongs to that agency.
          </span>
        ) : (
          bound.map((b) => {
            const state = boundRunnerState(b);
            return (
              <span key={b.runnerId} style={chip(state ? "warning" : "plain")}>
                {b.name}
                {state && <span style={{ color: c.warning, fontFamily: c.sans }}>· {state}</span>}
                {canEdit && !b.registered && (
                  <button
                    onClick={() => setReplacing(b)}
                    title="Hand this runner's scopes to another runner"
                    style={{ background: "none", border: "none", padding: 0, margin: 0, color: c.primary, cursor: "pointer", fontSize: c.fontXs, fontFamily: c.sans, textDecoration: "underline" }}
                  >
                    replace
                  </button>
                )}
              </span>
            );
          })
        )}
        {showEdit && canEdit && scope.id != null && (
          <Btn small onClick={() => setEditing(true)}>
            {bound.length === 0 ? "Bind runners…" : "Change…"}
          </Btn>
        )}
      </div>
      {bound.length > 0 && (
        <div style={{ marginTop: 6, fontSize: c.fontSm, color: serving === 0 ? c.warning : c.textSec }}>
          {serving === 0 ? (
            <>
              ⚠ No bound runner can claim work right now, so this scope's runs are waiting. A binding is kept when its
              runner goes away — on purpose, so the scope does not quietly reopen to every runner that serves {scopePoolName(scope)}.
            </>
          ) : (
            <>Only these runners take this scope's runs.</>
          )}
        </div>
      )}
      {editing && scope.id != null && (
        <ScopeRunnersDialog
          scope={scope}
          onClose={() => setEditing(false)}
          onSaved={(message) => {
            setEditing(false);
            onSaved(message);
          }}
        />
      )}
      {replacing && (
        <ReplaceRunnerDialog
          from={{ id: replacing.runnerId, name: replacing.name }}
          onClose={() => setReplacing(null)}
          onDone={(message) => {
            setReplacing(null);
            onSaved(message);
          }}
        />
      )}
    </div>
  );
}


function JobNames({ jobs }: { jobs: { name: string }[] }) {
  const shown = jobs.slice(0, 6).map((j) => j.name);
  const more = jobs.length - shown.length;
  return (
    <span style={{ fontFamily: c.mono, fontSize: c.fontXs }}>
      {shown.join(", ")}
      {more > 0 ? ` +${more} more` : ""}
    </span>
  );
}

// PreviewPanel renders what the server says the save would do. Every line is a
// consequence the form cannot show on its own; a save with none of them says so
// rather than leaving the panel empty.
function PreviewPanel({ preview, selectedCount }: { preview: Preview; selectedCount: number }) {
  const lines: { tone: "info" | "warning"; node: React.ReactNode }[] = [];
  const who = (rs: Preview["runnersLosing"]) =>
    rs.map((r) => (r.local ? `${r.name} (this server)` : r.name)).join(", ");
  if (preview.runnersLosing.length > 0) {
    lines.push({
      tone: "warning",
      node: (
        <>
          <strong>{count(preview.runnersLosing.length, "runner")}</strong> will stop taking this scope's runs:{" "}
          {who(preview.runnersLosing)}. Runs they would have taken wait for the runners that remain.
        </>
      ),
    });
  }
  if (preview.runnersGaining.length > 0) {
    lines.push({
      tone: "info",
      node: (
        <>
          <strong>{count(preview.runnersGaining.length, "runner")}</strong> will start taking this scope's runs:{" "}
          {who(preview.runnersGaining)} — each with its own keys and its own trusted host keys.
        </>
      ),
    });
  }
  if (preview.jobsNeedingAgent.length > 0) {
    lines.push({
      tone: "warning",
      node: (
        <>
          <strong>{count(preview.jobsNeedingAgent.length, "job")}</strong> {byCount(preview.jobsNeedingAgent.length, "binds", "bind")} an
          SSH key, and no agent will serve this scope. Only an agent can deliver a key file, so{" "}
          {byCount(preview.jobsNeedingAgent.length, "its", "their")} runs will be refused: <JobNames jobs={preview.jobsNeedingAgent} />
        </>
      ),
    });
  }
  for (const r of preview.runners) {
    if (!r.registered) {
      lines.push({ tone: "warning", node: <><strong>{r.name}</strong> is no longer registered and cannot claim work.</> });
      continue;
    }
    if (!r.eligible) {
      lines.push({ tone: "warning", node: <><strong>{r.name}</strong> is not in this scope's agency; the save will be refused.</> });
      continue;
    }
    if (r.missingRunTypes.length > 0) {
      lines.push({
        tone: "warning",
        node: (
          <>
            <strong>{r.name}</strong> cannot run {r.missingRunTypes.join(", ")} jobs, which this scope has.
          </>
        ),
      });
    }
    if (preview.jobsNeedingInjection > 0 && !r.allowsSecretInjection) {
      lines.push({
        tone: "warning",
        node: (
          <>
            <strong>{r.name}</strong> may not receive secrets, and {count(preview.jobsNeedingInjection, "job")} on this
            scope {byCount(preview.jobsNeedingInjection, "binds", "bind")} one — enable secret injection on the runner.
          </>
        ),
      });
    }
    // Which runner takes a run decides whose host-key trust applies: an agent
    // trusts the hosts in its own reviewed known_hosts.
    if (r.hostsWithoutKey > 0) {
      lines.push({
        tone: "warning",
        node: (
          <>
            <strong>{r.name}</strong> does not yet trust {r.hostsWithoutKey} of this scope's {count(preview.scopeHosts, "host")}. Its runs
            on {byCount(r.hostsWithoutKey, "that host", "those hosts")} fail at the first connection until you scan the scope from
            that runner and approve the keys.
          </>
        ),
      });
    }
  }
  if (preview.willBeBound && preview.runners.length === 1 && preview.runners[0].registered) {
    lines.push({
      tone: "info",
      node: <>One runner serves this scope: if it is offline, the scope's runs wait. Binding a second removes that.</>,
    });
  }

  return (
    <div aria-live="polite" style={{ marginTop: 14 }}>
      <div style={{ fontFamily: c.sansCond, textTransform: "uppercase", fontSize: c.fontXs, letterSpacing: 0.5, color: c.textSec, marginBottom: 6 }}>
        What saving will change
      </div>
      {lines.length === 0 ? (
        <div style={{ fontSize: c.fontSm, color: c.textSec }}>
          {selectedCount === 0 && !preview.currentlyBound
            ? "Nothing — the scope stays unbound."
            : "The same runners take this scope's runs, and every chosen runner can serve what runs on it."}
        </div>
      ) : (
        <ul style={{ margin: 0, padding: 0, listStyle: "none", display: "grid", gap: 6 }}>
          {lines.map((l, i) => (
            <li key={i} style={{ fontSize: c.fontSm, color: c.text, paddingLeft: 10, borderLeft: `3px solid ${l.tone === "warning" ? c.warning : c.info}` }}>
              {l.node}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

// ScopeRunnersDialog edits a scope's bound-runner set. The set is a full
// replace, so the dialog starts from what is bound today — ghosts included,
// since unticking one is how it is removed — and Save is disabled until the
// preview for the CURRENT selection has arrived: the point of the preview is
// that it is read before the change, not after.
export function ScopeRunnersDialog({
  scope,
  onClose,
  onSaved,
}: {
  scope: BindableScope;
  onClose: () => void;
  onSaved: (message: string) => void;
}) {
  const runnersQ = useGet<unknown>(() => api.GET("/runners"), []);
  const fleet = rows<RunnerLite>(runnersQ.data);
  const bound = scope.boundRunners ?? [];
  const initial = useMemo(() => bound.map((b) => b.runnerId).sort(), [bound]);
  const [selected, setSelected] = useState<string[]>(initial);
  const [preview, setPreview] = useState<{ key: string; data: Preview } | null>(null);
  const [previewErr, setPreviewErr] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [saveErr, setSaveErr] = useState<string | null>(null);

  const selKey = [...selected].sort().join("|");
  const dirty = selKey !== initial.join("|");

  // Preview every selection, latest wins. A stale answer for an earlier
  // selection is dropped by its key rather than shown against this one.
  useEffect(() => {
    let live = true;
    setPreviewErr(null);
    api
      .POST("/scopes/{scopeId}/runners/preview", {
        params: { path: { scopeId: scope.id! }, header: csrfHeader },
        body: { runnerIds: selected },
      })
      .then(({ data, error }) => {
        if (!live) return;
        if (error || !data) setPreviewErr(error ? errMsg(error) : "no preview returned");
        else setPreview({ key: selKey, data: data as Preview });
      });
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selKey, scope.id]);

  const toggle = (id: string) =>
    setSelected((cur) => (cur.includes(id) ? cur.filter((x) => x !== id) : [...cur, id]));

  // Rows: every registered runner, plus any binding whose runner is gone. The
  // ghosts come first — they are the reason someone opened this dialog.
  const fleetIds = new Set(fleet.map((r) => String(r.id)));
  const ghosts = bound.filter((b) => !fleetIds.has(b.runnerId));
  const eligible = fleet.filter((r) => eligibleFor(scope, r) || initial.includes(String(r.id)));
  const ineligible = fleet.filter((r) => !eligibleFor(scope, r) && !initial.includes(String(r.id)));

  const save = async () => {
    setBusy(true);
    setSaveErr(null);
    const { error } = await api.PUT("/scopes/{scopeId}/runners", {
      params: { path: { scopeId: scope.id! }, header: csrfHeader },
      body: { runnerIds: selected },
    });
    setBusy(false);
    if (error) {
      setSaveErr(errMsg(error));
      return;
    }
    onSaved(selected.length === 0 ? `Binding removed: ${scope.scope}` : `Runners bound: ${scope.scope}`);
  };

  const previewReady = preview?.key === selKey && !previewErr;
  const row = (id: string, name: string, note: string, opts: { disabled?: boolean; warn?: boolean }) => (
    <label
      key={id}
      title={opts.disabled ? note : undefined}
      style={{
        display: "flex",
        alignItems: "center",
        gap: 10,
        padding: "7px 10px",
        borderBottom: `1px solid ${c.borderLight}`,
        cursor: opts.disabled ? "not-allowed" : "pointer",
        opacity: opts.disabled ? 0.6 : 1,
      }}
    >
      <input type="checkbox" checked={selected.includes(id)} disabled={opts.disabled || busy} onChange={() => toggle(id)} />
      <span style={{ fontFamily: c.mono, fontSize: c.fontSm, color: c.text }}>{name}</span>
      <span style={{ marginLeft: "auto", fontSize: c.fontXs, color: opts.warn ? c.warning : c.textSec }}>{note}</span>
    </label>
  );

  return (
    <Modal
      title={`Runners for ${scope.scope}`}
      onClose={onClose}
      footer={
        <div style={{ display: "flex", alignItems: "center", gap: 10, justifyContent: "flex-end", flexWrap: "wrap" }}>
          {saveErr && <span role="alert" style={{ color: c.danger, fontSize: c.fontSm, marginRight: "auto" }}>{saveErr}</span>}
          <Btn onClick={onClose} disabled={busy}>
            Cancel
          </Btn>
          <Btn
            primary
            onClick={save}
            disabled={busy || !dirty || !previewReady}
            title={!dirty ? "Nothing changed" : !previewReady ? "Waiting for the preview of this selection" : undefined}
          >
            {busy ? "Saving…" : selected.length === 0 ? "Remove binding" : `Bind ${count(selected.length, "runner")}`}
          </Btn>
        </div>
      }
    >
      <p style={{ margin: "0 0 12px", fontSize: c.fontSm, color: c.textSec }}>
        Choose the runners that can reach this scope's hosts. With none chosen, any runner that serves {scopePoolName(scope)} may
        run its jobs. Runs already queued follow the change.
      </p>
      {runnersQ.loading ? (
        <InlineLoading what="runners" />
      ) : (
        <div style={{ border: `1px solid ${c.border}`, borderRadius: c.radiusSurface, overflow: "hidden" }}>
          {ghosts.map((g) => row(g.runnerId, g.name, "deregistered — untick to remove", { warn: true }))}
          {eligible.map((r) =>
            row(String(r.id), r.name, runnerStatusWord(r.status), { warn: !isReachable(r.status) }),
          )}
          {ineligible.map((r) =>
            row(
              String(r.id),
              r.name,
              `does not serve ${scopePoolName(scope)}`,
              { disabled: true },
            ),
          )}
          {ghosts.length + eligible.length + ineligible.length === 0 && (
            <div style={{ padding: 12, fontSize: c.fontSm, color: c.textSec }}>No runners are registered.</div>
          )}
        </div>
      )}
      {previewErr ? (
        <div role="alert" style={{ marginTop: 14, fontSize: c.fontSm, color: c.danger }}>
          Could not preview this change: {previewErr}
        </div>
      ) : previewReady ? (
        <PreviewPanel preview={preview!.data} selectedCount={selected.length} />
      ) : (
        <div style={{ marginTop: 14 }}>
          <InlineLoading what="the effect of this change" />
        </div>
      )}
    </Modal>
  );
}

// ReplaceRunnerDialog hands every scope one runner is bound to over to another,
// in one step — "this host was replaced". The runner being replaced is usually
// deregistered already, which is why it arrives as an id and a name and not as
// a row from the fleet.
export function ReplaceRunnerDialog({
  from,
  onClose,
  onDone,
}: {
  from: { id: string; name: string };
  onClose: () => void;
  /** `to` is the runner that took over, so the caller can offer the next step. */
  onDone: (message: string, to: { id: string; name: string }) => void;
}) {
  const runnersQ = useGet<unknown>(() => api.GET("/runners"), []);
  const candidates = rows<RunnerLite>(runnersQ.data).filter((r) => String(r.id) !== from.id);
  const [to, setTo] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  const replace = async () => {
    setBusy(true);
    setErr(null);
    const { data, error } = await api.POST("/scope-runners/replace", {
      params: { header: csrfHeader },
      body: { fromRunnerId: from.id, toRunnerId: to },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    const scopes = (data as { scopes?: string[] } | undefined)?.scopes ?? [];
    const toName = candidates.find((r) => String(r.id) === to)?.name ?? to;
    onDone(`${toName} now serves ${scopes.length === 0 ? "the scopes" : scopes.join(", ")} in place of ${from.name}`, { id: to, name: toName });
  };

  return (
    <Modal
      title={`Replace ${from.name}`}
      onClose={onClose}
      footer={
        <div style={{ display: "flex", alignItems: "center", gap: 10, justifyContent: "flex-end", flexWrap: "wrap" }}>
          {err && <span role="alert" style={{ color: c.danger, fontSize: c.fontSm, marginRight: "auto" }}>{err}</span>}
          <Btn onClick={onClose} disabled={busy}>
            Cancel
          </Btn>
          <Btn primary onClick={replace} disabled={busy || to === ""}>
            {busy ? "Replacing…" : "Replace"}
          </Btn>
        </div>
      }
    >
      <p style={{ margin: "0 0 12px", fontSize: c.fontSm, color: c.textSec }}>
        Every scope bound to <strong>{from.name}</strong> will be bound to the runner you choose instead, in one step.
        The replacement must be eligible for each of those scopes' agencies; if it is not for any one of them, nothing
        changes and the scopes in the way are named.
      </p>
      {/* 2.5.8 SC-25: what else the handover carries, to confirm after. */}
      <p style={{ margin: "0 0 12px", fontSize: c.fontSm, color: c.textSec }}>
        {from.name}'s SSH certificate grants move with the scopes, and so do its certificate source addresses when the
        replacement has none. Confirm the addresses on the replacement's row afterwards: if it reaches the hosts from
        another address, every certificate it is issued is refused.
      </p>
      {runnersQ.loading ? (
        <InlineLoading what="runners" />
      ) : (
        <label style={{ display: "grid", gap: 6, fontSize: c.fontSm, color: c.textSec }}>
          Replacement runner
          <select
            value={to}
            onChange={(e) => setTo(e.target.value)}
            disabled={busy}
            style={{ fontSize: c.fontSm, padding: "6px 8px", borderRadius: c.radiusChip, background: c.panelInput, color: c.text, border: `1px solid ${c.borderStrong}` }}
          >
            <option value="">Choose a runner…</option>
            {candidates.map((r) => (
              <option key={String(r.id)} value={String(r.id)}>
                {r.name}
                {isReachable(r.status) ? "" : ` (${runnerStatusWord(r.status)})`}
              </option>
            ))}
          </select>
        </label>
      )}
    </Modal>
  );
}

// BindingNotices says, on the Scopes page, how many jobs lost the confinement a
// runner tag used to give them: the runner pins that could not be turned into a
// scope binding — by the upgrade, or by a Git job still carrying `runner_tag`
// on a scope nobody bound. Each of those jobs USED to be confined to particular
// runners and is not any more, which is the one thing that change must not let
// happen quietly.
//
// It is a pointer since 2.3.0 (LR-85): the list itself, with why each pin could
// not be converted and the dismissal, is in the Notices inbox, which is where
// every standing condition is read. This banner stays because the remedy is
// made here, by binding the scope's runners; a notice disappears by itself when
// its scope is bound.
export function BindingNotices({ dep }: { dep: number; onChanged?: () => void }) {
  const q = useGet<unknown>(() => api.GET("/scope-binding-notices"), [dep]);
  const notices = rows<RetiredPin>(q.data);
  if (notices.length === 0) return null;
  const scopes = [...new Set(notices.map((n) => n.scope || "").filter(Boolean))].sort();
  return (
    <AlertBanner type="warning">
      <span>
        <strong>{count(notices.length, "job")}</strong> used to be confined to particular runners by a runner tag and{" "}
        {byCount(notices.length, "is", "are")} not any more
        {scopes.length > 0 ? (
          <>
            {" "}
            (scope{byCount(scopes.length, "", "s")} <span style={{ fontFamily: c.mono }}>{scopes.join(", ")}</span>)
          </>
        ) : null}
        . Bind the scope's runners below to confine {byCount(notices.length, "it", "them")} again.{" "}
        <Link to="/notices" style={{ color: c.primary }}>
          Review in Notices
        </Link>
      </span>
    </AlertBanner>
  );
}

// UnboundHostKeysNote is what the expanded row of a scope with NO bound runner
// says about host keys (2.3.2). The coverage table needs a fixed set of runners
// and so shows nothing there, which left an agency's administrator with runs
// failing host_key_unverified on the local runner and no word on the page about
// who can approve its keys: the local runner is Global's, and a guest decides
// nothing on it (LR-63). Like RunsOn it STATES the claim rule and the host-key
// rule, so it must stay true to both.
export function UnboundHostKeysNote() {
  return (
    <div style={{ fontSize: c.fontSm, color: c.textSec, lineHeight: 1.5, maxWidth: 760 }}>
      No runner is named for this scope, so any runner that serves its agency may take its jobs, and each connects only
      to hosts whose key was approved <strong>for that runner</strong>. An agent's keys are reviewed on the agent:{" "}
      <Link to="/runners" style={{ color: c.primary }}>
        Runners
      </Link>{" "}
      → the agent → Trusted host keys. The local runner (this server, where it is switched on) belongs to the agency a
      global administrator chooses in Settings → Local runner: <strong>that agency&rsquo;s administrators approve its
      host keys</strong>, and{" "}
      <Link to="/notices" style={{ color: c.primary }}>
        Notices
      </Link>{" "}
      lists the hosts it has none for. Binding this scope to the agency's own agents keeps its jobs off the local
      runner.
    </div>
  );
}

/** Where a job runs when its scope is bound to no runner: the default, in words. */
export function runsAnywhereWords(scope?: string | null, runType?: string | null): string {
  return `Any ${isRunnerOnly(runType) ? "agent" : "runner"} that serves ${scope ? "its scope" : "the job's agency"}`;
}

// RunsOn is the job detail's answer to "where does this run": the bound runners
// when the job's scope has any, each with the reason it is not serving if it is
// not, and otherwise the plain statement that any eligible runner may take it.
export function RunsOn({
  bound,
  scope,
  runType,
  certificate,
}: {
  bound: BoundRunner[];
  scope?: string | null;
  runType?: string | null;
  /** 2.5.8 SC6d: the scope logs in with SSH certificates (a Terraform run never logs in over SSH). */
  certificate?: boolean;
}) {
  const cert = !!certificate && runType !== "terraform";
  if (bound.length === 0 && cert) {
    return (
      <span
        style={{ color: c.textSec }}
        title="The scope logs in with SSH certificates: an agent that serves it, declares the ssh-certificates feature and holds a certificate grant for it (for the run's login) takes the run. The local runner does not."
      >
        Any agent with a certificate grant on its scope
      </span>
    );
  }
  if (bound.length === 0) {
    // Not a list of runners: who is eligible is decided at the claim (agency,
    // capability, injection, key bindings), and no route gives a reader that
    // answer for a scope. What can be said of every job is the rule: ansible
    // and terraform need an agent's toolchain; a shell job is any runner's. The
    // finer print is in the tooltip, because it is not true of every shell job
    // (one that binds an SSH key is an agent's only, and since 2.5.7 RK-17 only
    // one that may be handed the key — the field below says so).
    const agent = isRunnerOnly(runType);
    return (
      <span
        style={{ color: c.textSec }}
        title={
          agent
            ? "This run type needs the local toolchain, which only an agent has."
            : "An agent, or the local runner (this server) where it is switched on and belongs to the agency. A job that binds an SSH key is taken by an agent only, and only by one that may be handed the key: a restricted key's assigned runners (Env Vars → SSH Keys)."
        }
      >
        {runsAnywhereWords(scope, runType)}
      </span>
    );
  }
  return (
    <span style={{ display: "inline-flex", gap: 6, flexWrap: "wrap", alignItems: "center" }}>
      {bound.map((b) => {
        const state = boundRunnerState(b);
        return (
          <span key={b.runnerId} style={chip(state ? "warning" : "plain")}>
            {b.name}
            {state && <span style={{ color: c.warning, fontFamily: c.sans }}>· {state}</span>}
          </span>
        );
      })}
      {scope && <span style={{ color: c.textSec, fontSize: c.fontXs }}>bound to scope {scope}</span>}
      {cert && <span style={{ color: c.textSec, fontSize: c.fontXs }}>· with a certificate grant for it</span>}
    </span>
  );
}

// useBoundRunners answers "which runners is this scope bound to" for views that
// hold only a scope NAME — the job detail and the Run dialog. It reads the same
// GET /scopes every scope picker already uses, so it shows nothing a caller who
// can see the scope could not already see. An empty name, an unknown one, and a
// scope with no binding all yield []. `known` is false until the scopes were
// read: until then (and after a failure, `error`) [] means nothing.
export function useBoundRunners(scope: string | null | undefined): {
  bound: BoundRunner[];
  certificate: boolean;
  known: boolean;
  error: string | null;
} {
  const q = useGet<unknown>(() => api.GET("/scopes"), []);
  const row = useMemo(() => (scope ? rows<BindableScope>(q.data).find((s) => s.scope === scope) : undefined), [q.data, scope]);
  const bound = useMemo(() => row?.boundRunners ?? [], [row]);
  // 2.5.8 SC6d: a certificate scope's run is an agent's with a grant for it.
  return { bound, certificate: row?.sshAuth === "certificate", known: q.data != null, error: q.data == null ? q.error : null };
}
