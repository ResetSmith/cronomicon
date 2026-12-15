// CAL-18/19 — the Calendars tab under Schedules. A working calendar is a named
// set of wall-clock dates; schedule entries bind them in two polarities, and a
// global calendar applies to every entry of its own agency at once (since 2.4.0,
// §0a: a calendar is one agency's, and so is the reach of its "global"; the
// installation-wide stop is the change freeze, a global administrator's).
//
// Cronomicon ships NO holiday content in any form (CAL-Q8) — not a seeded row, not
// an importable file. The dates are always the operator's, so a wrong or stale
// list is never one we supplied. That is why the entry paths below (bulk paste,
// CSV, iCal) exist, why the empty state teaches rather than just states an
// absence, and why the expiry badges are load-bearing rather than polish: a skip
// calendar that runs out of days simply stops suppressing, and holiday runs
// resume with nothing else anywhere saying so.
//
// Uploads are read in the BROWSER (FileReader) — never a network fetch of a
// published holiday feed. Several target deployments are air-gapped, where an
// outbound call would fail closed in exactly the environment that needs this most.
import { useEffect, useState } from "react";
import { api, csrfHeader, errMsg, fetchCapabilities } from "../../api/client";
import { GLOBAL_AGENCY, agenciesFor, useMyAccess } from "../../api/access";
import { CreationAgencyPicker, useCreationAgencies } from "../../components/CreationAgencyPicker";
import { useGet, rows } from "../../hooks";
import { c } from "../../theme";
import { DOC_LINKS } from "../../components/docLinks";
import { Btn, SkeletonRows, TableSurface,
  DocLink,
} from "../../components/ui";
import {
  calendarExpiry,
  parseDayLines,
  parseICS,
  useCalendars,
  type Calendar,
  type CalendarDay,
  type ExpiryState,
} from "./calendars";
import { th, td } from "./ui";
import { useNameDisambiguator } from "../../utils/disambiguate";
import { globalAgencyName } from "../../globalName";
import { useInCentral } from "../../components/CentralRunsNothing";
import { useAgencyOptional } from "../../agency";
import { AddFromCentralDialog, CentralCopyDialog, CopiesSummary, CopyActions, CopyState } from "./CalendarCatalogue";

// ExpiryBadge (CAL-16) — the only warning surface this feature has, since there
// is no server-side Doctor to hang an operator-facing check on.
function ExpiryBadge({ state, daysRemaining }: { state: ExpiryState; daysRemaining?: number | null }) {
  if (!state) return null;
  const expired = state === "expired";
  const tone = expired ? c.danger : c.warning;
  return (
    <span
      title={
        expired
          ? "This calendar has no future days — it no longer suppresses anything. Renew its dates."
          : "This calendar runs out of days soon. Renew its dates before it silently stops suppressing."
      }
      style={{
        fontSize: c.fontXs,
        fontWeight: 600,
        padding: "2px 8px",
        borderRadius: c.radiusPill,
        background: `${tone}18`,
        color: tone,
        border: `1px solid ${tone}40`,
        whiteSpace: "nowrap",
      }}
    >
      {expired ? "expired" : `${daysRemaining}d left`}
    </span>
  );
}

const GlobalBadge = () => (
  <span
    title="A freeze calendar: it forbids its days to every start of its agency, whether or not the job or entry names it."
    style={{
      fontSize: c.fontXs,
      fontWeight: 600,
      padding: "2px 8px",
      borderRadius: c.radiusChip,
      background: `${c.info}18`,
      color: c.info,
      border: `1px solid ${c.info}40`,
      whiteSpace: "nowrap",
    }}
  >
    freeze
  </span>
);

export function CalendarsTab() {
  const [refresh, setRefresh] = useState(0);
  // 2.4.0 (I2; R8) — a calendar is one agency's (`ownerAgency`), and writing
  // it takes Compose on that agency; Global's takes a global composer. Two
  // agencies may each have a calendar of a name, so a row is opened by its
  // name and its owner (`?agencyId=`). `canCompose` ("authors somewhere")
  // decides whether "New calendar" is offered; a row the caller does not
  // compose on opens read-only. Until 2.4.0 a calendar belonged to no agency
  // and every write was a global composer's (GC, 2.2.2).
  const [canCompose, setCanCompose] = useState(false);
  const [composeAdmin, setComposeAdmin] = useState(false);
  // 2.5.9 FO-11: a freeze calendar is Manage freezes's, an ordinary one
  // compose's. Either makes the caller a calendar editor somewhere.
  const [canFreeze, setCanFreeze] = useState(false);
  const [freezeGlobal, setFreezeGlobal] = useState(false);
  const access = useMyAccess();
  const composesOn = new Set(agenciesFor(access ?? null, "compose").map((a) => a.id));
  const freezesOn = new Set(agenciesFor(access ?? null, "manageFreezes").map((a) => a.id));
  const composesHere = (owner?: string | null) => composeAdmin || access == null || composesOn.has(owner || GLOBAL_AGENCY);
  const freezesHere = (owner?: string | null) => freezeGlobal || freezesOn.has(owner || GLOBAL_AGENCY);
  const catalogQ = useGet<unknown>(() => api.GET("/agencies"), []);
  const agencyName = (id?: string | null) =>
    !id || id === GLOBAL_AGENCY ? globalAgencyName() : (rows<{ id: string; name: string }>(catalogQ.data).find((a) => a.id === id)?.name ?? id);
  // 2.4.2 (question 55): a row says canEdit; this is for a server that does not.
  const mayWrite = (owner?: string | null) => composeAdmin || access == null || composesOn.has(owner || GLOBAL_AGENCY);
  // The calendar open in the editor: its name and owner, or "" for a new one.
  const [editing, setEditing] = useState<{
    name: string;
    owner?: string;
    canEdit?: boolean;
    canDelete?: boolean;
    origin?: Calendar["fromCentral"];
  } | null>(null);
  const { calendars, expiryWarningDays, loading, error } = useCalendars(refresh);
  // 2.5.3 CA-25 to CA-29: working in Central, this is the catalogue agencies copy
  // from; in an agency, its own calendars and its copies from Central.
  const inCentral = useInCentral();
  // The agency a copy from Central becomes (the agency in use).
  const agencyInUse = useAgencyOptional()?.agency;
  const [addingFromCentral, setAddingFromCentral] = useState(false);
  const [centralDialog, setCentralDialog] = useState<{ cal: Calendar; kind: "add" | "push" } | null>(null);
  const [said, setSaid] = useState<string | null>(null);

  useEffect(() => {
    fetchCapabilities().then((caps) => {
      setCanCompose(caps.compose || !!caps.composeAdmin);
      // compose on an every-agency grant is compose on every agency's
      // calendars (the server's CanAgency), configureApp or not: the review of
      // FO2, finding 2.
      setComposeAdmin(!!caps.composeAdmin || !!caps.composeUnbound);
      setCanFreeze(!!caps.manageFreezes || !!caps.manageFreezesGlobal);
      setFreezeGlobal(!!caps.manageFreezesGlobal);
    });
  }, []);

  const reload = () => setRefresh((n) => n + 1);
  const ours = calendars.filter((cal) => !cal.fromCentral);
  const copies = calendars.filter((cal) => !!cal.fromCentral);

  if (editing !== null) {
    return (
      <CalendarEditor
        name={editing.name}
        owner={editing.owner}
        ownerName={agencyName(editing.owner)}
        mayWrite={editing.name === "" ? canCompose || canFreeze : (editing.canEdit ?? mayWrite(editing.owner))}
        composesHere={composesHere}
        freezesHere={freezesHere}
        composesSomewhere={canCompose}
        canDelete={editing.canDelete}
        origin={editing.origin}
        onClose={() => setEditing(null)}
        onSaved={() => {
          setEditing(null);
          reload();
        }}
      />
    );
  }

  return (
    <div>
      <div style={{ display: "flex", alignItems: "center", gap: 12, marginBottom: 16, flexWrap: "wrap" }}>
        <div style={{ fontSize: c.fontSm, color: c.textSec, flex: 1, minWidth: 280 }}>
          {inCentral ? (
            <>
              {globalAgencyName()}'s catalogue: calendars the agencies take a copy of. No run reads them here; an agency's copy is
              its own, and changes when this one does, by an update the agency takes or that comes by itself.{" "}
            </>
          ) : (
            <>
              A working calendar is a named set of dates. Bind it to a job, a workflow or a schedule so it never runs on
              those days (Forbid), or so it runs on no others (Allow). It can only ever <em>stop</em> a run, never cause
              one.{" "}
            </>
          )}
          <DocLink href={DOC_LINKS.calendars}>How the veto is applied</DocLink>
        </div>
        {(canCompose || canFreeze) && !inCentral && (
          <Btn onClick={() => setAddingFromCentral(true)} style={{ padding: "8px 14px", fontSize: c.fontSm }}>
            Add from {globalAgencyName()}
          </Btn>
        )}
        {(canCompose || canFreeze) && (
          <Btn primary onClick={() => setEditing({ name: "" })} style={{ padding: "8px 14px", fontSize: c.fontSm }}>
            + New calendar
          </Btn>
        )}
      </div>
      {said && (
        <div role="status" style={{ marginBottom: 12, fontSize: c.fontSm, color: c.success }}>
          {said}
        </div>
      )}
      {addingFromCentral && (
        <AddFromCentralDialog
          // 2.5.9 FO-11 (the review of FO2, finding 4): a copy is the kind of
          // its catalogue calendar, written by that kind's permission here.
          mayTake={(freeze) =>
            freeze
              ? freezesHere(agencyInUse) || "Copying a freeze calendar takes Manage freezes on this agency."
              : composesHere(agencyInUse) || "Copying a calendar takes compose on this agency."
          }
          onClose={() => setAddingFromCentral(false)}
          onAdded={() => {
            setAddingFromCentral(false);
            setSaid(`Added from ${globalAgencyName()}.`);
            reload();
          }}
        />
      )}
      {centralDialog && (
        <CentralCopyDialog
          cal={centralDialog.cal}
          kind={centralDialog.kind}
          onClose={() => setCentralDialog(null)}
          onDone={(m) => {
            setCentralDialog(null);
            setSaid(m);
            reload();
          }}
        />
      )}

      {loading && <div style={{ padding: 16 }}><SkeletonRows rows={4} /></div>}
      {error && <div style={{ color: c.danger }}>Error: {error}</div>}

      {!loading && !error && calendars.length === 0 && inCentral && (
        // 2.5.3 CA-25: the catalogue binds nothing, so it does not teach binding.
        <div style={{ border: `1px solid ${c.border}`, borderRadius: c.radiusSurface, background: c.panel, padding: 20, maxWidth: 680 }}>
          <div style={{ fontSize: c.fontSm, color: c.text, fontWeight: 600, marginBottom: 8 }}>The catalogue has no calendars yet.</div>
          <div style={{ fontSize: c.fontSm, color: c.textSec, lineHeight: 1.6 }}>
            A calendar here is offered to the agencies: a holiday list, a change freeze. An agency takes a copy with Add from{" "}
            {globalAgencyName()}, or you add one to chosen agencies; each copy is that agency's own, and changes when this one does. No
            run reads a calendar here. <strong>Cronomicon ships no holiday dates</strong>: the editor takes a pasted block of{" "}
            <code>YYYY-MM-DD,label</code> lines, or a CSV or .ics file.
          </div>
          {(canCompose || canFreeze) && (
            <div style={{ marginTop: 14 }}>
              <Btn small onClick={() => setEditing({ name: "" })}>New calendar</Btn>
            </div>
          )}
        </div>
      )}

      {!loading && !error && calendars.length === 0 && !inCentral && (
        // The teaching empty state (CAL-19): this is the only place a first-time
        // operator learns what a calendar is for, and that the dates are theirs.
        <div style={{ border: `1px solid ${c.border}`, borderRadius: c.radiusSurface, background: c.panel, padding: 20, maxWidth: 680 }}>
          <div style={{ fontSize: c.fontSm, color: c.text, fontWeight: 600, marginBottom: 8 }}>No working calendars yet.</div>
          <div style={{ fontSize: c.fontSm, color: c.textSec, lineHeight: 1.6 }}>
            <p style={{ marginTop: 0 }}>
              A calendar is a list of dates — your company holidays, a change freeze, your month-end close.
              Name one on a job, a workflow or a schedule as a <strong>Forbid</strong> calendar and nothing starts on
              those days; name it as an <strong>Allow</strong> calendar and nothing starts on any other. Mark one a{" "}
              <strong>freeze</strong> calendar and it forbids its days to every start of its agency at once, which is how an
              agency's change freeze is one checkbox instead of N edits. It does not reach another agency.
            </p>
            <p>
              <strong>Cronomicon ships no holiday dates</strong> — every date is yours to author, so no list of ours can be
              silently wrong for your organization. You do not have to type them one at a time: the editor takes a
              pasted block of <code>YYYY-MM-DD,label</code> lines, or a CSV or .ics file.
            </p>
            <p style={{ marginBottom: 0 }}>
              A calendar stops working when it runs out of days — a Forbid calendar simply stops suppressing, with nothing
              else to tell you. This list flags one that has expired or is close to it, so renewing next year's dates
              stays an annual task with an owner.
            </p>
          </div>
          {(canCompose || canFreeze) && (
            <div style={{ marginTop: 14 }}>
              <Btn small onClick={() => setEditing({ name: "" })}>New calendar</Btn>
            </div>
          )}
          {!canCompose && !canFreeze && (
            <div style={{ marginTop: 14, fontSize: c.fontSm, color: c.textMuted }}>
              Authoring a calendar requires <strong>Compose</strong>, or <strong>Manage freezes</strong> for a freeze
              calendar.
            </div>
          )}
        </div>
      )}

      {!loading && !error && calendars.length > 0 && (inCentral ? (
        calendarTable("catalogue")
      ) : (
        <>
          {copies.length > 0 && <div style={groupLabel()}>Our calendars</div>}
          {ours.length > 0 ? calendarTable("ours") : copies.length > 0 && <div style={{ fontSize: c.fontSm, color: c.textMuted, marginBottom: 16 }}>None of its own yet.</div>}
          {copies.length > 0 && (
            <>
              <div style={{ ...groupLabel(), marginTop: 18 }}>From {globalAgencyName()}</div>
              {calendarTable("copies")}
            </>
          )}
        </>
      ))}
    </div>
  );

  // A render function, not a component: a component defined here would be a
  // new type each render, and remount the rows (closing a row's open dialog).
  function calendarTable(kind: "ours" | "copies" | "catalogue") {
    const list = kind === "copies" ? copies : kind === "ours" ? ours : calendars;
    return (
      <TableSurface>
        <table style={{ width: "100%", borderCollapse: "collapse", fontSize: c.fontSm }}>
          <thead>
            <tr style={{ color: c.textSec, borderBottom: `1px solid ${c.border}` }}>
              <th style={th()}>Calendar</th>
              <th style={th()}>Days</th>
              <th style={th()}>Coverage through</th>
              <th style={th()}>{kind === "catalogue" ? "Copies" : "Bound to"}</th>
              <th style={th()} />
            </tr>
          </thead>
          <tbody>
            {list.map((cal) => {
              const expiry = calendarExpiry(cal, expiryWarningDays);
              const usedBy = cal.usedBy ?? [];
              const defs = usedBy.filter((b) => b.level === "definition").length;
              const entries = usedBy.length - defs;
              const bound = [
                entries > 0 ? `${entries} ${entries === 1 ? "entry" : "entries"}` : "",
                defs > 0 ? `${defs} ${defs === 1 ? "job or workflow" : "jobs or workflows"}` : "",
              ].filter(Boolean);
              const open = () =>
                setEditing({
                  name: cal.name ?? "",
                  owner: cal.ownerAgency ?? undefined,
                  canEdit: cal.canEdit,
                  canDelete: cal.canDelete,
                  origin: cal.fromCentral,
                });
              return (
                <tr key={`${cal.ownerAgency ?? ""}:${cal.name}`} style={{ borderBottom: `1px solid ${c.border}` }}>
                  <td style={td}>
                    <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                      <span style={{ fontFamily: c.mono, fontWeight: 600, color: c.text }}>{cal.name}</span>
                      {cal.global && <GlobalBadge />}
                      <span style={{ fontSize: c.fontXs, color: c.textMuted }}>{agencyName(cal.ownerAgency)}</span>
                      {cal.fromCentral && <CopyState origin={cal.fromCentral} />}
                      <ExpiryBadge state={expiry} daysRemaining={cal.daysRemaining} />
                    </div>
                    {cal.description && (
                      <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 2 }}>{cal.description}</div>
                    )}
                    {cal.fromCentral?.catalogueName && cal.fromCentral.catalogueName !== cal.name && (
                      <div style={{ fontSize: c.fontXs, color: c.textMuted, marginTop: 2 }}>A copy of {cal.fromCentral.catalogueName}.</div>
                    )}
                  </td>
                  <td style={{ ...td, color: c.textSec, whiteSpace: "nowrap" }}>{cal.dayCount ?? 0}</td>
                  <td style={{ ...td, color: c.textSec, whiteSpace: "nowrap" }}>{cal.lastDay ?? "—"}</td>
                  <td style={{ ...td, color: kind === "catalogue" || bound.length ? c.textSec : c.textMuted }}>
                    {kind === "catalogue" ? <CopiesSummary cal={cal} /> : bound.length === 0 ? "not bound" : bound.join(", ")}
                  </td>
                  <td style={{ ...td, textAlign: "right" }}>
                    <div style={{ display: "inline-flex", gap: 6, alignItems: "center", flexWrap: "wrap", justifyContent: "flex-end" }}>
                      {kind === "copies" && cal.fromCentral && (cal.canDelete ?? mayWrite(cal.ownerAgency)) && (
                        <CopyActions cal={cal} onChanged={() => { setSaid(null); reload(); }} />
                      )}
                      {kind === "catalogue" && (cal.canEdit ?? mayWrite(cal.ownerAgency)) && (
                        <>
                          <Btn small onClick={() => setCentralDialog({ cal, kind: "add" })}>Add to agencies…</Btn>
                          {(cal.copies ?? []).some((k) => k.state === "update_available") && (
                            <Btn small onClick={() => setCentralDialog({ cal, kind: "push" })}>Push the update…</Btn>
                          )}
                        </>
                      )}
                      <Btn small onClick={open}>
                        {kind !== "copies" && (cal.canEdit ?? mayWrite(cal.ownerAgency)) ? "Edit" : "View"}
                      </Btn>
                    </div>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </TableSurface>
    );
  }
}

const groupLabel = (): React.CSSProperties => ({
  fontSize: c.fontXs,
  fontWeight: 600,
  textTransform: "uppercase",
  letterSpacing: 0.6,
  color: c.textSec,
  marginBottom: 8,
});

// ── editor ───────────────────────────────────────────────────────────────────

const NAME_RE = /^[a-z0-9][a-z0-9_-]{0,63}$/;

function CalendarEditor({
  name,
  owner,
  ownerName,
  mayWrite,
  canDelete,
  origin,
  composesHere,
  freezesHere,
  composesSomewhere,
  onClose,
  onSaved,
}: {
  name: string;
  /** The calendar's owning agency id (2.4.0); names it on every read and write. */
  owner?: string;
  ownerName: string;
  /** Compose on the owner (a new one: compose somewhere). */
  mayWrite: boolean;
  /** The row's canDelete: a copy from Central is deletable, not editable (CA-27). */
  canDelete?: boolean;
  /** Set on a copy of a Central calendar (CA-26). */
  origin?: Calendar["fromCentral"];
  /** 2.5.9 FO-11: the caller holds compose / Manage freezes on an agency. */
  composesHere: (owner?: string | null) => boolean;
  freezesHere: (owner?: string | null) => boolean;
  /** The caller composes somewhere (else a new calendar can only be a freeze). */
  composesSomewhere: boolean;
  onClose: () => void;
  onSaved: () => void;
}) {
  const isEdit = !!name;
  const agencyQuery = owner ? { agencyId: owner } : {};
  // Whose a new calendar is: an agency the caller composes on, or Global for a
  // global composer (its default).
  const ownerPick = useCreationAgencies(isEdit, composesSomewhere ? "compose" : "manageFreezes");
  // Whose the calendar is (and so whose schedules its "global" reaches): the
  // agency chosen, for a new one.
  const ownerLabel = isEdit ? ownerName : (ownerPick.agencies.find((a) => a.id === ownerPick.selected)?.name ?? "its agency");
  const [slug, setSlug] = useState(name);
  const [description, setDescription] = useState("");
  const [global, setGlobal] = useState(!isEdit && !composesSomewhere);
  const [calCanManage, setCalCanManage] = useState<boolean | undefined>(undefined);
  const [recordSuppressed, setRecordSuppressed] = useState(false);
  const [days, setDays] = useState<CalendarDay[]>([]);
  const [usedBy, setUsedBy] = useState<NonNullable<Calendar["usedBy"]>>([]);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [loadErr, setLoadErr] = useState<string | null>(null);
  const [pendingForce, setPendingForce] = useState(false);

  useEffect(() => {
    if (!isEdit) return;
    let cancelled = false;
    (async () => {
      const { data, error } = await api.GET("/calendars/{name}", { params: { path: { name }, query: agencyQuery } } as never);
      if (cancelled) return;
      if (error || !data) {
        setLoadErr(`Could not load calendar "${name}".`);
        return;
      }
      const cal = data as Calendar;
      setSlug(cal.name ?? name);
      setDescription(cal.description ?? "");
      setGlobal(!!cal.global);
      setCalCanManage(cal.canManage);
      setRecordSuppressed(!!cal.recordSuppressed);
      setDays(cal.days ?? []);
      setUsedBy(cal.usedBy ?? []);
    })();
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [name, isEdit, owner]);

  const readOnly = !mayWrite;
  // 2.5.9 FO-11: the freeze flag is set by the kind's permission before AND
  // after, so changing it takes both compose and Manage freezes on the owner;
  // a new calendar is created as the kind the caller may write.
  const kindOwner = isEdit ? owner : ownerPick.selected || owner;
  const mayCompose = composesHere(kindOwner);
  const mayFreeze = calCanManage ?? freezesHere(kindOwner);
  const kindLocked = !(mayCompose && mayFreeze);
  // A new calendar is the kind the caller may make on its agency when only one
  // is open to them there (the review of FO2, finding 1: the flat flag said
  // "composes somewhere" while the agency in use was a freeze-only one).
  useEffect(() => {
    if (!isEdit && kindLocked) setGlobal(mayFreeze && !mayCompose);
  }, [isEdit, kindLocked, mayFreeze, mayCompose]);
  const kindWhy = !kindLocked
    ? ""
    : mayFreeze
      ? isEdit
        ? "Lifting a freeze calendar into an ordinary one takes compose on its agency as well as Manage freezes."
        : "You may create freeze calendars here (Manage freezes), not ordinary ones (compose)."
      : isEdit
        ? "Making a calendar a freeze takes Manage freezes on its agency as well as compose."
        : "Making a freeze calendar takes Manage freezes on its agency.";
  // The API refuses global on a calendar bound as a run-day calendar anywhere —
  // mirror it here so the checkbox explains itself rather than 422ing on save.
  const boundAsOnly = usedBy.filter((b) => b.polarity === "only");
  // R2F-3 — this calendar's bindings are the visible set: an owner name shared
  // by two departments' jobs badges here, so the two chips are distinguishable.
  const bindingLabel = useNameDisambiguator(usedBy, (b) => ({
    uid: b.ownerUid,
    name: b.ownerName,
    source: b.ownerSource,
    agencies: b.ownerAgencies,
    group: b.ownerKind,
  }));

  const setDay = (i: number, patch: Partial<CalendarDay>) =>
    setDays((cur) => cur.map((d, j) => (j === i ? { ...d, ...patch } : d)));
  const removeDay = (i: number) => setDays((cur) => cur.filter((_, j) => j !== i));
  // Merge keeps the existing label when a re-import repeats a date, sorts, dedupes.
  const mergeDays = (incoming: CalendarDay[]) =>
    setDays((cur) => {
      const map = new Map(cur.map((d) => [d.day, d]));
      for (const d of incoming) if (!map.has(d.day)) map.set(d.day, d);
      return [...map.values()].sort((a, b) => (a.day < b.day ? -1 : 1));
    });

  async function save() {
    setErr(null);
    const nm = slug.trim();
    if (!NAME_RE.test(nm)) return setErr("Name must be a slug (a-z, 0-9, _-, ≤64 chars).");
    if (global && boundAsOnly.length > 0) {
      return setErr(`"${nm}" is named as an Allow calendar ${boundAsOnly.length} time${boundAsOnly.length === 1 ? "" : "s"} — a freeze calendar may only ever forbid.`);
    }
    if (!isEdit && ownerPick.blockedReason) return setErr(`${ownerPick.blockedReason}.`);
    setBusy(true);
    if (!isEdit) {
      // POST accepts days inline, so a calendar and its dates arrive together.
      const { response, error } = await api.POST("/calendars", {
        params: { header: csrfHeader },
        body: { name: nm, description: description.trim(), global, recordSuppressed, days, ...ownerPick.ownerBody },
      } as never);
      setBusy(false);
      if (error || !response.ok) return setErr(errMsg(error) || `Create failed (${response.status}).`);
      onSaved();
      return;
    }
    // PUT deliberately does NOT carry days — a metadata edit cannot wipe a year of
    // dates — so the day list is a second call to its own endpoint.
    const meta = await api.PUT("/calendars/{name}", {
      params: { path: { name }, query: agencyQuery, header: csrfHeader },
      body: { description: description.trim(), global, recordSuppressed },
    } as never);
    if (meta.error || !meta.response.ok) {
      setBusy(false);
      return setErr(errMsg(meta.error) || `Save failed (${meta.response.status}).`);
    }
    const dayResp = await api.PUT("/calendars/{name}/days", {
      params: { path: { name }, query: agencyQuery, header: csrfHeader },
      body: { days },
    } as never);
    setBusy(false);
    if (dayResp.error || !dayResp.response.ok) {
      return setErr(errMsg(dayResp.error) || `The calendar's settings were saved, but its days were not (${dayResp.response.status}).`);
    }
    onSaved();
  }

  async function del(force: boolean) {
    setErr(null);
    setBusy(true);
    const { response, error } = await api.DELETE("/calendars/{name}", {
      params: { path: { name }, query: { ...(force ? { force: true } : {}), ...agencyQuery }, header: csrfHeader },
    } as never);
    setBusy(false);
    if (response.status === 409 && !force) {
      setErr(errMsg(error) || "This calendar is bound by schedule entries.");
      setPendingForce(true);
      return;
    }
    if (error || !response.ok) {
      setPendingForce(false);
      return setErr(errMsg(error) || `Delete failed (${response.status}).`);
    }
    onSaved();
  }

  if (loadErr) {
    return (
      <div>
        <div style={{ color: c.danger, marginBottom: 12 }}>{loadErr}</div>
        <Btn small onClick={onClose}>← Back to calendars</Btn>
      </div>
    );
  }

  return (
    <div style={{ maxWidth: 720, display: "flex", flexDirection: "column", gap: 16 }}>
      <div style={{ fontSize: c.fontSm, color: c.textSec }}>
        {isEdit ? (
          <>{readOnly ? "Viewing" : "Editing"} the working calendar <span style={{ fontFamily: c.mono }}>{name}</span>.</>
        ) : (
          <>A new working calendar: a named set of dates that schedule entries can be bound to.</>
        )}
      </div>
      {readOnly && origin && (
        <div role="note" style={{ fontSize: c.fontSm, color: c.textMuted }}>
          {origin.state === "no_longer_offered"
            ? `Read-only. This calendar was a copy of a ${globalAgencyName()} calendar that is no longer offered. Make it your own, on the list, to change it, or delete it.`
            : `Read-only. This calendar is a copy of ${origin.catalogueName ?? "a calendar"} from ${globalAgencyName()}: its days and settings change only by an update. Make it your own, on the list, to change it here.`}
        </div>
      )}
      {readOnly && !origin && (
        <div role="note" style={{ fontSize: c.fontSm, color: c.textMuted }}>
          Read-only. This calendar is {ownerName === globalAgencyName() ? `${ownerName}'s — only a global composer (Compose on every agency)` : `${ownerName}'s — only that agency's composers`} can
          change it.
        </div>
      )}

      <Field label="Name">
        <input
          style={{ ...input(), opacity: isEdit ? 0.6 : 1 }}
          value={slug}
          onChange={(e) => setSlug(e.target.value)}
          placeholder="company-holidays"
          disabled={isEdit || readOnly}
        />
        {isEdit && <div style={{ fontSize: c.fontXs, color: c.textMuted, marginTop: 4 }}>Name is the identity — immutable on edit. Owner: {ownerName}.</div>}
        <CreationAgencyPicker label="calendar" pick={ownerPick} />
      </Field>

      <Field label="Description (optional)">
        <input style={input()} value={description} onChange={(e) => setDescription(e.target.value)} disabled={readOnly} placeholder="Observed US federal holidays" />
      </Field>

      <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
        <label style={{ display: "flex", gap: 8, alignItems: "flex-start", fontSize: c.fontSm, color: c.text }}>
          <input
            type="checkbox"
            checked={global}
            onChange={(e) => setGlobal(e.target.checked)}
            disabled={readOnly || boundAsOnly.length > 0 || kindLocked}
            title={kindLocked && !readOnly ? kindWhy : undefined}
            style={{ marginTop: 3 }}
          />
          <span>
            Freeze: forbid its days to every start of {ownerLabel}
            <div style={{ fontSize: c.fontXs, color: c.textMuted, marginTop: 2 }}>
              No job, workflow or schedule entry of {ownerLabel} starts on its days, whether or not it names the calendar — a
              change freeze as one checkbox instead of N edits. Other agencies are not affected. Forbid only: a freeze
              calendar can never be an Allow calendar.
              {kindLocked && !readOnly && <span style={{ color: c.textSec }}> {kindWhy}</span>}
              {boundAsOnly.length > 0 && (
                <span style={{ color: c.warning }}>
                  {" "}Unavailable — it is named as an Allow calendar {boundAsOnly.length} time{boundAsOnly.length === 1 ? "" : "s"}.
                </span>
              )}
            </div>
          </span>
        </label>
        <label style={{ display: "flex", gap: 8, alignItems: "flex-start", fontSize: c.fontSm, color: c.text }}>
          <input type="checkbox" checked={recordSuppressed} onChange={(e) => setRecordSuppressed(e.target.checked)} disabled={readOnly} style={{ marginTop: 3 }} />
          <span>
            Record a schedule's Allow misses in History
            <div style={{ fontSize: c.fontXs, color: c.textMuted, marginTop: 2 }}>
              Forbidden starts are always recorded — that is the compliance question — and so is any start other than the
              schedule that an Allow calendar holds back. Leave this off unless you want an audit row every time an Allow
              calendar holds a scheduled fire back, which for a weekdays-only calendar is every weekend.
            </div>
          </span>
        </label>
      </div>

      <DayEditor days={days} readOnly={readOnly} onSetDay={setDay} onRemoveDay={removeDay} onMerge={mergeDays} onClear={() => setDays([])} />

      {usedBy.length > 0 && (
        <div>
          <div style={sectionLabel()}>Bound {usedBy.length} {usedBy.length === 1 ? "time" : "times"}</div>
          <div style={{ display: "flex", flexWrap: "wrap", gap: 6 }}>
            {usedBy.map((b, i) => (
              <span
                key={`${b.ownerKind}:${b.ownerName}:${b.scheduleName}:${i}`}
                style={{ fontFamily: c.mono, fontSize: c.fontXs, padding: "3px 8px", borderRadius: c.radiusChip, background: c.panel2, border: `1px solid ${c.border}`, color: c.textSec }}
              >
                {b.ownerKind}: {bindingLabel(b)}
                {b.level === "definition" ? "" : ` · ${b.scheduleName}`} ({b.polarity === "only" ? "Allow" : "Forbid"})
              </span>
            ))}
          </div>
        </div>
      )}

      {err && <div style={{ color: pendingForce ? c.warning : c.danger, fontSize: c.fontSm }}>{err}</div>}

      <div style={{ display: "flex", gap: 10, flexWrap: "wrap", alignItems: "center" }}>
        {!readOnly && (
          <button onClick={save} disabled={busy} style={btn()}>
            {busy ? "Saving…" : isEdit ? "Save calendar" : "Create calendar"}
          </button>
        )}
        <button onClick={onClose} disabled={busy} style={btnGhost()}>
          {readOnly ? "← Back to calendars" : "Cancel"}
        </button>
        {isEdit && (canDelete ?? !readOnly) && (
          <span style={{ marginLeft: "auto", display: "inline-flex", gap: 8, alignItems: "center" }}>
            {pendingForce ? (
              <>
                <button onClick={() => del(true)} disabled={busy} style={dangerBtn()}>
                  Delete anyway ({usedBy.length} binding{usedBy.length === 1 ? "" : "s"})
                </button>
                <button onClick={() => { setPendingForce(false); setErr(null); }} disabled={busy} style={btnGhost()}>Cancel</button>
              </>
            ) : (
              <button onClick={() => del(false)} disabled={busy} style={dangerBtn()}>Delete calendar</button>
            )}
          </span>
        )}
      </div>
      {pendingForce && (
        <div style={{ fontSize: c.fontXs, color: c.warning, maxWidth: 620 }}>
          Forcing leaves the bindings in place as dangling names. A dangling <strong>skip</strong> binding lets the
          schedule fire (a visible, correctable policy violation); a dangling <strong>run-day</strong> binding means it
          never fires again — silence. Both are flagged in the schedule editors.
        </div>
      )}
    </div>
  );
}

// ── day list + entry paths ───────────────────────────────────────────────────

function DayEditor({
  days,
  readOnly,
  onSetDay,
  onRemoveDay,
  onMerge,
  onClear,
}: {
  days: CalendarDay[];
  readOnly: boolean;
  onSetDay: (i: number, patch: Partial<CalendarDay>) => void;
  onRemoveDay: (i: number) => void;
  onMerge: (incoming: CalendarDay[]) => void;
  onClear: () => void;
}) {
  const [paste, setPaste] = useState("");
  const [pasteOpen, setPasteOpen] = useState(false);
  const [notes, setNotes] = useState<string[]>([]);
  const today = new Date().toISOString().slice(0, 10);

  const applyParsed = (parsed: { days: CalendarDay[]; errors: string[] }, source: string) => {
    if (parsed.days.length > 0) onMerge(parsed.days);
    const msgs: string[] = [];
    msgs.push(`${source}: added ${parsed.days.length} date${parsed.days.length === 1 ? "" : "s"}.`);
    msgs.push(...parsed.errors.slice(0, 5));
    if (parsed.errors.length > 5) msgs.push(`…and ${parsed.errors.length - 5} more problems.`);
    setNotes(msgs);
  };

  const onFile = (file: File) => {
    const reader = new FileReader();
    reader.onload = () => {
      const text = String(reader.result ?? "");
      const parsed = /\.ics$/i.test(file.name) || /BEGIN:VCALENDAR/i.test(text) ? parseICS(text) : parseDayLines(text);
      applyParsed(parsed, file.name);
    };
    reader.onerror = () => setNotes([`Could not read ${file.name}.`]);
    reader.readAsText(file);
  };

  return (
    <div>
      <div style={sectionLabel()}>Days ({days.length})</div>
      {!readOnly && (
        <div style={{ display: "flex", gap: 8, flexWrap: "wrap", alignItems: "center", marginBottom: 10 }}>
          <Btn small onClick={() => onMerge([{ day: today }])}>+ Add a day</Btn>
          <Btn small onClick={() => setPasteOpen((o) => !o)}>{pasteOpen ? "Hide bulk paste" : "Paste a list"}</Btn>
          <label style={{ ...chipLabel(), cursor: "pointer" }}>
            Upload CSV or .ics
            <input
              type="file"
              accept=".csv,.txt,.ics,text/csv,text/calendar,text/plain"
              style={{ display: "none" }}
              onChange={(e) => {
                const f = e.target.files?.[0];
                if (f) onFile(f);
                e.target.value = "";
              }}
            />
          </label>
          {days.length > 0 && <Btn small onClick={onClear}>Clear all</Btn>}
        </div>
      )}

      {pasteOpen && !readOnly && (
        <div style={{ marginBottom: 10 }}>
          <textarea
            value={paste}
            onChange={(e) => setPaste(e.target.value)}
            rows={6}
            placeholder={"2026-01-01,New Year's Day\n2026-07-03,Independence Day (observed)\n2026-12-25,Christmas Day"}
            style={{ ...input(), fontFamily: c.mono, resize: "vertical" }}
          />
          <div style={{ display: "flex", gap: 8, alignItems: "center", marginTop: 6 }}>
            <Btn
              small
              onClick={() => {
                applyParsed(parseDayLines(paste), "Pasted list");
                setPaste("");
              }}
            >
              Add these dates
            </Btn>
            <span style={{ fontSize: c.fontXs, color: c.textMuted }}>
              One <code>YYYY-MM-DD</code> per line, with an optional <code>,label</code>. The label is what the History
              row says when a run is suppressed.
            </span>
          </div>
        </div>
      )}

      {notes.length > 0 && (
        <div style={{ fontSize: c.fontXs, color: c.textSec, background: c.panel2, border: `1px solid ${c.border}`, borderRadius: c.radiusSurface, padding: "8px 10px", marginBottom: 10 }}>
          {notes.map((n, i) => (
            <div key={i} style={{ color: i === 0 ? c.textSec : c.warning }}>{n}</div>
          ))}
        </div>
      )}

      {days.length === 0 ? (
        <div style={{ fontSize: c.fontSm, color: c.textMuted }}>
          No dates yet. A calendar with no days suppresses nothing — paste a list to get a year in at once.
        </div>
      ) : (
        <div style={{ display: "flex", flexDirection: "column", gap: 6, maxHeight: 360, overflowY: "auto" }}>
          {days.map((d, i) => {
            const past = d.day < today;
            return (
              <div key={`${d.day}:${i}`} style={{ display: "flex", gap: 8, alignItems: "center" }}>
                <input
                  type="date"
                  value={d.day}
                  disabled={readOnly}
                  onChange={(e) => onSetDay(i, { day: e.target.value })}
                  style={{ ...input(), width: 170, fontFamily: c.mono, opacity: past ? 0.6 : 1 }}
                />
                <input
                  value={d.label ?? ""}
                  disabled={readOnly}
                  placeholder="label (shown as the suppression reason)"
                  onChange={(e) => onSetDay(i, { label: e.target.value })}
                  style={{ ...input(), flex: 1 }}
                />
                {!readOnly && <Btn small onClick={() => onRemoveDay(i)} title="Remove this day">✕</Btn>}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}

// ── local styles (functions, never module consts: a module-level style object
// freezes the load-time palette and breaks the theme toggle — see theme.ts) ──

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div>
      <div style={sectionLabel()}>{label}</div>
      {children}
    </div>
  );
}

const sectionLabel = (): React.CSSProperties => ({
  fontSize: c.fontXs,
  fontFamily: c.sansCond,
  fontWeight: 600,
  color: c.textMuted,
  textTransform: "uppercase",
  letterSpacing: 0.7,
  marginBottom: 6,
});
const chipLabel = (): React.CSSProperties => ({
  padding: "5px 12px",
  fontSize: c.fontSm,
  fontWeight: 500,
  border: `1px solid ${c.border}`,
  borderRadius: c.radiusChip,
  background: "transparent",
  color: c.text,
  fontFamily: "inherit",
});
const input = (): React.CSSProperties => ({
  width: "100%",
  boxSizing: "border-box",
  padding: "8px 10px",
  background: c.panel2,
  border: `1px solid ${c.borderStrong}`,
  borderRadius: c.radiusChip,
  color: c.text,
  fontSize: c.fontSm,
  fontFamily: c.sans,
});
const btn = (): React.CSSProperties => ({
  padding: "9px 18px",
  background: c.primary,
  color: c.onSolid,
  border: "none",
  borderRadius: c.radiusChip,
  fontSize: c.fontSm,
  fontWeight: 600,
  cursor: "pointer",
});
const btnGhost = (): React.CSSProperties => ({
  padding: "9px 18px",
  background: "transparent",
  color: c.text,
  border: `1px solid ${c.border}`,
  borderRadius: c.radiusChip,
  fontSize: c.fontSm,
  cursor: "pointer",
});
const dangerBtn = (): React.CSSProperties => ({
  padding: "9px 18px",
  background: c.danger,
  color: c.onSolid,
  border: "none",
  borderRadius: c.radiusChip,
  fontSize: c.fontSm,
  fontWeight: 600,
  cursor: "pointer",
});
