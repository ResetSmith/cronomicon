import { Fragment, useEffect, useRef, useState } from "react";
import { ItemRenameDialog } from "../../components/ItemRenameDialog";
import { PanelBar, PanelStack, Sheet, SheetColumn, StatusStrip, StripFact, StripRow, StripState, TagsSection } from "../../components/panelParts";
import { api } from "../../api/client";
import { RepoSelect, repoLabel, useRepoAdmin, useRepos } from "../../components/RepoPicker";
import { GLOBAL_AGENCY, type AgencyRef } from "../../api/access";
import { REPAIR_HINT, RepairDialog, type RepairBody } from "../../components/RepairDialog";
import { CloneScopeDialog } from "./CloneScope";
import { CreationAgencyPicker, useCreationAgencies } from "../../components/CreationAgencyPicker";
import { useColumnWidths, useGet, useInlineTags, rows, useTableSort } from "../../hooks";
import { ColumnsMenu, TableHead, renderCells, useTableColumns } from "../../components/table";
import { type SortColumn } from "../../utils/sort";
import { c } from "../../theme";
import { BtnLink, DetailCell, EmptyCell, ExpandChevron, Field, HoverTr, InlineLoading, InlineTags, Section, SkeletonRows, TagFilterSelect, fieldLabelStyle, matchesTags, smallControl } from "../../components/ui";
import { Btn, ConfirmDialog, Modal, Notice, SearchBar, csrfHeader, errMsg, inputStyle, labelStyle, tdStyle } from "../envvars/ui";
import { BindingNotices, BoundRunnersCell, ScopeRunnersDialog, ScopeRunnersField, UnboundHostKeysNote, boundRunnerState, canServe, scopePoolName, type BoundRunner } from "./ScopeRunners";
import { ScopeCertificatesField } from "./ScopeCertificates";
import { ScopeKeyCoverage } from "../runners/HostKeys";
import { useInCentral } from "../../components/CentralRunsNothing";
import { When } from "../../components/When";
import { byCount } from "../../utils/words";


export interface ScopeRow {
  id?: string; // UUIDv7 (K-3)
  source?: "git" | "cronomicon";
  scope: string;
  name?: string | null;
  description?: string;
  hostCount?: number;
  gitlabUrl?: string | null;
  sidecarPath?: string | null;
  hosts?: string[];
  // Git metadata of a git-source scope: the owner its sidecar or pragma declares
  // and the line-numbered errors from the strict pragma parse. (Until 2.1.0 both
  // rode on a `capability` object beside the scope's "supported run types".)
  owner?: string | null;
  pragmaErrors?: { file?: string; line?: number; message: string }[];
  hasInventory?: boolean;
  inventoryFormat?: string | null;
  projectionStatus?: string | null; // ok | degraded | unavailable
  agencies?: { id: string; name: string }[]; // network-isolation zones (T3.8 — a SET; scopes.agency_id was dropped in migration 700)
  tags?: string[]; // operator-owned (migration 1160); never synced from Git
  // The runners this scope is restricted to (migration 1180, SB band). [] ⇒ any
  // runner eligible for its agency. Operator-owned and never synced, like the
  // agency. A binding whose runner was deregistered is still listed, and still
  // restricts.
  boundRunners?: BoundRunner[];
  // 2.5.8 SC-8: how the scope's hosts are reached.
  sshAuth?: "key" | "certificate";
  lastChangedAt?: string | null;
  // R8 — what the caller may do with this row, from the server.
  canEdit?: boolean;
  canDelete?: boolean;
  canRepair?: boolean;
  // 2.5.9 FOa (the review of 2.5.8, item 16): the operator overlays on this
  // row (its SSH certificates and setup runs) would pass their agency gate.
  canConfigure?: boolean;
  // 2.5.8 SC6d: the logins a runner's grant covers on a certificate scope.
  certLogins?: string[];
}

// InventoryDoc mirrors the GET /scopes/{id}/inventory response (advisory parsed
// projection). The projection is best-effort and NON-authoritative — ansible
// reads the raw file via `-i`.
interface InventoryDoc {
  source?: string;
  format?: string;
  editable?: boolean;
  hasInventory?: boolean;
  raw?: string;
  parseStatus?: string; // ok | degraded | unavailable
  parseReason?: string;
  parseLine?: number;
  projection?: {
    advisory?: boolean;
    hosts?: { name: string; vars?: Record<string, string> }[];
    groups?: { name: string; hosts?: string[]; children?: string[]; vars?: Record<string, string> }[];
  };
}

interface BrokenRef {
  entity?: string;
  name?: string;
}

// Default column widths (px) so table-layout:fixed has a sensible starting point
// before the user drags (V1.1-7). Stored overrides come from useColumnWidths.
const COL_W: Record<string, number> = {
  expand: 44,
  scope: 180,
  source: 100,
  description: 190,
  tags: 140,
  hosts: 100,
  agencies: 150,
  runners: 140,
  updated: 150,
};
// The defaults sum to 1334px, which is what fits beside the sidebar at 1600 —
// Scope and Description gave up 50px between them when the Runners column
// arrived (SB), so the actions cell does not slide off the right edge.

// Sortable columns (Phase 2, the sorting-update plan §3.2), driven by
// useTableSort. Source sorts by the rendered label (Cronomicon/Git) and Hosts by
// the same count the cell shows; Description / Tags / expand / actions stay
// unsortable.
const SORT_COLS: SortColumn<ScopeRow>[] = [
  { key: "scope", get: (s) => s.scope, type: "text" },
  { key: "source", get: (s) => (s.source === "cronomicon" ? "Cronomicon" : "Git"), type: "text" },
  { key: "hosts", get: (s) => s.hostCount ?? s.hosts?.length, type: "number" },
  { key: "updated", get: (s) => s.lastChangedAt, type: "date" },
];

export function ScopesTab({
  scopes,
  loading,
  error,
  refetch,
  canEdit,
  globalAdmin,
  dep = 0,
  focusId,
  onFocused,
}: {
  scopes: ScopeRow[];
  loading: boolean;
  error: string | null;
  refetch: () => void;
  canEdit: boolean;
  /** GC (v2.2.2) — the caller is a global administrator for configureApp. Moving
   *  a scope between agencies and the GitLab re-sync need it; every other scope
   *  write is judged per scope by the server (the scope's agency), and a refusal
   *  surfaces its message in this view's existing error lines. */
  globalAdmin: boolean;
  /** The parent's list-load counter. A fresh load drops the optimistic tag overrides. */
  dep?: number;
  /** A scope a link asked for (`?scope=<id>`): expanded and scrolled to once the list is read. */
  focusId?: string;
  /** Called once the link is served (found or not), so the parent drops the parameter. */
  onFocused?: () => void;
}) {
  const inCentral = useInCentral(); // 2.5.3 CA-12: Central has no create actions
  const [search, setSearch] = useState("");
  const [tagFilter, setTagFilter] = useState<string[]>([]);
  const [tagMatch, setTagMatch] = useState<"any" | "all">("any");
  const [expanded, setExpanded] = useState<string | null>(null);
  const [adding, setAdding] = useState(false);
  const [editing, setEditing] = useState<ScopeRow | null>(null);
  const [deleting, setDeleting] = useState<ScopeRow | null>(null);
  const [cloning, setCloning] = useState<ScopeRow | null>(null);
  const [renaming, setRenaming] = useState<ScopeRow | null>(null);
  const [busy, setBusy] = useState(false);
  const [resyncing, setResyncing] = useState(false);
  const [notice, setNotice] = useState<{ kind: "info" | "error"; text: string } | null>(null);
  // Whether a scope has an inventory, where its panel read (or saved) it after the list did.
  const [inventoryOf, setInventoryOf] = useState<Record<string, boolean>>({});
  // The scopes whose every host is shown, and the scope whose runners are being
  // bound from its panel's strip.
  const [hostsOpen, setHostsOpen] = useState<Record<string, boolean>>({});
  const [binding, setBinding] = useState<ScopeRow | null>(null);
  // The scope a link asked for (ST-O, Q5): once the list is read, clear the
  // search and tag filter that could hide it, expand it and bring it into
  // view; a scope not in this agency's list says so.
  const [focusShown, setFocusShown] = useState<string | null>(null);
  useEffect(() => setInventoryOf({}), [dep]);
  // The scope whose inventory is being edited: its section stays open, since
  // folding it would drop the text.
  const [inventoryEdit, setInventoryEdit] = useState<string | null>(null);
  useEffect(() => {
    if (!focusId || loading) return;
    if (scopes.some((x) => x.id === focusId)) {
      setSearch("");
      setTagFilter([]);
      setExpanded(focusId);
      setFocusShown(focusId);
    } else if (!error) {
      setNotice({ kind: "info", text: "That scope is not in this agency's list." });
    }
    onFocused?.();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [focusId, loading]);
  useEffect(() => {
    if (focusShown) document.getElementById(`scope-detail-${focusShown}`)?.scrollIntoView?.({ block: "center" });
  }, [focusShown]);
  // Agency options for the per-scope binding selector (agency-support.md M1).
  const { data: agencyData } = useGet<unknown>(() => api.GET("/agencies"), []);
  // Changing a scope's agency is a global administrator's repair since 2.4.0
  // (I4, IN-7; question 48): another agency gets a scope by a clone. The
  // row's own canRepair says whether this caller may (R8); a server that does
  // not send it is read by the global flag. The options are every agency, and
  // whatever the scope is in now so the select can show it even when the
  // catalog could not be read.
  const mayRepair = (s: ScopeRow) => s.canRepair ?? globalAdmin;
  const agencyOptionsFor = (current: { id: string; name: string }[]): AgencyRef[] => {
    const all = rows<{ id: string; name: string }>(agencyData);
    const out = new Map<string, string>();
    // Never Central as a target: it owns no scope since 2.5.3 (CA-1); a scope
    // it still holds shows it below, as its current agency, for the way out.
    for (const a of all) if (a.id !== GLOBAL_AGENCY) out.set(a.id, a.name);
    for (const a of current) if (!out.has(a.id)) out.set(a.id, a.name);
    return [...out].map(([id, name]) => ({ id, name }));
  };
  const [scopeRepair, setScopeRepair] = useState<{ scope: ScopeRow; target: AgencyRef } | null>(null);
  const [repairBusy, setRepairBusy] = useState(false);
  const [repairError, setRepairError] = useState("");
  const sendScopeRepair = async (rep: RepairBody) => {
    if (!scopeRepair) return;
    const { scope, target } = scopeRepair;
    setRepairBusy(true);
    setRepairError("");
    const { error: er } = await api.PUT("/scopes/{scopeId}/agency", {
      params: { path: { scopeId: scope.id! }, header: csrfHeader },
      body: { agencyId: target.id, ...rep },
    });
    setRepairBusy(false);
    if (er) {
      setRepairError(errMsg(er));
      return;
    }
    setScopeRepair(null);
    setNotice({ kind: "info", text: `${scope.scope} now belongs to ${target.name}` });
    refetch();
  };
  const cw = useColumnWidths("envvars-scopes");
  // A resync is of one repository (2.4.2, question 55 and 53): the ones the
  // caller may sync, with a choice when there are several.
  const { repos } = useRepos();
  const maySync = useRepoAdmin();
  const syncable = repos.filter((r) => maySync(r.agencyId));
  const [resyncRepoRaw, setResyncRepo] = useState("");
  const resyncRepo = syncable.find((r) => r.id === resyncRepoRaw) ?? syncable[0];

  // Operator-owned scope tags (migration 1160) — optimistic edits via the
  // dedicated PUT /scope-tags/{scopeId}; the override map resets on every list
  // load (dep). They work on git-source scopes too: the tags never come from Git.
  const tagState = useInlineTags<ScopeRow>(
    dep,
    (s) => String(s.id),
    (s) => s.tags,
    (s, next) =>
      api.PUT("/scope-tags/{scopeId}", { params: { path: { scopeId: s.id! }, header: csrfHeader }, body: { tags: next } }),
  );

  const resync = async () => {
    if (!resyncRepo) return;
    setResyncing(true);
    const { data, error: e } = await api.POST("/scopes/resync", { params: { header: csrfHeader, query: { repo: resyncRepo.id } } });
    setResyncing(false);
    if (e) {
      setNotice({ kind: "error", text: `Re-sync failed: ${errMsg(e)}` });
      return;
    }
    const r = data as { scopesSynced?: number; deltas?: unknown[]; errors?: unknown[] } | undefined;
    setNotice({
      kind: "info",
      text: r
        ? `Re-synced ${resyncRepo ? repoLabel(resyncRepo) + " repository" : "the repository"}: ${r.scopesSynced ?? 0} scopes — ${r.deltas?.length ?? 0} scope changes — ${r.errors?.length ?? 0} pragma errors`
        : "Re-synced inventories from the repository",
    });
    refetch();
  };

  const filtered = scopes.filter(
    (s) =>
      (!search ||
        s.scope.toLowerCase().includes(search.toLowerCase()) ||
        (s.description || "").toLowerCase().includes(search.toLowerCase())) &&
      matchesTags(tagState.tagsFor(s), tagFilter, tagMatch),
  );
  const clearFilters = () => {
    setSearch("");
    setTagFilter([]);
  };

  // Sort after the search filter (§3.1). The tableId reuses the column-width
  // id so the two per-table preferences share one identity.
  const sort = useTableSort(filtered, SORT_COLS, { key: "scope", dir: "asc" }, { tableId: "envvars-scopes" });

  // CO-4 — the column spec. Built in render: cells read `c.*` and close over
  // `expanded` and `canEdit`.
  const cols = useTableColumns<ScopeRow>("envvars-scopes", [
    {
      key: "expand",
      label: "",
      menuLabel: "Expand",
      width: COL_W.expand,
      fixed: true,
      pin: "first",
      cell: (row) => <ExpandChevron open={expanded === row.id} />,
    },
    {
      key: "scope",
      label: "Scope",
      sortKey: "scope",
      width: COL_W.scope,
      tdStyle: { fontWeight: 600 },
      cell: (row) => {
        const n = row.pragmaErrors?.length ?? 0;
        if (n === 0) return row.scope;
        // The ⚠ flags a git inventory whose `# cronomicon:v1` pragma did not
        // parse; the expanded row lists the errors line by line.
        return (
          <span style={{ display: "inline-flex", gap: 6, alignItems: "center" }}>
            {row.scope}
            <span title={`${n} pragma parse error${byCount(n, "", "s")}`} aria-label={`${n} pragma parse error${byCount(n, "", "s")}`} style={{ color: c.warning, fontSize: c.fontSm }}>
              ⚠
            </span>
          </span>
        );
      },
    },
    {
      key: "source",
      label: "Source",
      sortKey: "source",
      width: COL_W.source,
      fixed: true,
      cell: (row) => {
        const isLocal = row.source === "cronomicon";
        return <span style={{ fontSize: c.fontSm, color: isLocal ? c.info : c.textSec }}>{isLocal ? "Cronomicon" : "Git"}</span>;
      },
    },
    {
      key: "description",
      label: "Description",
      width: COL_W.description,
      tdStyle: { color: c.textSec, fontSize: c.fontSm, maxWidth: 280, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" },
      cell: (row) => row.description || <EmptyCell />,
    },
    { key: "tags", label: "Tags", width: COL_W.tags, cell: (row) => <InlineTags tags={tagState.tagsFor(row)} max={2} /> },
    {
      key: "hosts",
      label: "Hosts",
      sortKey: "hosts",
      width: COL_W.hosts,
      tdStyle: { textAlign: "right", color: c.textSec },
      cell: (row) => row.hostCount ?? (row.hosts?.length ?? <EmptyCell />),
    },
    {
      key: "agencies",
      label: "Agencies",
      width: COL_W.agencies,
      // RB-22 — a scope's agencies on the scope's own row. This was answered from
      // the Membership matrix until that grid was deleted; the question ("which
      // zones can run this scope's jobs?") belongs where the scope is.
      //
      // Every scope belongs to an agency since 2.3.0 (Global, when no other), so
      // the empty state is damage: no runner serves it, and nobody but a global
      // administrator can change it. (It read "general pool" until then.)
      cell: (row) =>
        (row.agencies ?? []).length === 0 ? (
          <span
            title="In no agency: no runner can take this scope's jobs until a global administrator sets its agency. It is listed in Notices."
            style={{ color: c.danger, fontSize: c.fontXs, fontStyle: "italic", cursor: "help" }}
          >
            no agency
          </span>
        ) : (
          <div style={{ display: "flex", flexWrap: "wrap", gap: 4 }}>
            {(row.agencies ?? []).map((a) => (
              <span
                key={a.id}
                style={{ padding: "1px 7px", borderRadius: c.radiusChip, fontSize: c.fontXs, fontFamily: c.mono, background: c.panel2, border: `1px solid ${c.border}`, color: c.text, whiteSpace: "nowrap" }}
              >
                {a.name}
              </span>
            ))}
          </div>
        ),
    },
    {
      key: "runners",
      label: "Runners",
      width: COL_W.runners,
      // SB — which runners this scope is bound to. Beside Agencies because the
      // two answer the same question at different grain: which department's
      // runners, then which of those can actually reach these hosts.
      cell: (row) => <BoundRunnersCell bound={row.boundRunners} />,
    },
    {
      key: "updated",
      label: "Updated",
      sortKey: "updated",
      width: COL_W.updated,
      fixed: true,
      tdStyle: { textAlign: "right", color: c.textSec, fontSize: c.fontSm, fontFamily: c.mono, whiteSpace: "nowrap" },
      cell: (row) => <When iso={row.lastChangedAt} />,
    },
  ]);

  const doDelete = async () => {
    if (deleting?.id == null) return;
    setBusy(true);
    const { error: e } = await api.DELETE("/scopes/{scopeId}", {
      params: { path: { scopeId: deleting.id }, header: csrfHeader },
    });
    setBusy(false);
    setNotice(
      e
        ? { kind: "error", text: `Delete failed: ${errMsg(e)}` }
        : { kind: "info", text: `Scope deleted: ${deleting.scope}` },
    );
    setDeleting(null);
    setExpanded(null);
    if (!e) refetch();
  };

  return (
    <div>
      {notice && (
        <Notice kind={notice.kind} onDismiss={() => setNotice(null)}>
          {notice.text}
        </Notice>
      )}
      {/* SB — runner pins that could not become a scope binding. ConfigureApp
          only, like the route behind it; and re-read on every list load, since
          binding a scope is what resolves a group. */}
      {canEdit && <BindingNotices dep={dep} onChanged={refetch} />}
      <div style={{ display: "flex", gap: 8, marginBottom: 16 }}>
        <div style={{ flex: 1 }}>
          <SearchBar value={search} onChange={setSearch} placeholder="Search scopes by name or description..." />
        </div>
        <TagFilterSelect items={scopes} selected={tagFilter} onChange={setTagFilter} getTags={(s) => tagState.tagsFor(s)} matchMode={tagMatch} onMatchModeChange={setTagMatch} />
        <ColumnsMenu cols={cols} cw={cw} />
        {canEdit && (
          <>
            {syncable.length > 1 && (
              <RepoSelect repos={syncable} value={resyncRepo?.id ?? ""} onChange={setResyncRepo} label="Re-sync" />
            )}
            <Btn
              onClick={resync}
              disabled={resyncing || !resyncRepo}
              title={resyncRepo ? undefined : "You may not sync any repository: its agency's configureApp is needed"}
            >
              {resyncing ? "Re-syncing…" : syncable.length === 1 ? `↻ Re-sync from ${repoLabel(syncable[0])} repository` : "↻ Re-sync from the repository"}
            </Btn>
            {!inCentral && (
              <Btn primary onClick={() => setAdding(true)}>
                + Add Scope
              </Btn>
            )}
          </>
        )}
      </div>

      {loading && <div style={{ padding: 16 }}><SkeletonRows rows={5} /></div>}
      {error && <div style={{ color: c.danger }}>Error: {error}</div>}
      {/* VU-14 — "No scopes match" was shown whether or not anything was typed.
          An empty catalog offers Add Scope (the same handler as the toolbar, and
          hidden for a caller without ConfigureApp, who cannot create one); a
          filtered-empty list offers the search and the tag filter back. */}
      {!loading && !error && filtered.length === 0 && (
        <div style={{ color: c.textSec }}>
          {scopes.length === 0 ? (
            <>
              <div>No scopes yet. Scopes managed in Git appear after the first sync of an inventories/ directory.</div>
              {canEdit && (
                <div style={{ marginTop: 12 }}>
                  <Btn small onClick={() => setAdding(true)}>
                    Add a scope
                  </Btn>
                </div>
              )}
            </>
          ) : (
            <>
              <div>{search.trim() && tagFilter.length === 0 ? `No scopes match “${search.trim()}”.` : "No scopes match the current filters."}</div>
              <div style={{ marginTop: 12 }}>
                <Btn small onClick={clearFilters}>
                  {tagFilter.length === 0 ? "Clear search" : "Clear filters"}
                </Btn>
              </div>
            </>
          )}
        </div>
      )}
      {filtered.length > 0 && (
        <div style={{ overflowX: "auto" }}>
          {/* The table's own sideways scroll, which an open row's DetailCell holds itself to (2.5.2). */}
          <table style={{ width: "100%", borderCollapse: "collapse", fontSize: c.fontBody, tableLayout: "fixed" }}>
            <thead>
              <TableHead
                columns={cols.visible}
                sort={sort}
                cw={cw}
                trStyle={{ color: c.textSec, textAlign: "left", borderBottom: `1px solid ${c.border}` }}
              />
            </thead>
            <tbody>
              {sort.sorted.map((s) => {
                const isExp = expanded === s.id;
                const isLocal = s.source === "cronomicon";
                const pragmaErrors = s.pragmaErrors ?? [];
                return (
                  <Fragment key={s.id ?? s.scope}>
                    <HoverTr
                      onClick={() => setExpanded(isExp ? null : (s.id ?? null))}
                      tint={isExp ? c.primaryBg : undefined}
                      hoverTint={isExp ? c.primaryBg : c.panelHover}
                      style={{ borderBottom: `1px solid ${c.border}` }}
                    >
                      {renderCells(cols.visible, s, {})}
                    </HoverTr>
                    {isExp && (
                      <tr id={`scope-detail-${s.id}`} style={{ borderBottom: `1px solid ${c.border}`, background: c.primaryBg }}>
                        <DetailCell colSpan={cols.visible.length} padding="10px 16px 18px" cellStyle={tdStyle()}>
                          {/* EP-4 Shape B — the panel renders list-row data, so its
                              Refresh drives the view's list reload. `refetch` here is a
                              pure dep bump in Scopes.tsx (it does not collapse the row). */}
                          <PanelStack>
                          <PanelBar
                            also={refetch}
                            // 2.6.2 — every action on the scope, in one strip at the top of its
                            // panel (the owner); the row carries none. Edit is the row's own
                            // flag (2.5.9 FOa; an older server sends none); a scope managed in
                            // Git is changed in its repository. Clone (2.4.0 R8): another agency
                            // gets a scope by a clone. Delete: scopes built in the app only.
                            actions={
                              <>
                                {isLocal ? (
                                  (s.canEdit ?? canEdit) ? <Btn small onClick={() => setEditing(s)}>Edit</Btn> : null
                                ) : s.gitlabUrl ? (
                                  <BtnLink
                                    external
                                    to={s.gitlabUrl}
                                    title="This scope is managed in Git: read-only here. Change its inventory file in its repository."
                                  >
                                    Edit in GitLab ↗
                                  </BtnLink>
                                ) : null}
                                {/* 2.7.1 SR: a scope built in the app is renamed and moves what names it. */}
                                {isLocal && s.id != null && (s.canEdit ?? canEdit) && (
                                  <Btn small onClick={() => setRenaming(s)}>
                                    Rename…
                                  </Btn>
                                )}
                                {canEdit && s.id != null && s.canEdit !== false && <Btn small onClick={() => setCloning(s)}>Clone to an agency…</Btn>}
                                {canEdit && s.id != null && isLocal && s.canDelete !== false && (
                                  <Btn small dangerQuiet onClick={() => setDeleting(s)}>
                                    Delete
                                  </Btn>
                                )}
                              </>
                            }
                          >
                            {isLocal ? "Built in the app" : <>Managed in Git{s.name && <>: <span style={{ fontFamily: c.mono, color: c.text }}>{s.name}</span></>}</>}
                          </PanelBar>
                          {/* The panel in the job panel's format (2.7.2,
                              panelParts.tsx): who can take its jobs, in colour;
                              its hosts and facts; then its settings, which open on
                              demand, each folded heading saying its state. A
                              consequence is never behind a closed section: one
                              with a problem opens. */}
                          {(() => {
                            const current = s.agencies ?? [];
                            const bound = s.boundRunners ?? [];
                            const serving = bound.filter(canServe).length;
                            const mayConfigure = s.canConfigure ?? canEdit;
                            const tags = tagState.tagsFor(s);
                            const hostTotal = s.hostCount ?? s.hosts?.length;
                            const certificate = s.sshAuth === "certificate";
                            const pool = scopePoolName(s);
                            const single = current.length === 1 ? current[0].id : "";
                            const effect =
                              "Only a runner that serves this agency can execute this scope's jobs, and only this agency's secrets and keys are injectable.";
                            const placementProblem = current.length !== 1 || (bound.length > 0 && serving === 0);
                            const placementSummary =
                              current.length > 1
                                ? "In several agencies: needs a repair"
                                : current.length === 0
                                  ? "No agency"
                                  : bound.length === 0
                                    ? "Not bound to named runners"
                                    : serving === 0
                                      ? `${bound.length} bound, none can claim work`
                                      : `${bound.length} bound runner${byCount(bound.length, "", "s")}`;
                            // The state is what the row knows: its bound runners, and
                            // whether each is connected. Whether one can take a job is
                            // decided at the claim (its run type, a certificate scope's
                            // grant), so only that it CANNOT is ever said here.
                            // Unbound, which runners are up is not in it, so no
                            // colour is claimed.
                            const names = bound.map((b) => (boundRunnerState(b) ? `${b.name} (${boundRunnerState(b)})` : b.name)).join(", ");
                            const state =
                              current.length > 1
                                ? { tone: c.warning, title: "Still in several agencies", why: "A global administrator settles its one agency." }
                                : current.length === 0
                                  ? { tone: c.warning, title: "In no agency", why: "No runner can take its jobs." }
                                  : bound.length === 0
                                    ? null
                                    : serving === 0
                                      ? { tone: c.warning, title: "No bound runner can take its jobs", why: names }
                                      : serving < bound.length
                                        ? { tone: c.warning, title: `${bound.length - serving} of its ${bound.length} runners cannot take its jobs`, why: names }
                                        : { tone: c.success, title: bound.length === 1 ? "Its runner is connected" : `All ${bound.length} of its runners are connected`, why: names };
                            const bindButton = mayConfigure && s.id != null && (
                              <div style={{ marginTop: 8 }}>
                                <Btn small onClick={() => setBinding(s)}>
                                  {bound.length === 0 ? "Bind runners…" : "Change…"}
                                </Btn>
                              </div>
                            );
                            // "Show all hosts" is per scope and per visit: a list's
                            // length, not a section.
                            const hostsKey = String(s.id ?? s.scope);
                            const allHosts = !!hostsOpen[hostsKey];
                            const showHosts = isLocal && (s.hosts?.length ?? 0) > 0;
                            const showInventory = mayConfigure && s.id != null;
                            return (
                              <>
                                <StatusStrip>
                                  {state ? (
                                    <StripState tone={state.tone} title={state.title}>
                                      {state.why}
                                      {bindButton}
                                    </StripState>
                                  ) : (
                                    <StripFact flex="1.1 1 240px" label="Runners" value={`Any runner of ${pool}`}>
                                      {bindButton}
                                    </StripFact>
                                  )}
                                  <StripFact flex="1 1 130px" label="Hosts" value={hostTotal ?? "—"} />
                                  <StripFact flex="1 1 130px" label="SSH logins" value={certificate ? "Certificates" : "Keys"} />
                                  <StripFact
                                    flex="1 1 170px"
                                    label={current.length > 1 ? "Agencies" : "Agency"}
                                    value={current.length === 0 ? <span style={{ color: c.warning }}>none</span> : current.map((a) => a.name).join(", ")}
                                  />
                                  {pragmaErrors.length > 0 && (
                                    <StripRow>
                                      <div style={{ color: c.warning }}>
                                        <strong>Pragma error{byCount(pragmaErrors.length, "", "s")}:</strong>{" "}
                                        {pragmaErrors.map((err, i) => (
                                          <span key={i} style={{ marginRight: 12 }}>
                                            {err.line != null && <code style={{ fontFamily: c.mono, fontSize: c.fontXs }}>line {err.line}</code>}{" "}
                                            {err.message}
                                          </span>
                                        ))}
                                      </div>
                                    </StripRow>
                                  )}
                                </StatusStrip>

                                {(showHosts || s.id != null || s.owner || s.name || s.sidecarPath) && (
                                <Sheet columns>
                                  {showHosts && (
                                    <SheetColumn>
                                      <Section title={`Hosts (${s.hosts!.length})`}>
                                        <div style={{ display: "flex", flexWrap: "wrap", gap: 6 }}>
                                          {/* 2.6.2 — a scope of hundreds of hosts showed every one. */}
                                          {(allHosts ? s.hosts! : s.hosts!.slice(0, HOSTS_SHOWN)).map((h) => (
                                            <code
                                              key={h}
                                              style={{
                                                padding: "3px 8px",
                                                background: c.panel2,
                                                border: `1px solid ${c.border}`,
                                                borderRadius: c.radiusChip,
                                                fontSize: c.fontXs,
                                                fontFamily: c.mono,
                                                color: c.textSec,
                                              }}
                                            >
                                              {h}
                                            </code>
                                          ))}
                                          {s.hosts!.length > HOSTS_SHOWN && (
                                            <Btn small onClick={() => setHostsOpen((m) => ({ ...m, [hostsKey]: !m[hostsKey] }))} ariaExpanded={allHosts}>
                                              {allHosts ? `Show the first ${HOSTS_SHOWN}` : `Show all ${s.hosts!.length}`}
                                            </Btn>
                                          )}
                                        </div>
                                      </Section>
                                    </SheetColumn>
                                  )}
                                  <SheetColumn>
                                    {/* Tags are shown to everyone who can see the scope and
                                        edited only with ConfigureApp, like every other scope
                                        write. A missing permission is not a precondition the
                                        reader can fix, so the editor goes read-only rather
                                        than disabled-with-a-reason. */}
                                    {s.id != null && (
                                      <TagsSection
                                        collapseId="scopes.tags"
                                        tags={tags}
                                        onChange={(next) => tagState.save(s, next)}
                                        disabled={!mayConfigure}
                                        error={tagState.errors[String(s.id)]}
                                      />
                                    )}
                                    {(s.owner || s.name || s.sidecarPath) && (
                                      <div style={{ display: "flex", flexWrap: "wrap", gap: "14px 32px" }}>
                                        {s.owner && <Field label="Owner" value={s.owner} />}
                                        {s.name && <Field label="Inventory file" value={s.name} mono breakAll />}
                                        {s.sidecarPath && <Field label="Sidecar" value={s.sidecarPath} mono breakAll />}
                                      </div>
                                    )}
                                  </SheetColumn>
                                </Sheet>
                                )}

                                {(showInventory || s.id != null) && (
                                <Sheet style={{ display: "flex", flexDirection: "column", gap: 18 }}>
                                {/* 2.6.2 — what opens or runs long comes last in a panel
                                    (the owner): the inventory's groups and host variables
                                    are a section that opens on demand, with the two below.
                                    It is read (one request) only when it is opened. */}
                                {showInventory && (
                                  <Section
                                    title="Inventory"
                                    collapseId="scopes.inventory"
                                    defaultOpen={false}
                                    unset={!(inventoryOf[String(s.id)] ?? s.hasInventory) && "None"}
                                    summary="Groups and host variables"
                                    editing={inventoryEdit === String(s.id)}
                                  >
                                    <InventoryPanel
                                      scopeId={s.id as string}
                                      sayEmpty
                                      onEditing={(on) => setInventoryEdit((cur) => (on ? String(s.id) : cur === String(s.id) ? null : cur))}
                                      onRead={(has) => setInventoryOf((cur) => (cur[String(s.id)] === has ? cur : { ...cur, [String(s.id)]: has }))}
                                    />
                                  </Section>
                                )}

                                {/* Where it runs. A scope belongs to ONE agency
                                    (v2.3.0, LR-7). Since 2.4.0 changing it is a
                                    global administrator's repair, with a reason
                                    (I4, IN-7; question 48), and so is settling a
                                    scope still in several agencies from before
                                    2.3.0 on its one agency. Anyone else reads its
                                    agency. */}
                                {s.id != null && (
                                  <Section
                                    title="Placement & host keys"
                                    collapseId="scopes.placement"
                                    defaultOpen={placementProblem}
                                    mark={placementProblem ? placementSummary : undefined}
                                    summary={placementProblem ? undefined : placementSummary}
                                  >
                                    <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
                                      {current.length > 1 && (
                                        <div style={{ color: c.warning, fontSize: c.fontSm }}>
                                          This scope is still in several agencies, from before 2.3.0. It runs for each of them until a
                                          global administrator settles its one agency, a repair.
                                        </div>
                                      )}
                                      {!mayRepair(s) ? (
                                        <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
                                          <span style={fieldLabelStyle("0")}>Agency</span>
                                          <span style={{ fontSize: c.fontSm }}>{current.map((a) => a.name).join(", ") || "none"}</span>
                                          <span style={{ color: c.textSec, fontSize: c.fontSm }}>
                                            {effect} {REPAIR_HINT}
                                          </span>
                                        </div>
                                      ) : (
                                        (() => {
                                          const options = agencyOptionsFor(current);
                                          return (
                                            <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
                                              <span style={fieldLabelStyle("0")}>Agency</span>
                                              <select
                                                aria-label={`Agency for ${s.scope}`}
                                                value={single}
                                                onChange={(e) => {
                                                  if (!e.target.value || e.target.value === single) return;
                                                  const target = options.find((a) => a.id === e.target.value);
                                                  if (!target) return;
                                                  setRepairError("");
                                                  setScopeRepair({ scope: s, target });
                                                }}
                                                style={{ ...smallControl(), cursor: "pointer", maxWidth: 260 }}
                                              >
                                                {current.length !== 1 && <option value="">Choose its one agency…</option>}
                                                {options.map((a) => (
                                                  <option key={a.id} value={a.id}>
                                                    {a.name}
                                                  </option>
                                                ))}
                                              </select>
                                              <span style={{ color: c.textSec, fontSize: c.fontSm, flex: "1 1 320px" }}>
                                                {effect} Changing it is a repair of a placement that was a mistake.
                                              </span>
                                            </div>
                                          );
                                        })()
                                      )}
                                      {/* SB — the runners this scope is bound to, directly under
                                          its agency: department first, then which of that
                                          department's runners can reach these hosts. Shown to
                                          everyone who can see the scope; changed (from the
                                          summary above) only with ConfigureApp. */}
                                      <ScopeRunnersField
                                        scope={s}
                                        canEdit={mayConfigure}
                                        showEdit={false}
                                        onSaved={(text) => {
                                          setNotice({ kind: "info", text });
                                          refetch();
                                        }}
                                      />
                                      {/* SB — a bound runner uses ITS OWN known_hosts, so a
                                          host it has never been told to trust is a run that
                                          fails at the first connection. Shown only where the
                                          server will answer: the route needs ConfigureApp.
                                          The coverage is read by whoever reads the scope with
                                          ConfigureApp somewhere; acting on it is the scope's
                                          agency's (2.5.9 FOa: the row's flag). */}
                                      {canEdit && bound.length > 0 && (
                                        <div>
                                          <div style={fieldLabelStyle("0 0 6px")}>Host keys on the bound runners</div>
                                          <ScopeKeyCoverage scopeId={String(s.id)} bound={bound.length} canConfig={mayConfigure} />
                                        </div>
                                      )}
                                      {/* An unbound scope has no fixed set of runners to show
                                          coverage for. Say instead who reviews which runner's
                                          keys — to everyone who can open the row, because the
                                          reader who needs it is the one who cannot act. */}
                                      {bound.length === 0 && (
                                        <div>
                                          <div style={fieldLabelStyle("0 0 6px")}>Host keys</div>
                                          <UnboundHostKeysNote />
                                        </div>
                                      )}
                                    </div>
                                  </Section>
                                )}

                                {/* 2.5.8 SC6b: keys or certificates, the readiness
                                    table, the break-glass key and the setup runs. An
                                    operator overlay, so a Git scope has it too (its
                                    row's canEdit is false for the definition only),
                                    gated as its tags and runners are: the row's own
                                    flag (the review of 2.5.8, item 16), since
                                    configureApp somewhere is not configureApp on this
                                    scope's agency. Someone who cannot configure it
                                    reads which it is in the summary; the section's
                                    controls are not theirs. */}
                                {s.id != null && mayConfigure && (
                                  <Section
                                    title="SSH logins & certificates"
                                    collapseId="scopes.ssh"
                                    defaultOpen={false}
                                    summary={
                                      certificate
                                        ? "Certificates: each run logs in with one the agency's CA signs"
                                        : "Keys: runs log in with the keys their jobs and host records name"
                                    }
                                  >
                                    <ScopeCertificatesField scope={s} canEdit={mayConfigure} onChanged={refetch} heading={false} />
                                  </Section>
                                )}
                                </Sheet>
                                )}
                              </>
                            );
                          })()}
                          </PanelStack>
                        </DetailCell>
                      </tr>
                    )}
                  </Fragment>
                );
              })}
            </tbody>
          </table>
        </div>
      )}


      {renaming && renaming.id != null && (
        <ItemRenameDialog
          kind="scope"
          id={renaming.id}
          name={renaming.scope ?? ""}
          onClose={() => setRenaming(null)}
          onRenamed={(to) => {
            setRenaming(null);
            setNotice({ kind: "info", text: `Scope renamed to ${to}.` });
            refetch();
          }}
        />
      )}
      {binding && binding.id != null && (
        <ScopeRunnersDialog
          scope={binding}
          onClose={() => setBinding(null)}
          onSaved={(text) => {
            setBinding(null);
            setNotice({ kind: "info", text });
            refetch();
          }}
        />
      )}
      {(adding || editing) && (
        <ScopeFormModal
          initial={editing}
          existing={scopes}
          onClose={() => {
            setAdding(false);
            setEditing(null);
          }}
          onSaved={(text, broken) => {
            setAdding(false);
            setEditing(null);
            // The editor no longer renames (2.7.1 SR), so nothing is left
            // naming an old name; a server that still lists some is shown.
            const brokenText =
              broken && broken.length > 0
                ? ` Still naming its old name: ${broken.map((b) => `${b.entity ?? "?"}: ${b.name ?? "?"}`).join(", ")}.`
                : "";
            setNotice({ kind: broken && broken.length > 0 ? "error" : "info", text: text + brokenText });
            refetch();
          }}
        />
      )}

      {deleting && (
        <ConfirmDialog
          title="Delete Scope"
          message={
            <>
              Delete <strong>{deleting.scope}</strong>? Jobs, workflows, env vars, secrets, schedules, or role access
              rules that reference this scope by name may fail to resolve until updated. This cannot be undone.
            </>
          }
          confirmLabel="Delete Scope"
          busy={busy}
          onConfirm={doDelete}
          onCancel={() => setDeleting(null)}
        />
      )}

      {cloning && cloning.id != null && (
        <CloneScopeDialog
          scopeId={cloning.id}
          scopeName={cloning.scope}
          currentAgency={(cloning.agencies ?? []).length === 1 ? cloning.agencies![0].id : undefined}
          globalAdmin={globalAdmin}
          onClose={() => setCloning(null)}
          onCloned={(text) => {
            setCloning(null);
            setNotice({ kind: "info", text });
            refetch();
          }}
        />
      )}

      {scopeRepair && (
        <RepairDialog
          title={`Move ${scopeRepair.scope.scope} to ${scopeRepair.target.name}?`}
          message={
            <>
              Its jobs will run only on runners that serve {scopeRepair.target.name}, and only {scopeRepair.target.name}'s secrets and keys
              are injectable. A workflow that names it beside another agency's scopes is refused at its next run and save.
            </>
          }
          confirmLabel={`Move to ${scopeRepair.target.name}`}
          busy={repairBusy}
          error={repairError}
          onCancel={() => setScopeRepair(null)}
          onConfirm={sendScopeRepair}
        />
      )}
    </div>
  );
}

// InventoryPanel fetches a scope's inventory + advisory parsed projection and
// renders the group tree, host_vars, and the loud "preview unavailable" state.
// Mounted only inside an expanded row, so the GET fires lazily on expand.
/** How many of a scope's hosts its panel shows before it is asked for all of them. */
const HOSTS_SHOWN = 50;

// 2.6.2 — the inventory's two lists grow with the inventory, so each is held
// to a height and scrolls within it: a reference view that is scanned, not paged.
const scrollBox = (maxHeight: number): React.CSSProperties => ({ maxHeight, overflowY: "auto", paddingRight: 4 });

function InventoryPanel({
  scopeId,
  sayEmpty,
  onRead,
  onEditing,
}: {
  scopeId: string;
  sayEmpty?: boolean;
  /** Whether the scope has an inventory, as last read here: newer than the list's row after a save. */
  onRead?: (has: boolean) => void;
  /** Whether its text is being edited here; false again when this goes away. */
  onEditing?: (on: boolean) => void;
}) {
  const [doc, setDoc] = useState<InventoryDoc | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  // M5 authoring state (cronomicon scopes).
  const [editing, setEditing] = useState(false);
  const sayEditing = useRef(onEditing);
  sayEditing.current = onEditing;
  useEffect(() => {
    if (!editing) return;
    sayEditing.current?.(true);
    return () => sayEditing.current?.(false);
  }, [editing]);
  const [rawText, setRawText] = useState("");
  const [busy, setBusy] = useState(false);
  const [saveErr, setSaveErr] = useState<string | null>(null);
  const [lineErrs, setLineErrs] = useState<{ line?: number; message?: string }[]>([]);
  const [note, setNote] = useState<string | null>(null);
  const fileInput = useRef<HTMLInputElement>(null);

  const load = () =>
    api.GET("/scopes/{scopeId}/inventory", { params: { path: { scopeId } } }).then(({ data, error: e }) => {
      setLoading(false);
      if (e) setErr(errMsg(e));
      else setDoc(data as InventoryDoc);
    });
  useEffect(() => {
    let live = true;
    setLoading(true);
    setErr(null);
    api.GET("/scopes/{scopeId}/inventory", { params: { path: { scopeId } } }).then(({ data, error: e }) => {
      if (!live) return;
      setLoading(false);
      if (e) setErr(errMsg(e));
      else setDoc(data as InventoryDoc);
    });
    return () => {
      live = false;
    };
  }, [scopeId]);
  const has = doc ? !!doc.hasInventory : null;
  useEffect(() => {
    if (has != null) onRead?.(has);
  }, [has, onRead]);

  if (loading) return <InlineLoading what="inventory" />;
  if (err) return <div style={{ marginTop: 14, color: c.danger, fontSize: c.fontSm }}>Inventory: {err}</div>;
  if (!doc) return null;
  const editable = !!doc.editable; // cronomicon-source — operator can author in-app
  // A git scope with no inventory has nothing to show; an cronomicon scope always
  // offers the authoring affordance even when empty.
  if (!editable && !doc.hasInventory) {
    // Under a "Hosts & inventory" heading with nothing else beneath it, say so.
    return sayEmpty ? <div style={{ color: c.textSec, fontSize: c.fontSm }}>This scope has no inventory file.</div> : null;
  }

  const save = async () => {
    setBusy(true);
    setSaveErr(null);
    setLineErrs([]);
    setNote(null);
    const { error: e } = await api.PUT("/scopes/{scopeId}/inventory", {
      params: { path: { scopeId }, header: csrfHeader },
      body: { raw: rawText, format: "ini" },
    });
    setBusy(false);
    if (e) {
      const body = e as { code?: string; message?: string; errors?: { line?: number; message?: string }[] };
      if (body.code === "inventory_secret_rejected" && body.errors?.length) setLineErrs(body.errors);
      else setSaveErr(body.message ?? errMsg(e));
      return;
    }
    setEditing(false);
    setNote("Inventory saved.");
    await load();
  };
  const importHosts = async () => {
    setBusy(true);
    setNote(null);
    setSaveErr(null);
    const { data, error: e } = await api.POST("/scopes/{scopeId}/inventory/import-hosts", {
      params: { path: { scopeId }, header: csrfHeader },
      body: { overwrite: true },
    });
    setBusy(false);
    if (e) {
      setSaveErr(errMsg(e));
      return;
    }
    const r = data as { created?: number; updated?: number; skipped?: string[] };
    setNote(`Imported to SSH inventory: ${r.created ?? 0} created, ${r.updated ?? 0} updated, ${r.skipped?.length ?? 0} skipped.`);
  };
  const onUpload = (file: File) => {
    file.text().then((t) => {
      setRawText(t);
      setEditing(true);
    });
  };

  const chip = (text: string) => (
    <code
      key={text}
      style={{
        padding: "2px 7px",
        background: c.panel2,
        border: `1px solid ${c.border}`,
        borderRadius: c.radiusChip,
        fontSize: c.fontXs,
        fontFamily: c.mono,
        color: c.textSec,
      }}
    >
      {text}
    </code>
  );
  const varsLine = (vars?: Record<string, string>) =>
    vars && Object.keys(vars).length > 0
      ? Object.entries(vars)
          .map(([k, v]) => `${k}=${v}`)
          .join("  ")
      : "";

  const groups = doc.projection?.groups ?? [];
  const hostsWithVars = (doc.projection?.hosts ?? []).filter((h) => varsLine(h.vars) !== "");

  const noticeStyle = (kind: "info" | "danger"): React.CSSProperties => ({
    padding: "8px 12px",
    borderRadius: c.radiusSurface,
    fontSize: c.fontSm,
    marginBottom: 8,
    border: `1px solid ${kind === "danger" ? c.danger : c.border}40`,
    color: kind === "danger" ? c.danger : c.textSec,
  });

  return (
    <div style={{ marginTop: 14 }}>
      <div style={{ marginBottom: 8, display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
        <span style={fieldLabelStyle("0")}>Ansible inventory</span>
        {doc.hasInventory && (
          <span
            title="The parsed view is a navigational aid. Execution always uses the raw inventory file via ansible -i."
            style={{ fontSize: c.fontXs, fontWeight: 500, color: c.textSec, border: `1px solid ${c.border}`, borderRadius: c.radiusChip, padding: "1px 6px" }}
          >
            advisory — not authoritative
          </span>
        )}
        {editable && !editing && (
          <div style={{ marginLeft: "auto", display: "flex", gap: 6, alignItems: "center" }}>
            <Btn
              small
              onClick={() => {
                setRawText(doc.raw ?? "");
                setEditing(true);
                setLineErrs([]);
                setSaveErr(null);
              }}
            >
              {doc.hasInventory ? "Edit" : "Add inventory"}
            </Btn>
            <Btn small onClick={() => fileInput.current?.click()}>
              Upload…
            </Btn>
            <input
              ref={fileInput}
              type="file"
              accept=".ini,.txt"
              aria-label="Inventory file to upload"
              style={{ display: "none" }}
              onChange={(e) => e.target.files?.[0] && onUpload(e.target.files[0])}
            />
            {doc.hasInventory && doc.parseStatus !== "unavailable" && (
              <Btn small onClick={importHosts} disabled={busy} title="Makes a record on Settings → SSH Targets for each host of the inventory">
                Import as SSH targets
              </Btn>
            )}
          </div>
        )}
      </div>

      {note && <div style={noticeStyle("info")}>{note}</div>}
      {saveErr && <div style={noticeStyle("danger")}>{saveErr}</div>}

      {editing ? (
        <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
          <textarea
            value={rawText}
            onChange={(e) => setRawText(e.target.value)}
            rows={12}
            placeholder={"[web]\nweb1 ansible_host=10.0.0.1 ansible_user=deploy\n\n[web:vars]\ncronomicon_auth_key_env_var=DEPLOY_KEY"}
            style={{ ...inputStyle(), fontFamily: c.mono, fontSize: c.fontSm, resize: "vertical" }}
          />
          {lineErrs.length > 0 && (
            <div style={noticeStyle("danger")}>
              <strong>Secret-bearing inventory rejected.</strong> Reference secrets by env-var NAME, e.g.{" "}
              <code style={{ fontFamily: c.mono, fontSize: c.fontXs }}>{"ansible_become_pass=\"{{ lookup('env','NAME') }}\""}</code>.
              {lineErrs.map((le, i) => (
                <div key={i} style={{ fontFamily: c.mono, fontSize: c.fontXs, marginTop: 2 }}>
                  {le.line != null ? `line ${le.line}: ` : ""}
                  {le.message}
                </div>
              ))}
            </div>
          )}
          <div style={{ display: "flex", gap: 6 }}>
            <Btn small primary onClick={save} disabled={busy}>
              {busy ? "Saving…" : "Save inventory"}
            </Btn>
            <Btn
              small
              onClick={() => {
                setEditing(false);
                setLineErrs([]);
                setSaveErr(null);
              }}
            >
              Cancel
            </Btn>
          </div>
          <div style={{ fontSize: c.fontXs, color: c.textSec }}>
            INI format only. Secret <em>values</em> are rejected — reference keys by env-var NAME. After saving, “Import as SSH targets” makes a record for each of its hosts.
          </div>
        </div>
      ) : !doc.hasInventory ? (
        // VU-14 — this branch only renders for an editable scope, so the header's
        // "Add inventory" is always present; name it rather than repeat it.
        <div style={{ fontSize: c.fontSm, color: c.textSec }}>
          No inventory yet — use <strong>Add inventory</strong> above to target this scope with ansible and import its
          hosts into the SSH registry.
        </div>
      ) : doc.parseStatus === "unavailable" ? (
        <div
          style={{
            padding: "8px 12px",
            border: `1px solid ${c.warning}40`,
            borderLeft: `3px solid ${c.warning}`,
            borderRadius: c.radiusSurface,
            fontSize: c.fontSm,
            color: c.warning,
          }}
        >
          <strong>Preview unavailable.</strong>{" "}
          {doc.parseReason || "the inventory uses a construct outside the supported preview subset"}
          {doc.parseLine ? (
            <>
              {" "}
              (line <code style={{ fontFamily: c.mono, fontSize: c.fontXs }}>{doc.parseLine}</code>)
            </>
          ) : null}
          .
          <span style={{ color: c.textSec, marginLeft: 6 }}>
            The raw inventory still ships to <code style={{ fontFamily: c.mono, fontSize: c.fontXs }}>ansible -i</code>{" "}
            unchanged.
          </span>
        </div>
      ) : (
        <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
          {groups.length === 0 && (
            <div style={{ fontSize: c.fontSm, color: c.textSec }}>No groups — flat host list (see Hosts above).</div>
          )}
          {/* The groups as cards side by side: one full-width card a group read
              as a second list under the first. */}
          <div role="region" aria-label="Inventory groups" tabIndex={0} style={scrollBox(420)}>
          <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fill, minmax(240px, 1fr))", gap: 10, alignItems: "start" }}>
          {groups.map((g) => (
            <div key={g.name} style={{ border: `1px solid ${c.border}`, borderRadius: c.radiusSurface, padding: "8px 10px", background: c.bg, minWidth: 0 }}>
              <div style={{ fontSize: c.fontSm, fontWeight: 600, color: c.text, marginBottom: (g.hosts?.length ?? 0) > 0 ? 6 : 0 }}>
                <span style={{ fontFamily: c.mono }}>[{g.name}]</span>
                {g.children && g.children.length > 0 && (
                  <span style={{ fontWeight: 400, color: c.textSec, marginLeft: 8, fontSize: c.fontXs }}>
                    children: {g.children.join(", ")}
                  </span>
                )}
              </div>
              {(g.hosts ?? []).length > 0 && (
                <div style={{ display: "flex", flexWrap: "wrap", gap: 6 }}>{(g.hosts ?? []).map((h) => chip(h))}</div>
              )}
              {varsLine(g.vars) && (
                <div style={{ fontSize: c.fontXs, color: c.textSec, fontFamily: c.mono, marginTop: 6, overflowWrap: "anywhere" }}>{varsLine(g.vars)}</div>
              )}
            </div>
          ))}
          </div>
          </div>
          {hostsWithVars.length > 0 && (
            <div>
              <div style={fieldLabelStyle("0 0 6px")}>Host variables ({hostsWithVars.length})</div>
              {/* Host and its variables in two aligned columns. */}
              <div role="region" aria-label="Host variables" tabIndex={0} style={{ ...scrollBox(260), display: "grid", gridTemplateColumns: "max-content 1fr", gap: "3px 16px", fontSize: c.fontXs, fontFamily: c.mono }}>
                {hostsWithVars.map((h) => (
                  <Fragment key={h.name}>
                    <span style={{ color: c.text }}>{h.name}</span>
                    <span style={{ color: c.textSec, overflowWrap: "anywhere" }}>{varsLine(h.vars)}</span>
                  </Fragment>
                ))}
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function ScopeFormModal({
  initial,
  existing,
  onClose,
  onSaved,
}: {
  initial: ScopeRow | null;
  existing: ScopeRow[];
  onClose: () => void;
  onSaved: (msg: string, broken?: BrokenRef[]) => void;
}) {
  const isEdit = initial != null;
  const [name, setName] = useState(initial?.scope ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  const [hostsText, setHostsText] = useState((initial?.hosts ?? []).join("\n"));
  const [formError, setFormError] = useState("");
  const [busy, setBusy] = useState(false);
  // GC-6 (v2.2.2) — a scope created by a departmental administrator must land in
  // an agency they hold (before, it landed in none and its own creator could not
  // see it). The same compliance path as secrets, variables and SSH keys: the
  // picker appears for a caller who is not a global administrator for
  // configureApp, on create only.
  const agencyPick = useCreationAgencies(isEdit, "configureApp");

  const [mode, setMode] = useState<"hosts" | "inventory">(initial?.hasInventory ? "inventory" : "hosts");
  const [rawInventory, setRawInventory] = useState("");
  const [lineErrs, setLineErrs] = useState<{ line?: number; message?: string }[]>([]);

  useEffect(() => {
    if (isEdit && initial?.hasInventory && initial.id != null) {
      setBusy(true);
      api.GET("/scopes/{scopeId}/inventory", { params: { path: { scopeId: initial.id } } }).then(({ data, error }) => {
        setBusy(false);
        if (!error && data) {
          const doc = data as InventoryDoc;
          setRawInventory(doc.raw ?? "");
        }
      });
    }
  }, [isEdit, initial]);


  const save = async () => {
    const scopeName = name.trim();
    const hosts = mode === "hosts"
      ? hostsText
          .split("\n")
          .map((h) => h.trim())
          .filter(Boolean)
      : [];
    const rawInv = mode === "inventory" ? rawInventory : "";

    if (!scopeName) {
      setFormError("Scope name is required.");
      return;
    }
    if (!/^[A-Za-z0-9_-]+$/.test(scopeName)) {
      setFormError("Scope names must be alphanumeric (dashes/underscores allowed).");
      return;
    }
    // A scope's name is unique within its agency (2.4.0, I2): two agencies may
    // each have one of a name. The agency is the one chosen (a new scope) or the
    // scope's own (a rename); when it is not known yet, any match is a clash.
    const agencyOf = initial ? (initial.agencies ?? [])[0]?.id : agencyPick.selected;
    const dup = existing.some(
      (s) =>
        s.id !== initial?.id &&
        s.scope.toLowerCase() === scopeName.toLowerCase() &&
        (!agencyOf || (s.agencies ?? []).some((a) => a.id === agencyOf)),
    );
    if (dup) {
      setFormError(`A scope named '${scopeName}' already exists in this agency.`);
      return;
    }
    if (agencyPick.blockedReason) {
      setFormError(agencyPick.blockedReason);
      return;
    }
    // Hosts may be empty (M5): an inventory scope starts empty and its membership
    // comes from the inventory authored in the expanded row.
    setBusy(true);
    setFormError("");
    setLineErrs([]);
    const body = { scope: scopeName, description, hosts, rawInventory: rawInv };
    if (isEdit && initial.id != null) {
      // The name is read-only here: say which one this form was opened on, so
      // a save after someone else renamed it is refused, not a rename back.
      const edit = { ...body, nameAsRead: scopeName };
      const { data, error: e } = await api.PATCH("/scopes/{scopeId}", {
        params: { path: { scopeId: initial.id }, header: csrfHeader },
        body: edit,
      });
      setBusy(false);
      if (e) {
        const errBody = e as { code?: string; message?: string; errors?: { line?: number; message?: string }[] };
        if (errBody.code === "inventory_secret_rejected" && errBody.errors?.length) {
          setLineErrs(errBody.errors);
        } else {
          setFormError(errBody.message ?? errMsg(e));
        }
      } else {
        onSaved(`Scope '${scopeName}' updated.`, (data as { brokenReferences?: BrokenRef[] })?.brokenReferences);
      }
    } else {
      const { error: e } = await api.POST("/scopes", {
        params: { header: csrfHeader },
        body: { ...body, ...agencyPick.body },
      });
      setBusy(false);
      if (e) {
        const errBody = e as { code?: string; message?: string; errors?: { line?: number; message?: string }[] };
        if (errBody.code === "inventory_secret_rejected" && errBody.errors?.length) {
          setLineErrs(errBody.errors);
        } else {
          setFormError(errBody.message ?? errMsg(e));
        }
      } else {
        onSaved(`Scope '${scopeName}' created.`);
      }
    }
  };

  return (
    <Modal
      title={isEdit ? "Edit Scope" : "Add Scope"}
      onClose={onClose}
      /* FX-10 — the actions and the error that explains a disabled Save are pinned
         below the scrolling body, so neither can slide under the fold on a short
         viewport. Everything that grows stays in the body. */
      footer={
        <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
          {formError && <div style={{ fontSize: c.fontSm, color: c.danger }}>{formError}</div>}
          <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
            <Btn onClick={onClose} disabled={busy}>
              Cancel
            </Btn>
            <Btn primary onClick={save} disabled={busy || !!agencyPick.blockedReason}>
              {busy ? "Saving…" : agencyPick.blockedReason ? agencyPick.blockedReason : isEdit ? "Save Changes" : "Create Scope"}
            </Btn>
          </div>
        </div>
      }
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
        <div>
          <label style={labelStyle()}>Name *</label>
          {/* 2.7.1 SR-Q6: a scope is renamed with Rename… on its panel, which
              moves what names it; the editor keeps its name. */}
          <input
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="e.g. Edge-Lab"
            readOnly={isEdit}
            title={isEdit ? "Use Rename… on the scope's panel to change its name" : undefined}
            style={{ ...inputStyle(), ...(isEdit ? { background: c.bg, color: c.textSec } : {}) }}
          />
          {isEdit && (
            <div style={{ marginTop: 4, fontSize: c.fontXs, color: c.textSec }}>To change the name, use Rename… on the scope&rsquo;s panel.</div>
          )}
        </div>
        <div>
          <label style={labelStyle()}>Description</label>
          <input
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            placeholder="Short description of what this scope targets"
            style={inputStyle()}
          />
        </div>
        <div>
          <label style={labelStyle()}>Hosts Input Mode</label>
          <div style={{ display: "flex", gap: 1 }}>
            <button
              type="button"
              onClick={() => setMode("hosts")}
              style={{
                flex: 1,
                padding: "8px 12px",
                border: `1px solid ${c.border}`,
                borderRight: "none",
                borderTopLeftRadius: c.radiusChip,
                borderBottomLeftRadius: c.radiusChip,
                background: mode === "hosts" ? `${c.primary}1a` : "transparent",
                color: mode === "hosts" ? c.primary : c.textSec,
                borderColor: mode === "hosts" ? c.primary : c.border,
                fontWeight: 600,
                fontSize: c.fontSm,
                cursor: "pointer",
                outline: "none",
              }}
            >
              Hosts List
            </button>
            <button
              type="button"
              onClick={() => setMode("inventory")}
              style={{
                flex: 1,
                padding: "8px 12px",
                border: `1px solid ${c.border}`,
                borderTopRightRadius: c.radiusChip,
                borderBottomRightRadius: c.radiusChip,
                background: mode === "inventory" ? `${c.primary}1a` : "transparent",
                color: mode === "inventory" ? c.primary : c.textSec,
                borderColor: mode === "inventory" ? c.primary : c.border,
                fontWeight: 600,
                fontSize: c.fontSm,
                cursor: "pointer",
                outline: "none",
              }}
            >
              Ansible INI Inventory
            </button>
          </div>
        </div>
        {mode === "hosts" ? (
          <div>
            <label style={labelStyle()}>Hosts (one per line)</label>
            <textarea
              value={hostsText}
              onChange={(e) => setHostsText(e.target.value)}
              placeholder={"host1.internal\nhost2.internal"}
              rows={6}
              style={{ ...inputStyle(), fontFamily: c.mono, fontSize: c.fontSm, resize: "vertical" }}
            />
            <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 4 }}>
              Hosts the scope expands to at run time. Empty lines are ignored.
            </div>
          </div>
        ) : (
          <div>
            <label style={labelStyle()}>Ansible INI Inventory</label>
            <textarea
              value={rawInventory}
              onChange={(e) => setRawInventory(e.target.value)}
              placeholder={"[web]\nweb1.internal\nweb2.internal\n\n[web:vars]\nsome_var=some_val"}
              rows={6}
              style={{ ...inputStyle(), fontFamily: c.mono, fontSize: c.fontSm, resize: "vertical" }}
            />
            <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 4 }}>
              INI format only. Secret <em>values</em> are rejected — reference keys by env-var NAME.
            </div>
            {lineErrs.length > 0 && (
              <div
                style={{
                  padding: "8px 12px",
                  borderRadius: c.radiusSurface,
                  fontSize: c.fontSm,
                  marginTop: 8,
                  border: `1px solid ${c.danger}40`,
                  color: c.danger,
                }}
              >
                <strong>Secret-bearing inventory rejected.</strong> Reference secrets by env-var NAME, e.g.{" "}
                <code style={{ fontFamily: c.mono, fontSize: c.fontXs }}>{"ansible_become_pass=\"{{ lookup('env','NAME') }}\""}</code>.
                {lineErrs.map((le, i) => (
                  <div key={i} style={{ fontFamily: c.mono, fontSize: c.fontXs, marginTop: 2 }}>
                    {le.line != null ? `line ${le.line}: ` : ""}
                    {le.message}
                  </div>
                ))}
              </div>
            )}
          </div>
        )}
        <CreationAgencyPicker label="scope" pick={agencyPick} />
      </div>
    </Modal>
  );
}
