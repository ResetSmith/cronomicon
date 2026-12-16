import { Fragment, useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { allReadable, api } from "../../api/client";
import { GLOBAL_AGENCY } from "../../api/access";
import { administrationLabel, globalAgencyName } from "../../globalName";
import { globalOnly } from "../../api/globalAdmin";
import { useGet, rows, useTableSort } from "../../hooks";
import { type SortColumn } from "../../utils/sort";
import { c } from "../../theme";
import { DOC_LINKS } from "../../components/docLinks";
import { DetailCell, DetailPanel, ExpandChevron, InlineLoading, SkeletonRows, SortableLabel, DocLink } from "../../components/ui";
import { RefreshScope } from "../../components/RefreshScope";
import { REPAIR_HINT, RepairDialog, vaultChangesOf, type RepairBody, type VaultChange } from "../../components/RepairDialog";
import {
  Btn,
  Chevron,
  ConfirmDialog,
  Modal,
  Notice,
  SearchBar,
  csrfHeader,
  errMsg,
  fmtDate,
  inputStyle,
  labelStyle,
  tdStyle,
  thStyle,
} from "../envvars/ui";

interface AgencyRow {
  id?: string;
  name: string;
  description?: string | null;
  onlineRunnerCount?: number; // M4 coverage — 0 means jobs bound here will wait
  // 2.5.0 C6 (QT-1): the agency's own concurrency cap; null is none.
  maxConcurrent?: number | null;
  createdBy?: string;
  lastModifiedAt?: string;
  // R8 — what the caller may do with this row, from the server.
  canEdit?: boolean;
  canDelete?: boolean;
  canRepair?: boolean;
}

// Sortable columns (Phase 2, the sorting-update plan §3.2), driven by
// useTableSort. Online runners sorts by the same count the cell shows (missing
// counts render as 0, so they sort as 0 too); Description and the expand /
// actions columns stay unsortable.
const SORT_COLS: SortColumn<AgencyRow>[] = [
  { key: "name", get: (a) => a.name, type: "text" },
  { key: "runners", get: (a) => a.onlineRunnerCount ?? 0, type: "number" },
  { key: "modified", get: (a) => a.lastModifiedAt, type: "date" },
];

// AgenciesTab — the agency (network-isolation zone) catalog (agency-support.md M1).
// Operator-managed registry. Since RB-22 each row EXPANDS INTO AN EDITOR for what
// the agency contains — the job the deleted Membership matrix used to do, done
// agency-first so the thing being edited stays named on screen.
//
// T4.2/T4.3: each row expands into what the agency actually CONTAINS, and states
// the trap the originating investigation hit — an agency with no online runner
// queues every run targeting it, forever. That was previously visible only on an
// individual run, which is exactly why it cost someone a debugging session.
// `canEdit` is configureApp SOMEWHERE and decides whether the mutation controls
// exist. `globalAdmin` (GC, v2.2.2) is configureApp on every agency, which is
// what the agency CATALOG now needs — an agency is the unit access is divided
// by, so creating, renaming or deleting one, and moving a SCOPE into or out of
// one, is not something an administrator of a single agency may do. Those
// controls stay, disabled with the reason. Secret, variable, key and runner
// membership is unchanged: still judged per agency by the server.
export function AgenciesTab({
  canEdit,
  globalAdmin,
  rolesAdmin = false,
}: {
  canEdit: boolean;
  /** A global administrator for configureApp: the catalog, Vault paths, and a repair of what an agency holds. */
  globalAdmin: boolean;
  /** A global administrator for manageRoles: an agency's group list (2.5.0 C5, GA-1). */
  rolesAdmin?: boolean;
}) {
  const globalWhy = globalOnly(globalAdmin);
  const rowWhy = (a: AgencyRow, flag: boolean | undefined): string =>
    globalWhy || (flag === false ? (a.id === GLOBAL_AGENCY ? `${a.name} is built in: it may be renamed, never deleted.` : "You cannot change this agency.") : "");
  const [dep, setDep] = useState(0);
  const { data, error, loading } = useGet<unknown>(() => api.GET("/agencies"), [dep]);
  const items = rows<AgencyRow>(data);

  const [search, setSearch] = useState("");
  const [adding, setAdding] = useState(false);
  const [editing, setEditing] = useState<AgencyRow | null>(null);
  const [deleting, setDeleting] = useState<AgencyRow | null>(null);
  const [busy, setBusy] = useState(false);
  const [expanded, setExpanded] = useState<string | null>(null);
  const [notice, setNotice] = useState<{ kind: "info" | "error"; text: string } | null>(null);

  const refetch = () => {
    setExpanded(null);
    setDep((n) => n + 1);
  };

  // 2.5.3 CA-16: the catalog lists the agencies; Central, the installation's
  // administration, is shown apart (renamed there, never deleted).
  const central = items.find((a) => a.id === GLOBAL_AGENCY);
  const ordinary = items.filter((a) => a.id !== GLOBAL_AGENCY);
  const filtered = ordinary.filter(
    (a) =>
      !search ||
      a.name.toLowerCase().includes(search.toLowerCase()) ||
      (a.description || "").toLowerCase().includes(search.toLowerCase()),
  );

  // Sort after the search filter (§3.1).
  const sort = useTableSort(filtered, SORT_COLS, { key: "name", dir: "asc" }, { tableId: "agencies" });

  const doDelete = async () => {
    if (deleting?.id == null) return;
    setBusy(true);
    const { error: e } = await api.DELETE("/agencies/{agencyId}", {
      params: { path: { agencyId: deleting.id }, header: csrfHeader },
    });
    setBusy(false);
    setNotice(
      e
        ? { kind: "error", text: `Delete failed: ${errMsg(e)}` }
        : { kind: "info", text: `Agency deleted: ${deleting.name}` },
    );
    setDeleting(null);
    if (!e) refetch();
  };

  return (
    <div>
      {notice && (
        <Notice kind={notice.kind} onDismiss={() => setNotice(null)}>
          {notice.text}
        </Notice>
      )}
      <div style={{ marginBottom: 12, color: c.textSec, fontSize: c.fontSm, lineHeight: 1.55 }}>
        An agency is a department&rsquo;s isolation zone. Every scope, secret, variable, SSH key, host record and
        runner belongs to exactly one. A run goes only to a runner that serves its agency, and receives only that
        agency&rsquo;s secrets and keys.{" "}
        <strong>Expand a row to see and edit what it contains.</strong> To go the other way — which agency one secret,
        variable, key, scope or runner belongs to — that row&rsquo;s own catalog carries an Agency column.{" "}
        <DocLink href={DOC_LINKS.agencies}>How membership and ownership work</DocLink>
      </div>
      {central && (
        <div
          data-testid="central-apart"
          style={{ display: "flex", alignItems: "center", gap: 12, marginBottom: 12, padding: "10px 14px", border: `1px solid ${c.border}`, borderRadius: c.radiusSurface, background: c.panel }}
        >
          <div style={{ flex: 1, fontSize: c.fontSm, color: c.textSec, lineHeight: 1.5 }}>
            <strong style={{ color: c.text }}>{administrationLabel(central.name)}</strong> — the installation&rsquo;s own: it
            runs nothing, and holds the installation&rsquo;s notices, change log, alert rules and calendar catalogue. It
            may be renamed, never deleted.
          </div>
          {canEdit && (
            <Btn small onClick={() => setEditing(central)} disabled={!!rowWhy(central, central.canEdit)} title={rowWhy(central, central.canEdit) || undefined}>
              Rename
            </Btn>
          )}
        </div>
      )}
      <div style={{ display: "flex", gap: 8, marginBottom: 16 }}>
        <div style={{ flex: 1 }}>
          <SearchBar value={search} onChange={setSearch} placeholder="Search agencies by name or description..." />
        </div>
        {canEdit && (
          <Btn primary onClick={() => setAdding(true)} disabled={!!globalWhy} title={globalWhy || undefined}>
            + Add Agency
          </Btn>
        )}
      </div>

      {loading && <div style={{ padding: 16 }}><SkeletonRows rows={5} /></div>}
      {error && <div style={{ color: c.danger }}>Error: {error}</div>}
      {/* VU-14 — "No agencies yet." was also what a no-match search returned. The
          two states now differ, and each carries the control that resolves it:
          Add Agency (the same handler as the toolbar, hidden without ConfigureApp)
          or the search back. */}
      {!loading && !error && filtered.length === 0 && (
        <div style={{ color: c.textSec }}>
          {ordinary.length === 0 ? (
            <>
              <div>No agencies yet. Work happens in an agency: create the first one.</div>
              {canEdit && (
                <div style={{ marginTop: 12 }}>
                  <Btn small onClick={() => setAdding(true)} disabled={!!globalWhy} title={globalWhy || undefined}>
                    Add an agency
                  </Btn>
                </div>
              )}
            </>
          ) : (
            <>
              <div>No agencies match “{search.trim()}”.</div>
              <div style={{ marginTop: 12 }}>
                <Btn small onClick={() => setSearch("")}>
                  Clear search
                </Btn>
              </div>
            </>
          )}
        </div>
      )}
      {/* 2.5.0 C7.4 (question 97): the one view whose counts span agencies.
          A global administrator reads them all; anyone else reads what their
          grants reach (CF-1), and the counts are of that. */}
      {filtered.length > 0 && !globalAdmin && (
        <div role="note" style={{ fontSize: c.fontXs, color: c.textSec, marginBottom: 8 }}>
          The counts and lists here are of what you may read: an agency you hold no grant on shows less than it has.
        </div>
      )}
      {filtered.length > 0 && (
        <div style={{ overflowX: "auto" }}>
          {/* The table's own sideways scroll, which an open row's DetailCell holds itself to (2.5.2). */}
          <table style={{ width: "100%", borderCollapse: "collapse", fontSize: c.fontBody }}>
            <thead>
              <tr style={{ color: c.textSec, textAlign: "left", borderBottom: `1px solid ${c.border}` }}>
                <th style={{ ...thStyle(), width: 44 }}></th>
                <th
                  onClick={() => sort.toggle("name")}
                  title="Sort by Name"
                  aria-sort={sort.ariaSort("name")}
                  style={{ ...thStyle(), cursor: "pointer", color: sort.isActive("name") ? c.text : c.textSec }}
                >
                  <SortableLabel label="Name" active={sort.isActive("name")} dir={sort.sortDir} />
                </th>
                <th style={thStyle()}>Description</th>
                <th
                  onClick={() => sort.toggle("runners")}
                  title="Sort by Online runners"
                  aria-sort={sort.ariaSort("runners")}
                  style={{ ...thStyle(), cursor: "pointer", color: sort.isActive("runners") ? c.text : c.textSec }}
                >
                  <SortableLabel label="Online runners" active={sort.isActive("runners")} dir={sort.sortDir} />
                </th>
                <th
                  onClick={() => sort.toggle("modified")}
                  title="Sort by Last Modified"
                  aria-sort={sort.ariaSort("modified")}
                  style={{ ...thStyle(), cursor: "pointer", color: sort.isActive("modified") ? c.text : c.textSec }}
                >
                  <SortableLabel label="Last Modified" active={sort.isActive("modified")} dir={sort.sortDir} />
                </th>
                <th style={thStyle()}></th>
              </tr>
            </thead>
            <tbody>
              {sort.sorted.map((a) => {
                const isExp = a.id != null && expanded === a.id;
                const noRunners = (a.onlineRunnerCount ?? 0) === 0;
                return (
                  <Fragment key={a.id ?? a.name}>
                    <tr
                      onClick={() => setExpanded(isExp ? null : (a.id ?? null))}
                      style={{ borderBottom: isExp ? "none" : `1px solid ${c.border}`, cursor: "pointer", background: isExp ? c.primaryBg : "transparent" }}
                    >
                      <td style={{ ...tdStyle(), borderBottom: "none", textAlign: "center" }}>
                        <Chevron open={isExp} />
                      </td>
                      <td style={{ ...tdStyle(), borderBottom: "none", fontWeight: 600 }}>{a.name}</td>
                      <td style={{ ...tdStyle(), borderBottom: "none", color: c.textSec, fontSize: c.fontSm }}>{a.description || "—"}</td>
                      <td style={{ ...tdStyle(), borderBottom: "none", fontSize: c.fontSm }}>
                        <span style={{ fontWeight: 600, color: noRunners ? c.warning : c.text }}>
                          {a.onlineRunnerCount ?? 0}
                        </span>
                        {noRunners && (
                          <span style={{ color: c.warning, fontSize: c.fontXs, marginLeft: 6 }}>runs will queue</span>
                        )}
                      </td>
                      <td style={{ ...tdStyle(), borderBottom: "none", color: c.textSec, fontSize: c.fontSm }}>{fmtDate(a.lastModifiedAt)}</td>
                      <td style={{ ...tdStyle(), borderBottom: "none" }} onClick={(e) => e.stopPropagation()}>
                        {canEdit && (
                          <div style={{ display: "flex", gap: 6, justifyContent: "flex-end" }}>
                            {/* R8 — the row says what the caller may do with it;
                                the built-in agency is renamed (2.5.2 GR), never deleted. */}
                            <Btn onClick={() => setEditing(a)} disabled={!!rowWhy(a, a.canEdit)} title={rowWhy(a, a.canEdit) || undefined}>
                              Edit
                            </Btn>
                          </div>
                        )}
                      </td>
                    </tr>
                    {isExp && a.id != null && (
                      <tr style={{ background: c.primaryBg, borderBottom: `1px solid ${c.border}` }}>
                        <td style={{ borderBottom: "none" }} />
                        <DetailCell colSpan={5} padding="2px 16px 16px" cellStyle={{ borderBottom: "none" }} onClick={(e) => e.stopPropagation()}>
                          <RefreshScope>
                          <AgencyDetailPanel agencyId={a.id} canEdit={canEdit} globalAdmin={globalAdmin} rolesAdmin={rolesAdmin} maxConcurrent={a.maxConcurrent ?? null} onMembersChanged={() => setDep((n) => n + 1)} />
                          </RefreshScope>
                          {/* 2.6.2 — Delete is here and not on the row (the owner), as a scope's is. */}
                          {canEdit && (
                            <div style={{ display: "flex", justifyContent: "flex-end", marginTop: 16 }}>
                              <Btn dangerQuiet onClick={() => setDeleting(a)} disabled={!!rowWhy(a, a.canDelete)} title={rowWhy(a, a.canDelete) || undefined}>
                                Delete Agency
                              </Btn>
                            </div>
                          )}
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

      {(adding || editing) && (
        <AgencyFormModal
          initial={editing}
          rolesAdmin={rolesAdmin}
          onClose={() => {
            setAdding(false);
            setEditing(null);
          }}
          onSaved={(text) => {
            setAdding(false);
            setEditing(null);
            setNotice({ kind: "info", text });
            refetch();
          }}
        />
      )}

      {deleting && (
        <ConfirmDialog
          title="Delete Agency"
          message={
            <>
              Delete agency <code style={{ fontFamily: c.mono }}>{deleting.name}</code>, with its repository? An agency
              is deleted only when it is empty: what its repository supplied goes with it (it is all still in Git), and
              anything else it holds — definitions or calendars built in the app, scopes, secrets, keys, runners, host
              records, grants — keeps it, and is named.
              {deleting.id && <AgencyCAsNote agencyId={deleting.id} />}
            </>
          }
          confirmLabel="Delete"
          busy={busy}
          onConfirm={doDelete}
          onCancel={() => setDeleting(null)}
        />
      )}
    </div>
  );
}

export function AgencyFormModal({
  initial,
  onClose,
  onSaved,
  rolesAdmin = false,
  onCreated,
}: {
  initial: AgencyRow | null;
  onClose: () => void;
  onSaved: (msg: string) => void;
  /**
   * A global administrator for manageRoles: may name the new agency's
   * administrators' AD group (2.5.6 ON-1). Without it the field is shown
   * disabled, with the reason.
   */
  rolesAdmin?: boolean;
  /** Called with the new agency's id once it is created; the form then opens it instead of saying it was saved. */
  onCreated?: (id: string) => void;
}) {
  const isEdit = initial != null;
  const [name, setName] = useState(initial?.name ?? "");
  const [description, setDescription] = useState(initial?.description ?? "");
  // An agency connects its repository now or later (2.5.1, SG-40): given
  // here, it is tested (it answers; a token that can read is enough since
  // 2.6.0) before anything is written; left out, the agency's administrator connects it in
  // Settings → Repositories.
  const [withRepo, setWithRepo] = useState(false);
  const [repoUrl, setRepoUrl] = useState("");
  const [pat, setPat] = useState("");
  const [branch, setBranch] = useState("main");
  const [adminGroup, setAdminGroup] = useState("");
  const [createdId, setCreatedId] = useState<string | null>(null);
  const [formError, setFormError] = useState("");
  const [busy, setBusy] = useState(false);

  const save = async () => {
    if (!name.trim()) {
      setFormError("Name is required");
      return;
    }
    if (!isEdit && withRepo && (!repoUrl.trim() || !pat)) {
      setFormError("Give the repository's URL and a token that can read it, or close the repository section to connect it later.");
      return;
    }
    setBusy(true);
    const body = { name: name.trim(), description: description || null };
    // 2.5.6 ON-1: the server lists the group on the agency and grants it admin
    // there, after the agency and its repository; a failure of that last step
    // leaves the agency, and comes back as adminGroupWarning.
    const group = rolesAdmin ? adminGroup.trim() : "";
    const res =
      isEdit && initial.id != null
        ? await api.PUT("/agencies/{agencyId}", { params: { path: { agencyId: initial.id }, header: csrfHeader }, body })
        : await api.POST("/agencies", {
            params: { header: csrfHeader },
            body: {
              ...body,
              ...(group ? { adminGroup: group } : {}),
              ...(withRepo
                ? { repository: { repoUrl: repoUrl.trim(), pat, writeBranch: branch.trim() || "main", webhookEnabled: true, webhookEvents: { push: true, mr: true, tag: true } } }
                : {}),
            },
          });
    const created = (!res.error && !isEdit ? (res.data as { id?: string; adminGroupWarning?: string } | undefined) : undefined) ?? {};
    const warning = created.adminGroupWarning ?? "";
    if (!res.error && !isEdit && onCreated) {
      const id = created.id ?? "";
      setBusy(false);
      if (warning) {
        // Created: a second Save would create it again. The form only opens it.
        setCreatedId(id);
        setFormError(warning);
        return;
      }
      onCreated(id);
      return;
    }
    setBusy(false);
    const also = warning ? ` ${warning}` : "";
    if (res.error) setFormError(errMsg(res.error));
    else if (isEdit) onSaved(`Agency updated: ${name.trim()}`);
    else if (withRepo) onSaved(`Agency created: ${name.trim()}.${also}`);
    else
      onSaved(
        `Agency created: ${name.trim()}. It has no repository yet: its administrator connects one in Settings → Repositories. ` +
          `Until then it has no files to sync; what is built in the app works without one.${also}`,
      );
  };
  const groupWhy = globalOnly(rolesAdmin, "Only a global administrator (a role on every agency) can name who administers an agency.");

  return (
    <Modal
      title={isEdit ? "Edit Agency" : "New Agency"}
      onClose={onClose}
      /* FX-10 — the actions and the error that explains a disabled Save are pinned
         below the scrolling body, so neither can slide under the fold on a short
         viewport. Everything that grows stays in the body. */
      footer={
        <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
          {formError && <div style={{ fontSize: c.fontSm, color: c.danger }}>{formError}</div>}
          {createdId ? (
            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
              <Btn primary onClick={() => onCreated?.(createdId)}>Open {name.trim()}</Btn>
            </div>
          ) : (
            <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
              <Btn onClick={onClose} disabled={busy}>
                Cancel
              </Btn>
              <Btn primary onClick={save} disabled={busy}>
                {busy ? "Saving…" : isEdit ? "Save Changes" : "Save Agency"}
              </Btn>
            </div>
          )}
        </div>
      }
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
        <div>
          <label style={labelStyle()}>Name *</label>
          <input
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="e.g. agency-alpha"
            style={inputStyle()}
          />
        </div>
        <div>
          <label style={labelStyle()}>Description</label>
          <input
            value={description ?? ""}
            onChange={(e) => setDescription(e.target.value)}
            placeholder="Optional — which network / tenant is this?"
            style={inputStyle()}
          />
        </div>
        {!isEdit && (
          <div>
            <label style={labelStyle()}>Administrators' AD group (optional)</label>
            <input
              aria-label="Administrators' AD group"
              value={adminGroup}
              onChange={(e) => setAdminGroup(e.target.value)}
              placeholder="e.g. ops-admins"
              disabled={!!groupWhy}
              title={groupWhy || undefined}
              style={inputStyle()}
            />
            <div style={{ fontSize: c.fontSm, color: c.textSec, marginTop: 4 }}>
              {groupWhy ||
                "Its members administer the agency: the group is put on the agency's group list and given the admin role there. More groups and roles are added in Settings → Users & Access."}
            </div>
          </div>
        )}
        {!isEdit && (
          <button
            type="button"
            aria-expanded={withRepo}
            onClick={() => setWithRepo((v) => !v)}
            style={{ display: "flex", alignItems: "center", gap: 8, background: "none", border: "none", padding: 0, cursor: "pointer", color: c.text, fontSize: c.fontSm, fontWeight: 600, textAlign: "left" }}
          >
            <ExpandChevron open={withRepo} />
            Connect its repository now (optional)
          </button>
        )}
        {!isEdit && !withRepo && (
          <div style={{ fontSize: c.fontSm, color: c.textSec }}>
            Its administrator can connect it later, with the agency's own token, in Settings → Repositories. Until then the
            agency has no files to sync; what is built in the app works without one.
          </div>
        )}
        {!isEdit && withRepo && (
          <>
            <div style={{ fontSize: c.fontSm, color: c.textSec }}>
              Its repository: where its scripts live, and the definitions it keeps as files. The host must be on the
              allowed hosts (Settings → Repositories). Read access is enough for the token: Cronomicon reads the
              repository and never pushes to it.
            </div>
            <div>
              <label style={labelStyle()}>Repository URL *</label>
              <input aria-label="Repository URL" value={repoUrl} onChange={(e) => setRepoUrl(e.target.value)} placeholder="https://gitlab.example.org/ops/definitions.git" style={inputStyle()} />
            </div>
            <div>
              <label style={labelStyle()}>Token *</label>
              <input aria-label="Token" type="password" value={pat} onChange={(e) => setPat(e.target.value)} style={inputStyle()} />
            </div>
            <div>
              <label style={labelStyle()}>Working Branch</label>
              <input aria-label="Working Branch" value={branch} onChange={(e) => setBranch(e.target.value)} style={inputStyle()} />
            </div>
          </>
        )}
      </div>
    </Modal>
  );
}

// AgencyDetailPanel answers "what is in this agency, and will anything actually
// run here?" (T4.2/T4.3) — and since RB-22, edits the answer in place.
//
// This panel replaced the Membership matrix tab. The matrix was rows × agency-
// columns over EVERY isolated entity, and at two dozen departments its name cell
// scrolled away while you ticked checkboxes — the same horizontal wall as the
// deleted Scope Restrictions grid, with far more rows. Working agency-first keeps
// both name and membership on screen at once, because the question an operator
// actually brings is "what does Tax contain?", not "show me everything times
// everything".
//
// Writes go through PUT /agencies/{id}/members, the agency-scoped setter: it
// touches only this agency's rows, so two admins editing two different
// departments cannot race on the same entity — the lost-update hazard a
// read-modify-write through the entity-centric setters would reintroduce.
function AgencyDetailPanel({ agencyId, canEdit, globalAdmin, rolesAdmin = false, maxConcurrent = null, onMembersChanged }: {
  agencyId: string;
  canEdit: boolean;
  /** The agency's own concurrency cap, from its row (2.5.0 C6); null is none. */
  maxConcurrent?: number | null;
  /** A global administrator for manageRoles lists the agency's groups (GA-1). */
  rolesAdmin?: boolean;
  /** A global administrator assigns an agency its Vault paths (LR-80). Moving a
   *  scope is no longer theirs alone: since v2.3.0 it follows the same rule as
   *  a secret or a key (authority over both agencies), which the server checks. */
  globalAdmin: boolean;
  onMembersChanged?: () => void;
}) {
  interface Member {
    kind: string;
    id: string;
    name: string;
    scope?: string;
    status?: string;
  }
  interface Detail {
    members?: Member[];
    onlineRunners?: number;
    queuedRuns?: number;
  }
  // Candidates for the add-picker come from the same matrix endpoint the deleted
  // tab used — the UI went, the data source stayed. Row names are needed for the
  // picker; the matrix is the one endpoint that has every kind's catalog with
  // names in a single fetch.
  interface MatrixRowT {
    kind: string;
    id: string;
    name: string;
    scope?: string;
    agencyIds?: string[];
  }
  const { data, error, loading } = useGet<Detail>(
    () => api.GET("/agencies/{agencyId}", { params: { path: { agencyId } } }),
    [agencyId],
  );
  const { data: matrixData } = useGet<{ rows?: MatrixRowT[] }>(
    () => (canEdit ? api.GET("/agency-matrix") : Promise.resolve({ data: { rows: [] } } as never)),
    [agencyId, canEdit],
  );
  // Server truth after a save — the endpoint returns the resulting AgencyDetail,
  // so the panel re-renders from the response without a second fetch.
  const [saved, setSaved] = useState<Detail | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [err, setErr] = useState<string | null>(null);
  // Any addition or removal changes some object's agency: a global
  // administrator's repair, with a reason (2.4.0 I4, IN-7; question 48). The
  // change waits here for the reason.
  const [pending, setPending] = useState<{ desired: { kind: string; id: string }[]; busyKey: string; title: string; message: string; confirm: string } | null>(null);
  const [repairErr, setRepairErr] = useState("");
  // An addition or removal that takes a Vault-backed row to another Vault
  // waits for "Move anyway" (2.5.1 SG6.2).
  const [vaultChanges, setVaultChanges] = useState<VaultChange[] | null>(null);
  if (loading) return <InlineLoading />;
  if (error) return <div style={{ fontSize: c.fontSm, color: c.danger }}>Could not load this agency: {error}</div>;

  const detail = saved ?? data;
  const members = detail?.members ?? [];
  const online = detail?.onlineRunners ?? 0;
  const queued = detail?.queuedRuns ?? 0;
  const groups: { kind: string; label: string }[] = [
    { kind: "scope", label: "Scopes" },
    { kind: "secret", label: "Secrets" },
    { kind: "env-var", label: "Variables" },
    { kind: "ssh-credential", label: "SSH Keys" },
    { kind: "runner", label: "Runners" },
  ];

  const save = async (rep: RepairBody) => {
    if (!pending) return;
    const { desired, busyKey } = pending;
    setBusy(busyKey);
    setErr(null);
    setRepairErr("");
    type MemberRef = { kind: "scope" | "secret" | "env-var" | "ssh-credential" | "runner"; id: string };
    const { data: next, error: e } = await api.PUT("/agencies/{agencyId}/members", {
      params: { path: { agencyId }, header: csrfHeader },
      body: { members: desired as MemberRef[], ...rep },
    });
    setBusy(null);
    const changes = vaultChangesOf(e);
    if (changes) {
      setVaultChanges(changes);
      return;
    }
    if (e) {
      setRepairErr(errMsg(e));
      return;
    }
    setPending(null);
    setVaultChanges(null);
    setSaved(next as Detail);
    // The parent's runner-count column derives from membership; nudge it.
    onMembersChanged?.();
  };

  const remove = (m: Member) => {
    setRepairErr("");
    setVaultChanges(null);
    setPending({
      desired: members.filter((x) => !(x.kind === m.kind && x.id === m.id)).map((x) => ({ kind: x.kind, id: x.id })),
      busyKey: `${m.kind}-${m.id}`,
      title: `Remove ${m.name} from this agency?`,
      message: `${m.name} is still in several agencies, from before 2.3.0. Removing it here leaves it with the others, and this agency's runs stop resolving it.`,
      confirm: "Remove",
    });
  };
  const add = (kind: string, id: string, name: string) => {
    setRepairErr("");
    setVaultChanges(null);
    setPending({
      desired: [...members.map((x) => ({ kind: x.kind, id: x.id })), { kind, id }],
      busyKey: `add-${kind}`,
      title: `Give ${name} to this agency?`,
      message: `${name} is ${globalAgencyName()}'s, which runs nothing, so no run uses it. Adding it here makes this agency its owner, and this agency's runs can bind it.`,
      confirm: "Give it to this agency",
    });
  };

  // What can be ADDED here is what is Global's (one agency per row since
  // v2.3.0): the add takes it out of Global. A row that is another agency's is
  // moved on the row itself, not from this list, and would be refused.
  const candidates = (kind: string): MatrixRowT[] => {
    const mine = new Set(members.filter((m) => m.kind === kind).map((m) => m.id));
    return (matrixData?.rows ?? []).filter(
      (r) => r.kind === kind && !mine.has(r.id) && (r.agencyIds ?? []).every((a) => a === GLOBAL_AGENCY),
    );
  };

  return (
    // EP-4 Shape A — the agency detail plus the runner-agency matrix behind it.
    <DetailPanel style={{ display: "flex", flexDirection: "column", gap: 12 }}>
      {err && (
        <Notice kind="error" onDismiss={() => setErr(null)}>
          {err}
        </Notice>
      )}
      {online === 0 && (
        <div
          style={{
            fontSize: c.fontSm,
            color: c.text,
            background: c.warningBg,
            border: `1px solid ${c.warning}55`,
            borderRadius: c.radiusSurface,
            padding: "8px 12px",
            lineHeight: 1.55,
          }}
        >
          ⚠ <strong>No online runner serves this agency.</strong> Every run whose scope belongs here stays{" "}
          <em>queued indefinitely</em> — it is not failed, so nothing alerts, and the only other place this shows
          is one run's status line at a time.{" "}
          {queued > 0 ? (
            <>
              <strong>
                {queued} run{queued === 1 ? " is" : "s are"} waiting right now.
              </strong>
            </>
          ) : (
            <>Nothing is waiting yet.</>
          )}{" "}
          <Link to="/runners" style={{ color: c.primary }}>
            Enrol a runner for this agency
          </Link>{" "}
          (Runners → Add Runner, with this agency as its owner), or bring one of its runners back online.
        </div>
      )}
      {online > 0 && (
        <div style={{ fontSize: c.fontSm, color: c.textSec }}>
          <strong style={{ color: c.text }}>{online}</strong> online runner{online === 1 ? "" : "s"} serve this
          agency
          {queued > 0 ? `, with ${queued} run${queued === 1 ? "" : "s"} queued.` : "; nothing is waiting."}
        </div>
      )}

      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(220px, 1fr))", gap: 12 }}>
        {groups.map((g) => {
          const mine = members.filter((m) => m.kind === g.kind);
          const avail = canEdit ? candidates(g.kind) : [];
          // Runners are not members to add or remove here (v2.3.0, MA-11): an
          // agent serves the agency whose token it enrolled with. The list is
          // shown, and the Runners page is where one is enrolled or removed.
          const readOnly = g.kind === "runner";
          // ADDING here takes one of Global's rows out of Global: a repair, a
          // global administrator's (configureApp on every agency) whatever the
          // kind. For anyone else it is disabled with why.
          const why = globalAdmin ? "" : `Adding one of ${globalAgencyName()}'s here changes its agency. ${REPAIR_HINT}`;
          // REMOVING is possible only for a row still in several agencies (from
          // before 2.3.0): a row in one agency cannot be left in none, and one
          // this agency owns is moved, not removed. So the control exists only
          // where there is something it can do.
          const removable = (m: Member) =>
            ((matrixData?.rows ?? []).find((r) => r.kind === m.kind && r.id === m.id)?.agencyIds ?? []).length > 1;
          return (
            <div key={g.kind}>
              <div style={{ fontSize: c.fontXs, fontFamily: c.sansCond, fontWeight: 700, color: c.textMuted, textTransform: "uppercase", letterSpacing: 0.7, marginBottom: 6 }}>
                {g.label} ({mine.length})
              </div>
              {mine.length === 0 && !canEdit && <div style={{ fontSize: c.fontSm, color: c.textMuted }}>—</div>}
              {mine.length > 0 && (
                <div style={{ display: "flex", flexWrap: "wrap", gap: 5, marginBottom: canEdit ? 6 : 0 }}>
                  {mine.map((m) => (
                    <span
                      key={`${m.kind}-${m.id}`}
                      title={m.scope ? `scope ${m.scope}` : m.status ? `status ${m.status}` : undefined}
                      style={{
                        padding: "2px 8px",
                        borderRadius: c.radiusChip,
                        fontSize: c.fontXs,
                        fontFamily: c.mono,
                        background: c.panel2,
                        border: `1px solid ${c.border}`,
                        color: m.status && m.status !== "online" ? c.textMuted : c.text,
                        display: "inline-flex",
                        alignItems: "center",
                        gap: 5,
                      }}
                    >
                      {m.name}
                      {m.scope && <span style={{ color: c.textSec }}>@{m.scope}</span>}
                      {canEdit && globalAdmin && !readOnly && removable(m) && (
                        <button
                          onClick={() => remove(m)}
                          disabled={busy != null}
                          aria-label={`Remove ${m.name} from this agency`}
                          title={`${m.name} is still in several agencies. Remove it from this one.`}
                          style={{
                            border: "none",
                            background: "transparent",
                            color: busy === `${m.kind}-${m.id}` ? c.textMuted : c.textSec,
                            cursor: busy != null ? "default" : "pointer",
                            padding: 0,
                            fontSize: c.fontXs,
                            lineHeight: 1,
                          }}
                        >
                          ✕
                        </button>
                      )}
                    </span>
                  ))}
                </div>
              )}
              {readOnly && (
                <div style={{ fontSize: c.fontXs, color: c.textMuted }}>
                  The runners that serve this agency.{" "}
                  <Link to="/runners" style={{ color: c.primary }}>
                    Enrol or remove one on Runners
                  </Link>
                  .
                </div>
              )}
              {canEdit && !readOnly && (
                <select
                  value=""
                  disabled={busy != null || avail.length === 0 || !!why}
                  title={why || undefined}
                  aria-label={`Add a ${g.label.replace(/s$/, "").toLowerCase()} to this agency`}
                  onChange={(e) => {
                    const r = avail.find((x) => x.id === e.target.value);
                    if (r) add(g.kind, r.id, r.name);
                  }}
                  style={{
                    ...inputStyle(),
                    width: "100%",
                    fontSize: c.fontXs,
                    padding: "3px 6px",
                    cursor: why ? "not-allowed" : avail.length === 0 ? "default" : "pointer",
                    color: c.textSec,
                  }}
                >
                  <option value="">{avail.length === 0 ? `Nothing of ${globalAgencyName()}'s to add` : `+ Add one of ${globalAgencyName()}'s…`}</option>
                  {avail.map((r) => (
                    <option key={r.id} value={r.id}>
                      {r.name}
                      {r.scope ? ` @${r.scope}` : ""}
                    </option>
                  ))}
                </select>
              )}
            </div>
          );
        })}
      </div>
      <div style={{ fontSize: c.fontXs, color: c.textMuted }}>
        A scope, secret, variable and key belongs to exactly one agency, and another agency gets one by a copy. A global
        administrator can repair a placement that was a mistake: add one of {globalAgencyName()}'s here, which makes this agency its
        owner, or change its agency on the row itself. A repair asks for a reason, written to the audit log.
      </div>
      {pending && (
        <RepairDialog
          title={pending.title}
          message={pending.message}
          confirmLabel={pending.confirm}
          busy={busy != null}
          error={repairErr}
          vaultChanges={vaultChanges}
          onCancel={() => {
            setPending(null);
            setVaultChanges(null);
          }}
          onConfirm={save}
        />
      )}
      {agencyId !== GLOBAL_AGENCY && <VaultPathsEditor agencyId={agencyId} globalAdmin={globalAdmin} />}
      {agencyId !== GLOBAL_AGENCY && <GroupsEditor agencyId={agencyId} rolesAdmin={rolesAdmin} />}
      <ConcurrencyEditor agencyId={agencyId} value={maxConcurrent} globalAdmin={globalAdmin} onSaved={onMembersChanged} />
      <AgencyElsewhere agencyId={agencyId} />
    </DetailPanel>
  );
}

// AgencyElsewhere — what the agency has that is edited on another page (2.5.0
// C7.4, question 96): its repository, the grants that name it, its alerts.
// Read-only here, each with the way to the page that edits it, working in this
// agency; no second editor. A read the caller may not make says so.
function AgencyElsewhere({ agencyId }: { agencyId: string }) {
  type Repo = { url?: string; branch?: string; lastStatus?: string; lastSyncedAt?: string };
  type Grant = { adGroup?: string; role?: string; agencyId?: string };
  type Owned = { ownerAgency?: string };
  const repoQ = useGet<Repo>(() => api.GET("/agencies/{agencyId}/git-repo", { params: { path: { agencyId } } }), [agencyId]);
  const grantsQ = useGet<unknown>(() => api.GET("/access-grants"), []);
  const rulesQ = useGet<unknown>(() => api.GET("/alerts", { headers: allReadable }), []);
  const targetsQ = useGet<unknown>(() => api.GET("/alert-targets", { headers: allReadable }), []);
  // 2.5.1 SG3: whose Vault the agency's Vault-backed rows resolve in.
  const vaultQ = useGet<{ ownVault?: boolean }>(
    () =>
      agencyId === GLOBAL_AGENCY
        ? Promise.resolve({ data: { ownVault: false } })
        : api.GET("/agencies/{agencyId}/vault-prefixes", { params: { path: { agencyId } } }),
    [agencyId],
  );
  const there = (tab: string) => `/settings?tab=${tab}&agency=${encodeURIComponent(agencyId)}`;
  const notYours = <span style={{ color: c.textMuted }}>not yours to read</span>;

  const grants = rows<Grant>(grantsQ.data).filter((g) => g.agencyId === agencyId);
  const rules = rows<Owned>(rulesQ.data).filter((r) => r.ownerAgency === agencyId).length;
  const targets = rows<Owned>(targetsQ.data).filter((t) => t.ownerAgency === agencyId).length;
  const repo = repoQ.data;

  const line = (label: string, body: React.ReactNode, tab: string, linkLabel: string) => (
    <div style={{ display: "flex", gap: 10, alignItems: "baseline", fontSize: c.fontSm, marginBottom: 4 }}>
      <span style={{ minWidth: 86, color: c.textSec }}>{label}</span>
      <span style={{ flex: 1, minWidth: 0 }}>{body}</span>
      <Link to={there(tab)} style={{ color: c.primary, fontSize: c.fontXs, whiteSpace: "nowrap" }}>
        {linkLabel}
      </Link>
    </div>
  );

  return (
    <div style={{ borderTop: `1px solid ${c.borderLight}`, paddingTop: 10 }}>
      <div style={{ fontSize: c.fontXs, fontFamily: c.sansCond, fontWeight: 700, color: c.textMuted, textTransform: "uppercase", letterSpacing: 0.7, marginBottom: 6 }}>
        Repository, Vault, access and alerts
      </div>
      {line(
        "Repository",
        repoQ.loading ? (
          <InlineLoading />
        ) : repoQ.error ? (
          notYours
        ) : repo?.url ? (
          <>
            <code style={{ fontFamily: c.mono, fontSize: c.fontXs }}>{repo.url}</code>
            {repo.branch && <span style={{ color: c.textSec }}> · {repo.branch}</span>}
            <span style={{ color: repo.lastStatus && repo.lastStatus !== "success" ? c.warning : c.textSec }}>
              {" "}· {repo.lastSyncedAt ? `last sync ${repo.lastStatus ?? ""} ${fmtDate(repo.lastSyncedAt)}` : "not synced yet"}
            </span>
          </>
        ) : (
          <span style={{ color: c.warning }}>none connected</span>
        ),
        "repositories",
        "Repositories →",
      )}
      {line(
        "Vault",
        vaultQ.loading ? (
          <InlineLoading />
        ) : vaultQ.error ? (
          notYours
        ) : vaultQ.data?.ownVault ? (
          <span>its own</span>
        ) : (
          <span style={{ color: c.textSec }}>the installation's</span>
        ),
        "agencyvault",
        "Vault →",
      )}
      {line(
        "Access",
        grantsQ.loading ? (
          <InlineLoading />
        ) : grantsQ.error ? (
          notYours
        ) : grants.length === 0 ? (
          <span style={{ color: c.textSec }}>no grant names this agency</span>
        ) : (
          <span>
            {grants.length} {grants.length === 1 ? "grant" : "grants"}:{" "}
            {grants.map((g, i) => (
              <span key={i}>
                {i > 0 && ", "}
                <strong>{g.adGroup}</strong> <span style={{ color: c.textSec }}>({g.role})</span>
              </span>
            ))}
          </span>
        ),
        "users",
        "Users & Access →",
      )}
      {line(
        "Alerts",
        rulesQ.loading || targetsQ.loading ? (
          <InlineLoading />
        ) : rulesQ.error && targetsQ.error ? (
          notYours
        ) : (
          <span>
            {rules} alert {rules === 1 ? "rule" : "rules"}, {targets} push {targets === 1 ? "target" : "targets"}
          </span>
        ),
        "alerts",
        "Alerts →",
      )}
    </div>
  );
}

// VaultPathsEditor — the Vault path prefixes assigned to one agency (LR-80).
//
// The installation has one Vault connection. A global administrator divides it
// here: an agency's administrators may then name, for the secrets and keys
// their agency owns, any path inside one of these prefixes and none outside.
// An agency with no prefix can hold no Vault-backed row. Global has no list:
// its rows are a global administrator's and have no path limit.
//
// Read by whoever writes Vault-backed rows for the agency; edited by a global
// administrator only. For anyone else the list is absent (the read is refused),
// and that is irrelevance, not a precondition: nothing is shown.
function VaultPathsEditor({ agencyId, globalAdmin }: { agencyId: string; globalAdmin: boolean }) {
  const [dep, setDep] = useState(0);
  const q = useGet<{ prefixes?: string[] }>(
    () => api.GET("/agencies/{agencyId}/vault-prefixes", { params: { path: { agencyId } } }),
    [agencyId, dep],
  );
  const [draft, setDraft] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const prefixes = q.data?.prefixes ?? [];
  useEffect(() => {
    setDraft(null);
    setErr(null);
  }, [agencyId]);
  if (q.loading) return <InlineLoading what="Vault paths" />;
  if (q.error) return null;
  const why = globalOnly(globalAdmin, "Only a global administrator (a role on every agency) can assign an agency its Vault paths.");

  const save = async () => {
    setBusy(true);
    setErr(null);
    const next = (draft ?? "")
      .split("\n")
      .map((l) => l.trim())
      .filter(Boolean);
    const { error } = await api.PUT("/agencies/{agencyId}/vault-prefixes", {
      params: { path: { agencyId }, header: csrfHeader },
      body: { prefixes: next },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    setDraft(null);
    setDep((n) => n + 1);
  };

  return (
    <div style={{ borderTop: `1px solid ${c.borderLight}`, paddingTop: 10 }}>
      <div style={{ fontSize: c.fontXs, fontFamily: c.sansCond, fontWeight: 700, color: c.textMuted, textTransform: "uppercase", letterSpacing: 0.7, marginBottom: 6 }}>
        Vault paths ({prefixes.length})
      </div>
      {draft === null ? (
        <>
          {prefixes.length === 0 ? (
            <div style={{ fontSize: c.fontSm, color: c.textSec }}>
              None assigned. This agency cannot create a Vault-backed secret or key, and any it already owns keep working but
              cannot be edited until a path that covers them is assigned.
            </div>
          ) : (
            <div style={{ display: "flex", flexWrap: "wrap", gap: 5 }}>
              {prefixes.map((p) => (
                <code key={p} style={{ fontFamily: c.mono, fontSize: c.fontXs, padding: "2px 8px", borderRadius: c.radiusChip, background: c.panel2, border: `1px solid ${c.border}`, color: c.text }}>
                  {p}
                </code>
              ))}
            </div>
          )}
          <div style={{ display: "flex", alignItems: "center", gap: 10, marginTop: 8, flexWrap: "wrap" }}>
            <Btn small onClick={() => setDraft(prefixes.join("\n"))} disabled={!!why} title={why || undefined}>
              Edit Vault paths
            </Btn>
            <span style={{ fontSize: c.fontXs, color: c.textMuted }}>
              {why ||
                "The agency's administrators may name any path inside one of these, for the secrets and keys the agency owns."}
            </span>
          </div>
        </>
      ) : (
        <>
          <label style={{ ...labelStyle(), display: "block" }}>
            One path prefix per line
            <textarea
              aria-label="Vault path prefixes, one per line"
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              rows={Math.max(3, draft.split("\n").length + 1)}
              spellCheck={false}
              placeholder={"secret/data/tax\nkv/tax"}
              style={{ ...inputStyle(), fontFamily: c.mono, fontSize: c.fontSm, marginTop: 4, resize: "vertical" }}
            />
          </label>
          <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 4, lineHeight: 1.5 }}>
            A prefix covers the paths whose first segments are its own: <code style={{ fontFamily: c.mono }}>secret/data/tax</code>{" "}
            covers <code style={{ fontFamily: c.mono }}>secret/data/tax/db</code> and not{" "}
            <code style={{ fontFamily: c.mono }}>secret/data/tax-audit/db</code>. Paths are case-sensitive. Saving replaces the list;
            an empty list means this agency can name no Vault path.
          </div>
          {err && (
            <div role="alert" style={{ fontSize: c.fontSm, color: c.danger, marginTop: 6 }}>
              {err}
            </div>
          )}
          <div style={{ display: "flex", gap: 8, marginTop: 8 }}>
            <Btn small primary onClick={save} disabled={busy}>
              {busy ? "Saving…" : "Save Vault paths"}
            </Btn>
            <Btn small onClick={() => setDraft(null)} disabled={busy}>
              Cancel
            </Btn>
          </div>
        </>
      )}
    </div>
  );
}

// GroupsEditor — the directory groups one agency's grants may name (2.5.0 C5,
// GA-1). An agency's administrators of access (its delegates) grant only to
// these, picked from a list in Users & Access (GA-3); the app cannot look
// groups up, so a global administrator types them here. A group is matched
// exactly, as login matches a grant's (question 85). Global has no list: no
// grant names it.
//
// Read by a global administrator and by the agency's delegates (question 82);
// edited by a global administrator only. For anyone else the read is refused
// and nothing is shown, as for the Vault paths.
function GroupsEditor({ agencyId, rolesAdmin }: { agencyId: string; rolesAdmin: boolean }) {
  const [dep, setDep] = useState(0);
  const q = useGet<{ groups?: string[] }>(
    () => api.GET("/agencies/{agencyId}/groups", { params: { path: { agencyId } } }),
    [agencyId, dep],
  );
  const [draft, setDraft] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const groups = q.data?.groups ?? [];
  useEffect(() => {
    setDraft(null);
    setErr(null);
  }, [agencyId]);
  if (q.loading) return <InlineLoading what="groups" />;
  if (q.error) return null;
  const why = globalOnly(rolesAdmin, "Only a global administrator (a role on every agency) can list the groups an agency's grants may name.");

  const save = async () => {
    setBusy(true);
    setErr(null);
    const next = (draft ?? "")
      .split("\n")
      .map((l) => l.trim())
      .filter(Boolean);
    const { error } = await api.PUT("/agencies/{agencyId}/groups", {
      params: { path: { agencyId }, header: csrfHeader },
      body: { groups: next },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    setDraft(null);
    setDep((n) => n + 1);
  };

  return (
    <div style={{ borderTop: `1px solid ${c.borderLight}`, paddingTop: 10 }}>
      <div style={{ fontSize: c.fontXs, fontFamily: c.sansCond, fontWeight: 700, color: c.textMuted, textTransform: "uppercase", letterSpacing: 0.7, marginBottom: 6 }}>
        Groups ({groups.length})
      </div>
      {draft === null ? (
        <>
          {groups.length === 0 ? (
            <div style={{ fontSize: c.fontSm, color: c.textSec }}>
              None listed. This agency's administrators cannot grant access to any group; the grants it already has keep
              working, and are listed in Notices until their groups are listed here.
            </div>
          ) : (
            <div style={{ display: "flex", flexWrap: "wrap", gap: 5 }}>
              {groups.map((g) => (
                <code key={g} style={{ fontFamily: c.mono, fontSize: c.fontXs, padding: "2px 8px", borderRadius: c.radiusChip, background: c.panel2, border: `1px solid ${c.border}`, color: c.text }}>
                  {g}
                </code>
              ))}
            </div>
          )}
          <div style={{ display: "flex", alignItems: "center", gap: 10, marginTop: 8, flexWrap: "wrap" }}>
            <Btn small onClick={() => setDraft(groups.join("\n"))} disabled={!!why} title={why || undefined}>
              Edit groups
            </Btn>
            <span style={{ fontSize: c.fontXs, color: c.textMuted }}>
              {why || "The agency's administrators may grant access to these groups, and to no other."}
            </span>
          </div>
        </>
      ) : (
        <>
          <label style={{ ...labelStyle(), display: "block" }}>
            One directory group per line
            <textarea
              aria-label="Directory groups, one per line"
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              rows={Math.max(3, draft.split("\n").length + 1)}
              spellCheck={false}
              placeholder={"SG-Cronomicon-Tax\nSG-Cronomicon-Tax-Operators"}
              style={{ ...inputStyle(), fontFamily: c.mono, fontSize: c.fontSm, marginTop: 4, resize: "vertical" }}
            />
          </label>
          <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 4, lineHeight: 1.5 }}>
            Type each group exactly as the directory sends it: a group is matched exactly, case included, as it is at login.
            Saving replaces the list. Taking a group off does not remove the grants that name it: they keep working and are
            listed in Notices.
          </div>
          {err && (
            <div role="alert" style={{ fontSize: c.fontSm, color: c.danger, marginTop: 6 }}>
              {err}
            </div>
          )}
          <div style={{ display: "flex", gap: 8, marginTop: 8 }}>
            <Btn small primary onClick={save} disabled={busy}>
              {busy ? "Saving…" : "Save groups"}
            </Btn>
            <Btn small onClick={() => setDraft(null)} disabled={busy}>
              Cancel
            </Btn>
          </div>
        </>
      )}
    </div>
  );
}

// ConcurrencyEditor — the agency's own concurrency cap (2.5.0 C6, QT-1).
//
// The installation has one cap (Settings → General). An agency may also have
// its own: where one of its runs is produced its runs waiting and running are
// counted against it, and at the claim its running runs. A global
// administrator sets it, for Global as for any agency; anyone else sees it,
// with the reason they cannot change it.
function ConcurrencyEditor({ agencyId, value, globalAdmin, onSaved }: {
  agencyId: string;
  value: number | null;
  globalAdmin: boolean;
  onSaved?: () => void;
}) {
  const [draft, setDraft] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  useEffect(() => {
    setDraft(null);
    setErr(null);
  }, [agencyId]);
  const why = globalOnly(globalAdmin, "Only a global administrator (a role on every agency) can set an agency's concurrency cap.");

  const save = async () => {
    const text = (draft ?? "").trim();
    const n = text === "" ? null : Number(text);
    if (n !== null && (!Number.isInteger(n) || n < 1)) {
      setErr("A cap is a whole number of runs, 1 or more; leave it empty for none.");
      return;
    }
    setBusy(true);
    setErr(null);
    const { error } = await api.PUT("/agencies/{agencyId}/concurrency", {
      params: { path: { agencyId }, header: csrfHeader },
      body: { maxConcurrent: n },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    setDraft(null);
    onSaved?.();
  };

  return (
    <div style={{ borderTop: `1px solid ${c.borderLight}`, paddingTop: 10 }}>
      <div style={{ fontSize: c.fontXs, fontFamily: c.sansCond, fontWeight: 700, color: c.textMuted, textTransform: "uppercase", letterSpacing: 0.7, marginBottom: 6 }}>
        Concurrency cap
      </div>
      {draft === null ? (
        <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
          <span style={{ fontSize: c.fontSm, color: c.text }}>
            {value == null ? "None of its own: the installation's cap alone." : `${value} ${value === 1 ? "run" : "runs"} at a time`}
          </span>
          <Btn small onClick={() => setDraft(value == null ? "" : String(value))} disabled={!!why} title={why || undefined}>
            Edit cap
          </Btn>
          {why && <span style={{ fontSize: c.fontXs, color: c.textMuted }}>{why}</span>}
        </div>
      ) : (
        <>
          <label style={{ ...labelStyle(), display: "block" }}>
            Runs at a time (empty for none)
            <input
              aria-label="Concurrency cap"
              inputMode="numeric"
              value={draft}
              onChange={(e) => setDraft(e.target.value)}
              placeholder="none"
              style={{ ...inputStyle(), width: 120, marginTop: 4, display: "block" }}
            />
          </label>
          <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 4, lineHeight: 1.5 }}>
            While this many of the agency's runs are waiting or running, a new one is refused (a scheduled fire is
            skipped), and a waiting run starts only while fewer than this many are running. The installation's cap still
            applies. Lowering it stops nothing that is running.
          </div>
          {err && (
            <div role="alert" style={{ fontSize: c.fontSm, color: c.danger, marginTop: 6 }}>
              {err}
            </div>
          )}
          <div style={{ display: "flex", gap: 8, marginTop: 8 }}>
            <Btn small primary onClick={save} disabled={busy}>
              {busy ? "Saving…" : "Save cap"}
            </Btn>
            <Btn small onClick={() => setDraft(null)} disabled={busy}>
              Cancel
            </Btn>
          </div>
        </>
      )}
    </div>
  );
}

/** "Answers" row 26: an agency's delete takes its SSH CAs with it, named, so their lines come off the hosts first. */
function AgencyCAsNote({ agencyId }: { agencyId: string }) {
  const q = useGet<{ cas?: { fingerprint?: string; algorithm?: string; state?: string; issuer?: string; keyWipedAt?: string }[] }>(
    () => (agencyId === GLOBAL_AGENCY ? Promise.resolve({ data: undefined }) : api.GET("/agencies/{agencyId}/ssh-ca", { params: { path: { agencyId } } })),
    [agencyId],
  );
  if (agencyId === GLOBAL_AGENCY || q.loading) return null;
  if (q.error) {
    // Not read: said, never taken as "none" (the review of SC6, finding 9).
    return (
      <span style={{ display: "block", marginTop: 8, color: c.warning }}>
        Its SSH certificate authorities could not be listed: check Settings → SSH certificates in the agency before deleting it.
      </span>
    );
  }
  const cas = (Array.isArray(q.data?.cas) ? q.data.cas : []).filter((ca) => !ca.keyWipedAt);
  if (cas.length === 0) return null;
  const builtin = cas.filter((ca) => ca.issuer !== "hashicorp");
  const store = cas.filter((ca) => ca.issuer === "hashicorp");
  const list = (xs: typeof cas) => xs.map((ca) => `${ca.algorithm} ${ca.fingerprint} (${ca.state})`).join(", ");
  return (
    <span style={{ display: "block", marginTop: 8, color: c.warning }}>
      Its SSH certificate authorities go with it.
      {builtin.length > 0 && <> The ones Cronomicon keeps are destroyed, and nobody holds them after: {list(builtin)}.</>}
      {store.length > 0 && <> The ones in its Vault / OpenBao stay in the store, which Cronomicon stops using: {list(store)}.</>} Hosts
      that trust them keep trusting them until their lines are removed: remove them first, with a setup run or your own
      configuration management.
    </span>
  );
}
