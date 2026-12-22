import { Fragment, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import type { components } from "../../api/schema";
import { useGet, rows, useColumnWidths, useTableSort } from "../../hooks";
import { ColumnsMenu, TableHead, renderCells, useTableColumns } from "../../components/table";
import { type SortColumn } from "../../utils/sort";
import { c } from "../../theme";
import { DetailCell, ExpandChevron, SkeletonRows } from "../../components/ui";
import { GLOBAL_AGENCY, agenciesFor, useMyAccess, type AgencyRef } from "../../api/access";
import { useAgencyOptional } from "../../agency";
import { Btn, Card, StatusBadge, csrfHeader, errMsg, inputStyle } from "./ui";
import { globalAgencyName } from "../../globalName";
import { useInCentral } from "../../components/CentralRunsNothing";
import { MoveAgency } from "../envvars/MoveAgency";
import {
  COLLAPSE_SECTIONS_OVER,
  NO_FILTERS,
  NO_KEY,
  filtersSet,
  groupByScope,
  keyName,
  matchesHost,
  statusBucket,
  type HostFilters,
  type OriginFilter,
  type StatusBucket,
} from "./sshTargets/organize";
import { fmtStamp } from "../../utils/datetime";
import { agencyLabel } from "../../globalName";

type SshHost = components["schemas"]["SshHost"];
type SshHostInput = components["schemas"]["SshHostInput"];
type Credential = components["schemas"]["SshCredential"];

interface HostForm {
  hostname: string;
  address: string;
  port: number;
  os: "Linux" | "Windows";
  authKeyEnvVar: string;
  authCredentialId: string;
  user: string;
  /** The agency that owns a hand-written record (LR-69). Chosen on Add; fixed afterwards. */
  ownerAgency: string;
}

const EMPTY_HOST: HostForm = { hostname: "", address: "", port: 22, os: "Linux", authKeyEnvVar: "", authCredentialId: "", user: "", ownerAgency: "" };

function hostToForm(h: SshHost): HostForm {
  return {
    hostname: h.hostname,
    address: h.address ?? "",
    port: h.port ?? 22,
    os: h.os ?? "Linux",
    authKeyEnvVar: h.authKeyEnvVar ?? "",
    authCredentialId: h.authCredentialId ?? "",
    user: h.user ?? "",
    ownerAgency: h.ownerAgency ?? "",
  };
}

// The owner is sent when a record is CREATED. An edit leaves it out: giving a
// record to another agency is a move, and this form does not make one.
function hostToInput(f: HostForm, withOwner = false): SshHostInput {
  return {
    ...(withOwner && f.ownerAgency ? { ownerAgency: f.ownerAgency } : {}),
    hostname: f.hostname,
    address: f.address,
    port: f.port,
    os: f.os,
    authKeyEnvVar: f.authKeyEnvVar,
    // An FK column: empty MUST be null, never "" (no credential has id "").
    authCredentialId: f.authCredentialId || null,
    user: f.user,
  };
}

const smallInput = (extra?: React.CSSProperties): React.CSSProperties => ({ ...inputStyle(), fontSize: c.fontSm, padding: "5px 8px", ...extra });

// shortFp trims a SHA256:… fingerprint to a compact tail for the table cell; the
// full value stays in the title for out-of-band comparison.
function shortFp(fp?: string): string {
  if (!fp) return "";
  const body = fp.replace(/^SHA256:/, "");
  return body.length > 12 ? "…" + body.slice(-12) : body;
}

// HostKeyBadge shows the host key the LOCAL RUNNER trusts for a target's
// address (FU-1; 2.3.0). The server connects only to a host with a
// key an operator approved for the local runner — it captures nothing on first
// connect any more — so this is the answer to "can the server reach this host":
// approved ⇒ green lock + short fingerprint (hover for the full SHA256 to
// compare out-of-band); none ⇒ amber, with where the key is approved. An agent
// has its own trusted keys (Runners → the runner → Host keys); this badge says
// nothing about them.
function HostKeyBadge({ pinned, fingerprint, keyType }: { pinned?: boolean; fingerprint?: string; keyType?: string }) {
  if (pinned) {
    return (
      <span
        title={`The local runner trusts this host key${keyType ? ` (${keyType})` : ""}. Compare this fingerprint out-of-band:\n${fingerprint ?? "(unparseable)"}`}
        style={{ display: "inline-flex", alignItems: "center", gap: 4, fontSize: c.fontXs, color: c.success, fontFamily: c.mono }}
      >
        <span aria-hidden>🔒</span>
        {fingerprint ? shortFp(fingerprint) : "approved"}
      </span>
    );
  }
  return (
    <span
      title={
        "No host key is approved for the local runner at this address, so the server will not connect to it: a run it takes fails for this host (host_key_unverified). " +
        "Scan the host and approve its key under Runners → Local runner → Host keys. Nothing is captured on first connect."
      }
      style={{ fontSize: c.fontXs, color: c.warning }}
    >
      ⚠ no approved key
    </span>
  );
}

// KeyPicker chooses how a host record's key is resolved. Two permanent,
// coequal mechanisms (SK.17): a first-class **SSH key credential** (preferred for
// app-managed hosts the in-app executor dials) OR a key **by name** — required for
// runner-executed hosts (the runner agent resolves the name to a key it holds
// locally; credential material never crosses the wire) and for inventory/git-
// imported hosts (which name keys in their Ansible vars). Selecting one clears the
// other; an empty selection sends neither.
function KeyPicker({
  credentialId,
  keyEnvVar,
  set,
  creds,
}: {
  credentialId: string;
  keyEnvVar: string;
  set: (p: { authCredentialId?: string; authKeyEnvVar?: string }) => void;
  creds: Credential[];
}) {
  const BY_NAME = "__byname__";
  const sel = credentialId ? credentialId : keyEnvVar ? BY_NAME : "";
  return (
    <span style={{ display: "inline-flex", gap: 6, alignItems: "center" }}>
      <select
        value={sel}
        onChange={(e) => {
          const v = e.target.value;
          if (v === BY_NAME) set({ authCredentialId: "", authKeyEnvVar: keyEnvVar || "" });
          else if (v === "") set({ authCredentialId: "", authKeyEnvVar: "" });
          else set({ authCredentialId: v, authKeyEnvVar: "" });
        }}
        style={smallInput({ cursor: "pointer", width: 165 })}
        title="SSH key: a credential (Env Vars → SSH Keys), or a key resolved by name (runner / inventory hosts)"
      >
        <option value="">— No key —</option>
        {creds.map((cr) => (
          <option key={cr.id} value={cr.id}>
            {cr.label}
            {cr.keyType ? ` · ${cr.keyType}` : ""}
          </option>
        ))}
        <option value={BY_NAME}>Key by name (runner / inventory)…</option>
      </select>
      {sel === BY_NAME && (
        <input
          value={keyEnvVar}
          onChange={(e) => set({ authKeyEnvVar: e.target.value })}
          placeholder="SSH_KEY_ENV_VAR"
          style={smallInput({ width: 130, fontFamily: c.mono, fontSize: c.fontXs })}
        />
      )}
    </span>
  );
}

// Default column widths (px) for table-layout:fixed (V1.1-7). Stored overrides
// come from useColumnWidths. One entry per column — resizable and fixed alike.
const HOST_COL_W: Record<string, number> = {
  hostname: 160,
  address: 150,
  os: 70,
  authKey: 150,
  user: 90,
  owner: 110,
  status: 100,
  lastChecked: 130,
  actions: 200,
};

// The registry's two views (ST-O, 2026-12-15): the flat list, or a section per
// scope the records were imported for. By scope is the default (the owner,
// Q1); the choice is remembered per browser, and a failed read or write
// (private browsing) falls back to it.
type HostView = "list" | "scope";
export const SSH_TARGETS_VIEW_KEY = "am_ssh_targets_view";
function readHostView(): HostView {
  try {
    return localStorage.getItem(SSH_TARGETS_VIEW_KEY) === "list" ? "list" : "scope";
  } catch {
    return "scope";
  }
}
function storeHostView(v: HostView) {
  try {
    localStorage.setItem(SSH_TARGETS_VIEW_KEY, v);
  } catch {
    /* the choice holds for this page */
  }
}

// Status rank (the sorting-update plan §3.2): worst first when ascending, per
// TS-Q5. `reachable` and `verified` share a rank ON PURPOSE — v0.55.8 gave the
// two good outcomes equal weight — so the tiebreak falls through to text order.
// A status outside the map (or missing) sorts last automatically.
const SSH_STATUS_RANK: Record<string, number> = { cred_error: 0, conn_error: 0, unverified: 1, reachable: 2, verified: 2 };

// CO-4 — this file's own sortableTh / sortableResizableTh pair is gone. They
// were a THIRD copy of the same two closures (the comment above them named
// ExecutionsTab as the source), which is precisely the drift <TableHead> exists
// to end.

// `canWrite` — the caller is a global administrator for configureApp.
//
// A hand-written host record belongs to ONE agency (v2.3.0, LR-69): its
// administrators create and change it, and Global's are a global
// administrator's. Until 2.3.0 it was a global administrator's alone, since it
// had no owner. (Bastions were the other such record until 2.6.0 removed
// them.) So:
//
//   - "+ Add" asks whose the record is, offering the agencies the caller
//     administers (Global too, for a global administrator);
//   - a record another agency owns has its actions disabled, with whose it is;
//   - a host IMPORTED for a scope follows that scope's gate, which the server
//     judges; this view does not guess, and its actions stay live.
export function SshTargetsSection({ canWrite }: { canWrite: boolean }) {
  const inCentral = useInCentral(); // 2.5.3 CA-12: Central has no create actions
  // LR-69 (v2.3.0) — a hand-written host record belongs to ONE agency. Its administrators create and change them; Global's are a global
  // administrator's. `owners` is what this caller may create a record for:
  // never Central, which owns none since 2.5.3 (CA-1, CA-14). A global
  // administrator still changes what Central holds from before, to move it out.
  const access = useMyAccess();
  const catalogQ = useGet<unknown>(() => api.GET("/agencies"), []);
  const catalog = rows<{ id: string; name: string }>(catalogQ.data);
  const owners: AgencyRef[] = canWrite
    ? catalog.filter((a) => a.id !== GLOBAL_AGENCY)
    : agenciesFor(access ?? null, "configureApp");
  const mine = new Set([...owners.map((a) => a.id), ...(canWrite ? [GLOBAL_AGENCY] : [])]);
  // The agency the person works in, where a new record is created (below).
  const ag = useAgencyOptional();
  const here: AgencyRef | null = ag ? { id: ag.agency, name: ag.agencyName } : null;
  // Whether the caller's agencies are KNOWN. While /me/access is loading, or
  // if it cannot be read, nothing here claims a record is somebody else's or
  // that there is no agency to create one for: the controls stay live and the
  // server decides, as it does on the Runners page.
  const known = canWrite || access != null;
  const ownerName = (id?: string | null, name?: string | null) =>
    agencyLabel(id, name || owners.find((a) => a.id === id)?.name || catalog.find((a) => a.id === id)?.name);
  // Why "+ Add" is disabled: the caller administers no agency to create one for.
  const addWhy =
    known && owners.length === 0
      ? "You do not administer an agency, so there is none to create this for."
      : known && here && !mine.has(here.id)
        ? `You do not administer ${here.name}: switch to an agency you administer to add one there.`
        : "";
  // Why a record's actions are disabled: it is another owner's. A caller on an
  // older server (no owner on the row) is not second-guessed: the server decides.
  const ownedWhy = (owner: string | undefined | null, name: string | undefined | null, what: string): string => {
    if (!known || !owner || mine.has(owner)) return "";
    return owner === GLOBAL_AGENCY
      ? `This ${what} is ${globalAgencyName()}'s — only a global administrator (a role on every agency) can change it.`
      : `This ${what} belongs to ${ownerName(owner, name)} — only that agency's administrators can change it.`;
  };
  // R8 — a row says what this caller may do with it (canEdit, canDelete),
  // answered by the same rule as its route, a scope's gate included for a host
  // imported for a scope. The derivation above is for a server that does not
  // send them.
  const flagWhy = (flag: boolean | undefined, derived: string, owner: string | undefined | null, name: string | undefined | null, what: string): string => {
    if (flag === true) return "";
    if (flag === undefined) return derived;
    if (derived) return derived;
    return owner === GLOBAL_AGENCY || !owner
      ? `This ${what} is ${globalAgencyName()}'s — only a global administrator (a role on every agency) can change it.`
      : `This ${what} belongs to ${ownerName(owner, name)} — only that agency's administrators can change it.`;
  };
  // 2.5.0 C11, defect 86: a record is created in the agency the person works
  // in (the server refuses another, agency_context_mismatch). A global
  // administrator working in Finance was offered every agency, Global by
  // default, and refused; the key list then held Global's keys, which the
  // narrowed credentials list does not carry. Outside a provider (tests, an
  // older shell) the choice stays as it was.
  const createOwners: AgencyRef[] = here ? [here] : owners;
  const defaultOwner = here ? here.id : owners.length === 1 ? owners[0].id : "";
  const [bump, setBump] = useState(0);
  const hostsQ = useGet<unknown>(() => api.GET("/ssh/hosts"), [bump]);
  const hosts = rows<SshHost>(hostsQ.data);
  const credsQ = useGet<unknown>(() => api.GET("/ssh/credentials"), [bump]);
  const creds = rows<Credential>(credsQ.data);
  const credById = new Map(creds.map((cr) => [cr.id, cr]));
  // The scopes' names, for the By scope sections and the search (ST-O-11):
  // a record carries its scope's id only. A scope's name is `scope`, never the
  // file name (the 2.5.8 review, item 2). Unread, a record's scope is "other".
  const scopesQ = useGet<unknown>(() => api.GET("/scopes"), [bump]);
  const scopeNames = new Map<string, string>();
  for (const sc of rows<{ id?: string | null; scope?: string }>(scopesQ.data)) if (sc.id && sc.scope) scopeNames.set(sc.id, sc.scope);

  const [actionErr, setActionErr] = useState<string | null>(null);
  const [actionOk, setActionOk] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [testingId, setTestingId] = useState<number | string | null>(null);

  const hostCw = useColumnWidths("ssh-hosts");

  // host state
  // ST-O: the filters (not remembered, ST-O-6), the view (remembered), and
  // the By scope sections the person opened or closed (key → open).
  const [filters, setFilters] = useState<HostFilters>(NO_FILTERS);
  const setFilter = (p: Partial<HostFilters>) => setFilters((f) => ({ ...f, ...p }));
  const [view, setViewState] = useState<HostView>(readHostView);
  const setView = (v: HostView) => {
    setViewState(v);
    storeHostView(v);
  };
  const [sectionOpen, setSectionOpen] = useState<Record<string, boolean>>({});
  const [showAddHost, setShowAddHost] = useState(false);
  const [addHostForm, setAddHostForm] = useState<HostForm>({ ...EMPTY_HOST });
  const [editHostId, setEditHostId] = useState<string | null>(null);
  const [editHostForm, setEditHostForm] = useState<HostForm>({ ...EMPTY_HOST });

  const done = (e: unknown) => {
    setBusy(false);
    if (e) {
      setActionErr(errMsg(e));
      return false;
    }
    setBump((b) => b + 1);
    return true;
  };

  async function createHost() {
    if (!addHostForm.hostname.trim()) {
      setActionErr("Hostname is required.");
      return;
    }
    setBusy(true);
    setActionErr(null);
    const owner = addHostForm.ownerAgency || defaultOwner;
    if (!owner && known) {
      setBusy(false);
      setActionErr("Choose the agency that owns this host record.");
      return;
    }
    const { error } = await api.POST("/ssh/hosts", { params: { header: csrfHeader }, body: hostToInput({ ...addHostForm, ownerAgency: owner }, true) });
    if (done(error)) {
      setShowAddHost(false);
      setAddHostForm({ ...EMPTY_HOST });
    }
  }

  async function saveHost(id: string) {
    setBusy(true);
    setActionErr(null);
    const { error } = await api.PUT("/ssh/hosts/{hostId}", {
      params: { path: { hostId: id }, header: csrfHeader },
      body: hostToInput(editHostForm),
    });
    if (done(error)) setEditHostId(null);
  }

  async function removeHost(h: SshHost) {
    if (h.id == null) return;
    if (!window.confirm(`Remove ${h.hostname} from the host registry?`)) return;
    setBusy(true);
    setActionErr(null);
    const { error } = await api.DELETE("/ssh/hosts/{hostId}", { params: { path: { hostId: h.id }, header: csrfHeader } });
    done(error);
  }

  async function testHost(h: SshHost) {
    if (h.id == null) return;
    setTestingId(h.id);
    setActionErr(null);
    setActionOk(null);
    const { data, error } = await api.POST("/ssh/hosts/{hostId}/test", {
      params: { path: { hostId: h.id }, header: csrfHeader },
    });
    setTestingId(null);
    if (error) {
      setActionErr(errMsg(error));
      return;
    }
    // Surface the outcome inline: a verified test confirms WHICH key authenticated
    // (the message carries the resolved key fingerprint, SK.12); reachable (TT) is
    // the keyless tier's good outcome — endpoint answered, host key verified, auth
    // untested; a failure shows why, an unapproved host key included (a test
    // verifies and never captures). FU-1: also show the fingerprint of the key
    // the local runner trusts, so the operator can compare it out-of-band.
    if (data?.status === "verified" || data?.status === "reachable") {
      const fp = data.hostKeyFingerprint ? ` — host key ${data.hostKeyFingerprint}` : "";
      setActionOk(`${h.hostname}: ${data.message ?? "connection verified"}${fp}`);
    } else if (data?.message) setActionErr(`${h.hostname}: ${data.message}`);
    setBump((b) => b + 1); // re-pull list so status + Last Checked + the host-key badge reflect server truth
  }

  // What a record is filtered on beside its own fields: its key's name as the
  // Auth Key cell shows it, and its scope's name.
  const labelOf = (id: string) => credById.get(id)?.label;
  const ctxOf = (h: SshHost) => ({ key: keyName(h, labelOf), scopeName: h.scopeId ? (scopeNames.get(h.scopeId) ?? "") : "" });
  const filteredHosts = hosts.filter((h) => matchesHost(h, filters, ctxOf(h)));
  // The tiles count what the OTHER filters keep (ST-O-3, the owner's Q2).
  const tileHosts = hosts.filter((h) => matchesHost(h, filters, ctxOf(h), { ignoreStatus: true }));
  // The Key filter offers every key the records name, and "No key" when one names none.
  const keyOptions = [...new Set(hosts.map((h) => keyName(h, labelOf)).filter(Boolean))].sort((a, b) => a.localeCompare(b));
  const someHaveNoKey = hosts.some((h) => keyName(h, labelOf) === "");
  const anyFilter = filtersSet(filters);

  // Sortable columns (the sorting-update plan §3.2). Built inside the component
  // because Auth Key sorts by its DISPLAYED value: the credential's label when
  // the id resolves via credById, else the raw env-var name (matching the cell).
  const hostSortCols: SortColumn<SshHost>[] = [
    { key: "hostname", get: (h) => h.hostname, type: "text" },
    { key: "address", get: (h) => h.address, type: "text" },
    { key: "os", get: (h) => h.os, type: "text" },
    { key: "authKey", get: (h) => keyName(h, labelOf), type: "text" },
    { key: "user", get: (h) => h.user, type: "text" },
    { key: "owner", get: (h) => (h.scopeId ? "" : ownerName(h.ownerAgency, h.ownerAgencyName)), type: "text" },
    { key: "status", get: (h) => h.status, type: "rank", rank: SSH_STATUS_RANK },
    { key: "lastChecked", get: (h) => h.lastCheckedAt, type: "date" },
  ];
  // Sort after the search filter, before render (there is no paging here).
  const hostSort = useTableSort(filteredHosts, hostSortCols, { key: "hostname", dir: "asc" }, { tableId: "ssh-hosts" });

  // CO-4 — the two column specs. Built in render: cells read `c.*` and close
  // over the edit/test state and the credential lookup.
  const hostCols = useTableColumns<SshHost>("ssh-hosts", [
    {
      key: "hostname",
      label: "Hostname",
      sortKey: "hostname",
      width: HOST_COL_W.hostname,
      pin: "first",
      tdStyle: { fontWeight: 600 },
      cell: (h) => (
        <>
          {h.hostname}
          {h.source === "git" && (
            <span
              title="Imported from a git inventory by sync — read-only. Author an Cronomicon host with the same name to override its connection details."
              style={{ marginLeft: 6, fontSize: c.fontXs, fontWeight: 500, color: c.textSec, border: `1px solid ${c.border}`, borderRadius: c.radiusChip, padding: "1px 5px" }}
            >
              git
            </span>
          )}
        </>
      ),
    },
    {
      key: "address",
      label: "Address",
      sortKey: "address",
      width: HOST_COL_W.address,
      cell: (h) => <code style={{ fontSize: c.fontSm, fontFamily: c.mono, color: h.address ? c.text : c.textSec }}>{h.address || "—"}</code>,
    },
    { key: "os", label: "OS", sortKey: "os", width: HOST_COL_W.os, fixed: true, tdStyle: { color: c.textSec }, cell: (h) => h.os ?? "—" },
    {
      key: "authKey",
      label: "Auth Key",
      sortKey: "authKey",
      width: HOST_COL_W.authKey,
      cell: (h) => {
        const keyCred = h.authCredentialId ? credById.get(h.authCredentialId) : undefined;
        return keyCred ? (
          <span style={{ fontSize: c.fontSm, fontWeight: 500, color: c.primary }} title={keyCred.fingerprint || keyCred.label}>
            {keyCred.label}
          </span>
        ) : (
          <code style={{ fontSize: c.fontXs, fontFamily: c.mono, color: h.authKeyEnvVar ? c.text : c.textSec }}>{h.authKeyEnvVar || "—"}</code>
        );
      },
    },
    { key: "user", label: "User", sortKey: "user", width: HOST_COL_W.user, fixed: true, tdStyle: { color: c.textSec }, cell: (h) => h.user || "—" },
    {
      key: "owner",
      label: "Owner",
      sortKey: "owner",
      width: HOST_COL_W.owner,
      tdStyle: { color: c.textSec },
      // A hand-written record has an owner; one imported for a scope belongs to
      // that scope, and says so instead.
      cell: (h) => (h.scopeId ? <span title="Imported for a scope: it follows that scope's agency.">its scope's</span> : ownerName(h.ownerAgency, h.ownerAgencyName)),
    },
    {
      key: "status",
      label: "Status",
      sortKey: "status",
      width: HOST_COL_W.status,
      fixed: true,
      cell: (h) => (
        <div style={{ display: "flex", flexDirection: "column", gap: 3, alignItems: "flex-start" }}>
          <StatusBadge status={h.status} />
          <HostKeyBadge pinned={h.hostKeyPinned} fingerprint={h.hostKeyFingerprint} keyType={h.hostKeyType} />
        </div>
      ),
    },
    {
      key: "lastChecked",
      label: "Last Checked",
      sortKey: "lastChecked",
      width: HOST_COL_W.lastChecked,
      fixed: true,
      tdStyle: { color: c.textSec, fontSize: c.fontSm, whiteSpace: "nowrap" },
      cell: (h) => fmtStamp(h.lastCheckedAt),
    },
    {
      key: "actions",
      label: "",
      menuLabel: "Actions",
      width: HOST_COL_W.actions,
      fixed: true,
      pin: "last",
      stick: "end",
      tdStyle: { whiteSpace: "nowrap" },
      cell: (h) => {
        const editing = editHostId === (h.id ?? "");
        const isGit = h.source === "git";
        // A hand-written record (no scope) is its owner's. One imported for a
        // scope follows the scope's gate, which the server judges: left live.
        const derived = h.scopeId ? "" : ownedWhy(h.ownerAgency, h.ownerAgencyName, "host record");
        const scopedNo = "This host record follows its scope — only the administrators of the scope's agency can change it.";
        const why = h.scopeId && h.canEdit === false ? scopedNo : flagWhy(h.canEdit, derived, h.ownerAgency, h.ownerAgencyName, "host record");
        const delWhy = h.scopeId && h.canDelete === false ? scopedNo : flagWhy(h.canDelete, derived, h.ownerAgency, h.ownerAgencyName, "host record");
        return (
          <div style={{ display: "flex", gap: 4 }}>
            {editing ? (
              <>
                <Btn primary onClick={() => h.id != null && saveHost(h.id)} disabled={busy}>
                  Save
                </Btn>
                <Btn onClick={() => setEditHostId(null)}>Cancel</Btn>
              </>
            ) : (
              <>
                <Btn onClick={() => testHost(h)} disabled={testingId === h.id || busy || !!why} title={why || undefined}>
                  {testingId === h.id ? "Testing…" : "Test"}
                </Btn>
                {isGit ? (
                  <span style={{ fontSize: c.fontXs, color: c.textSec, alignSelf: "center" }}>imported (read-only)</span>
                ) : (
                  <>
                    <Btn
                      disabled={!!why}
                      title={why || undefined}
                      onClick={() => {
                        setEditHostId(h.id ?? null);
                        setEditHostForm(hostToForm(h));
                        setActionErr(null);
                      }}
                    >
                      Edit
                    </Btn>
                    <Btn danger onClick={() => removeHost(h)} disabled={busy || !!delWhy} title={delWhy || undefined}>
                      Remove
                    </Btn>
                  </>
                )}
              </>
            )}
          </div>
        );
      },
    },
  ]);

  const countOf = (b: StatusBucket) => tileHosts.filter((h) => statusBucket(h.status) === b).length;

  // The keys a record may name: its owner's (§0a, IN-6: Global's are Global's
  // records' only; until 2.4.2 they were offered to every agency's, and the
  // save was refused, present defect 55). Anything else would be refused, so
  // it is not offered. The key a record already names stays listed, so an
  // edit shows what is there.
  const keysFor = (owner: string, current: string) => {
    const name = ownerName(owner || defaultOwner);
    return creds.filter((cr) => cr.id === current || cr.ownerAgency === name);
  };
  const ownerPick = (value: string, set: (id: string) => void, what: string) => (
    <select
      aria-label={`Agency that owns this ${what}`}
      value={value || defaultOwner}
      disabled={createOwners.length <= 1}
      onChange={(e) => set(e.target.value)}
      title={
        here
          ? `This ${what} is created in ${here.name}, the agency you are working in: its administrators change it, and its runs (and no other agency's) use it.`
          : `The agency that owns this ${what}: its administrators change it, and its runs (and no other agency's) use it.`
      }
      style={smallInput({ cursor: createOwners.length <= 1 ? "default" : "pointer" })}
    >
      {!here && owners.length > 1 && <option value="">Owner…</option>}
      {createOwners.map((a) => (
        <option key={a.id} value={a.id}>
          {a.name}
        </option>
      ))}
    </select>
  );

  const hostFields = (form: HostForm, set: (p: Partial<HostForm>) => void, isAdd: boolean) => (
    <>
      {isAdd && ownerPick(form.ownerAgency, (id) => set({ ownerAgency: id, authCredentialId: "" }), "host record")}
      {isAdd && (
        <input value={form.hostname} onChange={(e) => set({ hostname: e.target.value })} placeholder="Hostname" style={smallInput({ width: 130 })} />
      )}
      <input value={form.address} onChange={(e) => set({ address: e.target.value })} placeholder="IP or FQDN" style={smallInput({ width: 130 })} />
      <input
        type="number"
        value={form.port}
        onChange={(e) => set({ port: Number(e.target.value) || 22 })}
        placeholder="Port"
        style={smallInput({ width: 60 })}
      />
      <select value={form.os} onChange={(e) => set({ os: e.target.value as HostForm["os"] })} style={smallInput({ cursor: "pointer" })}>
        <option value="Linux">Linux</option>
        <option value="Windows">Windows</option>
      </select>
      <KeyPicker credentialId={form.authCredentialId} keyEnvVar={form.authKeyEnvVar} set={set} creds={keysFor(form.ownerAgency, form.authCredentialId)} />
      <input value={form.user} onChange={(e) => set({ user: e.target.value })} placeholder="user" style={smallInput({ width: 80 })} />
    </>
  );

  // One record's row, and its edit row under it when it is being edited:
  // the same in every view (ST-O-12).
  const renderHostRow = (h: SshHost) => {
    const editing = editHostId === (h.id ?? "");
    return (
      <Fragment key={h.id ?? h.hostname}>
        <tr style={{ borderBottom: `1px solid ${c.border}`, background: editing ? `${c.primary}0d` : "transparent", ["--am-row-bg" as string]: editing ? `${c.primary}0d` : "transparent" }}>
          {renderCells(hostCols.visible, h, {})}
        </tr>
        {editing && (
          <tr style={{ borderBottom: `1px solid ${c.border}` }}>
            <DetailCell colSpan={hostCols.visible.length} padding="10px 14px" background={`${c.primary}0d`}>
              <div style={{ display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center" }}>
                {hostFields(editHostForm, (p) => setEditHostForm((f) => ({ ...f, ...p })), false)}
              </div>
              {/* 2.5.3 CA-17: a hand-written record is given to another
                  agency by a repair; one imported for a scope follows it. */}
              {!h.scopeId && h.source !== "git" && h.id != null && (
                <MoveAgency
                  kind="host"
                  id={h.id}
                  name={h.hostname}
                  ownerName={h.ownerAgencyName || ownerName(h.ownerAgency)}
                  canRepair={(h as { canRepair?: boolean }).canRepair}
                  send={(to, repair) =>
                    api.PUT("/ssh/hosts/{hostId}", {
                      params: { path: { hostId: h.id as string }, header: csrfHeader },
                      body: { ...hostToInput(hostToForm(h)), ownerAgency: to, ...repair },
                    })
                  }
                  onMoved={(m) => {
                    setActionOk(m);
                    setEditHostId(null);
                    setBump((n) => n + 1);
                  }}
                  onError={setActionErr}
                />
              )}
            </DetailCell>
          </tr>
        )}
      </Fragment>
    );
  };

  const tiles: { l: string; bucket: StatusBucket | null; v: number; color: string }[] = [
    { l: "Total", bucket: null, v: tileHosts.length, color: c.text },
    { l: "Verified", bucket: "verified", v: countOf("verified"), color: c.success },
    { l: "Reachable", bucket: "reachable", v: countOf("reachable"), color: c.success },
    { l: "Errors", bucket: "errors", v: countOf("errors"), color: c.danger },
    { l: "Unverified", bucket: "unverified", v: countOf("unverified"), color: c.textSec },
  ];

  // By scope (ST-O-7): sections in name order over the sorted, filtered rows.
  // Past COLLAPSE_SECTIONS_OVER records shown they open collapsed, else
  // expanded (the owner, Q3); a section the person opened or closed keeps it.
  const groups = groupByScope(hostSort.sorted, scopeNames);
  const collapsedFirst = filteredHosts.length > COLLAPSE_SECTIONS_OVER;
  const isOpen = (key: string) => sectionOpen[key] ?? !collapsedFirst;
  const setAllSections = (open: boolean) => setSectionOpen(Object.fromEntries(groups.map((g) => [g.key, open])));

  const viewButton = (v: HostView, label: string) => (
    <button
      key={v}
      aria-pressed={view === v}
      onClick={() => setView(v)}
      style={{
        padding: "7px 12px",
        borderRadius: c.radiusChip,
        cursor: "pointer",
        fontFamily: c.sans,
        fontSize: c.fontSm,
        fontWeight: view === v ? 600 : 400,
        background: view === v ? `${c.primary}1a` : "transparent",
        color: view === v ? c.primary : c.textSec,
        border: `1px solid ${view === v ? `${c.primary}40` : c.border}`,
        whiteSpace: "nowrap",
      }}
    >
      {label}
    </button>
  );
  const filterSelect = (label: string, value: string, set: (v: string) => void, options: [string, string][]) => (
    <select aria-label={label} value={value} onChange={(e) => set(e.target.value)} style={smallInput({ cursor: "pointer", width: "auto", maxWidth: 170 })}>
      {options.map(([v, text]) => (
        <option key={v} value={v}>
          {text}
        </option>
      ))}
    </select>
  );
  const textBtn = (label: string, onClick: () => void) => (
    <button onClick={onClick} style={{ background: "none", border: "none", padding: 0, cursor: "pointer", color: c.primary, fontSize: c.fontSm, fontFamily: c.sans, whiteSpace: "nowrap" }}>
      {label}
    </button>
  );

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      {/* Summary tiles: each filters the registry to its status (ST-O-3); a
          second click, or Total, shows every status again. */}
      <div role="group" aria-label="Filter by status" style={{ display: "flex", gap: 10, flexWrap: "wrap" }}>
        {tiles.map((s) => {
          const pressed = s.bucket !== null && filters.status === s.bucket;
          return (
            <button
              key={s.l}
              aria-pressed={s.bucket === null ? undefined : pressed}
              aria-label={s.bucket === null ? `Total ${s.v}: show every status` : `${s.l} ${s.v}`}
              title={s.bucket === null ? "Show every status" : pressed ? "Show every status" : `Show only ${s.l.toLowerCase()} hosts`}
              onClick={() => setFilter({ status: s.bucket === null || pressed ? null : s.bucket })}
              style={{
                flex: "1 1 90px",
                textAlign: "left",
                cursor: "pointer",
                fontFamily: c.sans,
                padding: "10px 14px",
                background: pressed ? c.panelHover : c.panel,
                border: `1px solid ${pressed ? c.borderStrong : c.border}`,
                boxShadow: pressed ? `inset 3px 0 0 ${s.color}` : "none",
                borderRadius: c.radiusSurface,
              }}
            >
              <div style={{ fontSize: c.fontXs, fontFamily: c.sansCond, color: c.textSec, fontWeight: 600, textTransform: "uppercase", letterSpacing: 0.7, marginBottom: 3 }}>
                {s.l}
              </div>
              <div style={{ fontSize: c.fontTitle, fontWeight: 700, color: s.color }}>{s.v}</div>
            </button>
          );
        })}
      </div>

      {actionErr && <div style={{ color: c.danger, fontSize: c.fontSm }}>Error: {actionErr}</div>}
      {actionOk && <div style={{ color: c.success, fontSize: c.fontSm }}>✓ {actionOk}</div>}

      {/* Host registry */}
      <Card
        title="Host Registry"
        noPad
        action={
          <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
            <ColumnsMenu cols={hostCols} cw={hostCw} />
            {!inCentral && (
              <Btn
                primary
                disabled={!!addWhy}
                title={addWhy || undefined}
                onClick={() => {
                  setShowAddHost((s) => !s);
                  setActionErr(null);
                }}
              >
                {showAddHost ? "Cancel" : "+ Add Host"}
              </Btn>
            )}
          </div>
        }
      >
        {/* ST-O: the view and the filters. */}
        <div style={{ padding: "10px 14px", borderBottom: `1px solid ${c.border}`, display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center" }}>
          <div role="group" aria-label="View" style={{ display: "flex", gap: 4 }}>
            {viewButton("scope", "By scope")}
            {viewButton("list", "List")}
          </div>
          <input
            aria-label="Search hosts"
            value={filters.search}
            onChange={(e) => setFilter({ search: e.target.value })}
            placeholder="Search host, address, user, key or scope…"
            style={smallInput({ width: 260 })}
          />
          {filterSelect("OS", filters.os, (os) => setFilter({ os }), [
            ["", "Any OS"],
            ["Linux", "Linux"],
            ["Windows", "Windows"],
          ])}
          {filterSelect("Key", filters.key, (key) => setFilter({ key }), [
            ["", "Any key"],
            ...(someHaveNoKey ? ([[NO_KEY, "No key"]] as [string, string][]) : []),
            ...keyOptions.map((k): [string, string] => [k, k]),
          ])}
          {filterSelect("Origin", filters.origin, (origin) => setFilter({ origin: origin as OriginFilter }), [
            ["", "Imported or by hand"],
            ["imported", "Imported for a scope"],
            ["hand", "Written by hand"],
          ])}
          {anyFilter && textBtn("Clear filters", () => setFilters(NO_FILTERS))}
          {view === "scope" && groups.length > 1 && (
            <span style={{ marginLeft: "auto", display: "flex", gap: 12 }}>
              {textBtn("Expand all", () => setAllSections(true))}
              {textBtn("Collapse all", () => setAllSections(false))}
            </span>
          )}
        </div>
        {view === "scope" && scopesQ.error && (
          <div style={{ padding: "8px 14px", fontSize: c.fontXs, color: c.textSec, borderBottom: `1px solid ${c.border}` }}>
            The scopes' names could not be read, so records imported for a scope are under Other scopes.
          </div>
        )}
        {showAddHost && (
          <div style={{ padding: 14, borderBottom: `1px solid ${c.border}`, display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center", background: `${c.primary}0d` }}>
            {hostFields(addHostForm, (p) => setAddHostForm((f) => ({ ...f, ...p })), true)}
            <Btn primary onClick={createHost} disabled={busy}>
              Add
            </Btn>
          </div>
        )}
        {hostsQ.loading && <div style={{ padding: 16 }}><SkeletonRows rows={5} /></div>}
        {hostsQ.error && <div style={{ color: c.danger, padding: 16 }}>Error: {hostsQ.error}</div>}
        {!hostsQ.loading && !hostsQ.error && filteredHosts.length === 0 && (
          <div style={{ color: c.textSec, padding: 16, display: "flex", gap: 12, alignItems: "center" }}>
            {hosts.length === 0 ? (
              "No hosts registered yet. Choose + Add Host above to register the first one."
            ) : (
              <>
                <span>No hosts match the filters.</span>
                {textBtn(`Clear filters to see all ${hosts.length}`, () => setFilters(NO_FILTERS))}
              </>
            )}
          </div>
        )}
        {!hostsQ.loading && !hostsQ.error && filteredHosts.length > 0 && (
          <div style={{ overflowX: "auto" }}>
            <table style={{ width: "100%", borderCollapse: "collapse", fontSize: c.fontSm, tableLayout: "auto", minWidth: 1050 }}>
              <thead>
                <TableHead columns={hostCols.visible} sort={hostSort} cw={hostCw} />
              </thead>
              {view === "list" ? (
                <tbody>{hostSort.sorted.map(renderHostRow)}</tbody>
              ) : (
                // One <tbody> per section: its header row, then its records.
                groups.map((g) => {
                  const open = isOpen(g.key);
                  return (
                    <tbody key={g.key}>
                      <tr style={{ borderBottom: `1px solid ${c.border}`, background: c.panel2 }}>
                        <td colSpan={hostCols.visible.length} style={{ padding: "8px 14px" }}>
                          <div style={{ display: "flex", alignItems: "center", gap: 12, flexWrap: "wrap" }}>
                            <button
                              aria-expanded={open}
                              onClick={() => setSectionOpen((m) => ({ ...m, [g.key]: !open }))}
                              style={{ display: "inline-flex", alignItems: "center", gap: 8, background: "none", border: "none", padding: 0, cursor: "pointer", fontFamily: c.sans, color: c.text }}
                            >
                              <ExpandChevron open={open} />
                              <span style={{ fontSize: c.fontSm, fontWeight: 600 }}>{g.title}</span>
                            </button>
                            <span style={{ fontSize: c.fontXs, color: c.textSec }}>
                              {g.hosts.length} host{g.hosts.length === 1 ? "" : "s"}
                            </span>
                            {g.errors > 0 && (
                              <span style={{ fontSize: c.fontXs, color: c.danger, fontWeight: 600 }}>
                                {g.errors} with errors
                              </span>
                            )}
                            {g.kind === "scope" && g.scopeId && (
                              <Link to={`/scopes?scope=${encodeURIComponent(g.scopeId)}`} style={{ fontSize: c.fontXs, color: c.primary }}>
                                Open scope
                              </Link>
                            )}
                            {g.kind === "other" && (
                              <span style={{ fontSize: c.fontXs, color: c.textMuted }}>Imported for scopes this list cannot name.</span>
                            )}
                          </div>
                        </td>
                      </tr>
                      {open && g.hosts.map(renderHostRow)}
                    </tbody>
                  );
                })
              )}
            </table>
          </div>
        )}
      </Card>

    </div>
  );
}
