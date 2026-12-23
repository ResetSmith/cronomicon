import { useEffect, useRef, useState } from "react";
import { api, csrfHeader, errMsg } from "../../api/client";
import type { components } from "../../api/schema";
import { useAgencyOptional } from "../../agency";
import { useClientPager, useGet } from "../../hooks";
import { c } from "../../theme";
import { Btn, Pager, fieldLabelStyle } from "../../components/ui";
import { globalAgencyName, GLOBAL_AGENCY } from "../../globalName";
import { fmtStamp } from "../../utils/datetime";
import { isFailed } from "../../components/runVocabulary";
import { agencyLabel } from "../../globalName";
import { byCount } from "../../utils/words";

// The run's acknowledgement and notes (2.5.2 OP4; OP-8 to OP-19). What a shift
// knew about a run, for the next one: an append-only thread shared by the
// agency's people and the central team, and whether someone has the run in
// hand. It sits between the run's fields and its log, on a job run's detail and
// a workflow run's. The server keeps the record (OP3); this shows it, lets
// anyone who can read the run add to it, and polls so a note another person
// adds appears while the run is open. A draft survives the poll. The newest
// entry is on top; about five show at once and the rest scroll, and past ten the
// thread is paged ten at a time.

type RunNotes = components["schemas"]["RunNotes"];

/** How long between polls of the thread while it is open. */
const POLL_MS = 15_000;

/** Entries on a page of the thread; the pager appears only past this. */
const PAGE_SIZE = 10;

/** The thread's box: five one-line notes (about 53px each) and the top of a sixth, so it reads as scrollable. */
const LIST_MAX_HEIGHT = 280;
/** A note's limit, in characters (the server's and the spec's). */
export const RUN_NOTE_MAX = 1000;

/**
 * The author's label (OP-14), from how they stood to the run's agency when
 * they wrote: one of its people (the agency's name), a global administrator,
 * or the central team (someone whose access reaches every agency; on a run
 * that is the only other reader there is), shown as the central agency.
 */
export function relationLabel(relation: string, agencyName: string, centralName: string): string {
  switch (relation) {
    case "member":
      return agencyName;
    case "global_admin":
      return "Global administrator";
    case "outside":
      return centralName;
  }
  return "";
}

/** A failed, stopped or lost run: the runs a "Not acknowledged" marker is for. */
// Fed by mapped statuses only (runs and workflow runs), hence isFailed.
export const needsAck = (status?: string | null) => isFailed(status);

/**
 * RunNotesCell — History's Notes column (OP-18, mockup board 3): a tick and the
 * note count on an acknowledged run, the count on one with notes only, "Not
 * acknowledged" on a failed, stopped or lost run nobody has taken up, and
 * nothing on the rest.
 */
export function RunNotesCell({ notes, status }: { notes?: { acknowledged: boolean; count: number } | null; status?: string | null }) {
  const count = notes?.count ?? 0;
  const noun = `${count} note${byCount(count, "", "s")}`;
  if (notes?.acknowledged) {
    return (
      <span data-testid="run-notes-cell" title={count ? `Acknowledged · ${noun}` : "Acknowledged"} style={{ display: "inline-flex", alignItems: "center", gap: 6, color: c.success }}>
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
          <path d="M3 8.5l3 3 7-7" />
        </svg>
        <span style={{ color: c.text }}>{count || ""}</span>
        <span style={{ position: "absolute", width: 1, height: 1, overflow: "hidden", clip: "rect(0 0 0 0)" }}>Acknowledged</span>
      </span>
    );
  }
  if (count) {
    return (
      <span data-testid="run-notes-cell" title={`${noun}, not acknowledged`} style={{ color: c.textSec }}>
        {noun}
      </span>
    );
  }
  if (needsAck(status)) {
    return (
      <span data-testid="run-notes-cell" style={{ display: "inline-flex", alignItems: "center", gap: 6, color: c.warning, whiteSpace: "nowrap" }}>
        <svg width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
          <circle cx="8" cy="8" r="5.5" />
        </svg>
        Not acknowledged
      </span>
    );
  }
  return null;
}

export function RunNotesPanel({
  kind,
  traceId,
  agencyId,
  offerAck,
}: {
  kind: "run" | "workflow";
  traceId: string;
  /** Whose run it is, for the authors' labels. */
  agencyId?: string | null;
  /** The run can be acknowledged here: it failed, was stopped, was lost, or is still running (it may be overdue). */
  offerAck: boolean;
}) {
  const ag = useAgencyOptional();
  const agencyName = agencyId ? (ag?.nameOf(agencyId) ?? agencyLabel(agencyId)) : "this agency";
  const central = ag?.nameOf(GLOBAL_AGENCY) ?? globalAgencyName();
  const q = useGet<RunNotes>(
    () =>
      kind === "workflow"
        ? api.GET("/workflow-runs/{traceId}/notes", { params: { path: { traceId } } })
        : api.GET("/runs/{traceId}/notes", { params: { path: { traceId } } }),
    [kind, traceId],
    POLL_MS,
  );
  const [draft, setDraft] = useState("");
  // 2.7.2 — the form is behind its button: most runs never get a note.
  const [writing, setWriting] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const acked = q.data?.acknowledged ?? null;
  const notes = q.data?.notes ?? [];
  const newest = [...notes].reverse();
  const { pageItems, total, page, pager } = useClientPager(newest, PAGE_SIZE);
  const list = useRef<HTMLOListElement>(null);
  useEffect(() => {
    if (list.current) list.current.scrollTop = 0;
  }, [page]);

  async function post(entry: "note" | "acknowledged" | "unacknowledged", body: string) {
    setBusy(true);
    setErr(null);
    const req = { body: { kind: entry, body } };
    const { error } =
      kind === "workflow"
        ? await api.POST("/workflow-runs/{traceId}/notes", { params: { path: { traceId }, header: csrfHeader }, ...req })
        : await api.POST("/runs/{traceId}/notes", { params: { path: { traceId }, header: csrfHeader }, ...req });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    // A draft nobody sent stays open (an acknowledgement taken back sends none).
    if (body) {
      setDraft("");
      setWriting(false);
    }
    // The entry just written is the newest: show the top of the first page.
    pager.setPage(0);
    if (list.current) list.current.scrollTop = 0;
    q.refetch();
  }

  const label = (relation: string) => relationLabel(relation, agencyName, central);
  const state = acked ? (
    <span data-testid="run-ack-state" style={{ display: "inline-flex", alignItems: "center", gap: 6, color: c.success, fontSize: c.fontSm, fontWeight: 600 }}>
      <svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
        <path d="M3 8.5l3 3 7-7" />
      </svg>
      Acknowledged by {acked.by}
      {label(acked.relation) && <span style={{ color: c.textMuted, fontWeight: 400 }}> · {label(acked.relation)}</span>}
      <span style={{ color: c.textMuted, fontWeight: 400 }}>, {fmtStamp(acked.at)}</span>
    </span>
  ) : null;

  return (
    // 2.7.2: a part of a sheet (panelParts.tsx), with no box of its own. It does
    // not fold: Acknowledge stays in view.
    <div data-testid="run-notes">
      <div style={{ display: "flex", alignItems: "center", gap: "6px 12px", flexWrap: "wrap", marginBottom: 8 }}>
        <span role="heading" aria-level={3} style={{ fontSize: c.fontSm, fontWeight: 600, color: c.text }}>
          Acknowledgement and notes
        </span>
        <span style={{ marginLeft: "auto" }}>
          <span style={{ display: "inline-flex", alignItems: "center", gap: 10, flexWrap: "wrap" }}>
            {state}
            {!writing && (
              <Btn small onClick={() => setWriting(true)}>
                Add note
              </Btn>
            )}
            {acked ? (
              <Btn small onClick={() => post("unacknowledged", "")} disabled={busy}>
                Remove acknowledgement
              </Btn>
            ) : (
              offerAck && (
                <Btn
                  small
                  primary
                  onClick={() => post("acknowledged", draft.trim())}
                  disabled={busy || draft.trim().length > 1000}
                  title={draft.trim() ? "Acknowledge, with the note below as its first" : "Say that you have this run in hand"}
                >
                  Acknowledge
                </Btn>
              )
            )}
          </span>
        </span>
      </div>

      {notes.length > 0 && (
        <div style={{ marginBottom: 10 }}>
          <ol ref={list} data-testid="run-notes-list" style={{ listStyle: "none", margin: 0, padding: 0, maxHeight: LIST_MAX_HEIGHT, overflowY: "auto" }}>
            {pageItems.map((n) => (
              <li key={n.id} data-testid="run-note" style={{ display: "flex", gap: 14, padding: "8px 0", borderBottom: `1px solid ${c.borderLight}` }}>
                <div style={{ width: 140, flexShrink: 0, display: "flex", flexDirection: "column", gap: 2 }}>
                  <span style={{ fontSize: c.fontSm, fontFamily: c.mono, color: c.textSec, fontVariantNumeric: "tabular-nums" }}>{fmtStamp(n.at)}</span>
                  {n.kind !== "note" && (
                    <span style={{ fontSize: c.fontXs, color: n.kind === "acknowledged" ? c.success : c.textMuted }}>
                      {n.kind === "acknowledged" ? "acknowledged" : "acknowledgement removed"}
                    </span>
                  )}
                </div>
                <div style={{ display: "flex", flexDirection: "column", gap: 2, minWidth: 0 }}>
                  <span style={{ fontSize: c.fontSm, fontWeight: 600, color: c.text }}>
                    {n.author}
                    {label(n.relation) && <span style={{ fontWeight: 400, color: c.textMuted }}> · {label(n.relation)}</span>}
                  </span>
                  {n.body && <span style={{ fontSize: c.fontSm, color: c.text, whiteSpace: "pre-wrap", overflowWrap: "anywhere" }}>{n.body}</span>}
                </div>
              </li>
            ))}
          </ol>
          {total > PAGE_SIZE && <Pager pager={pager} page={page} total={total} noun="notes" sizes={[]} />}
        </div>
      )}

      {writing && (
      <>
      <label htmlFor={`run-note-${traceId}`} style={fieldLabelStyle("0 0 4px")}>
        Add a note
      </label>
      <textarea
        id={`run-note-${traceId}`}
        rows={2}
        autoFocus
        value={draft}
        maxLength={RUN_NOTE_MAX}
        placeholder="What changed, who you spoke to, what the next shift should do"
        onChange={(e) => setDraft(e.target.value)}
        style={{
          width: "100%",
          boxSizing: "border-box",
          resize: "vertical",
          background: c.panelInput,
          color: c.text,
          border: `1px solid ${c.borderStrong}`,
          borderRadius: c.radiusChip,
          padding: "6px 8px",
          fontFamily: c.sans,
          fontSize: c.fontSm,
        }}
      />
      <div style={{ display: "flex", alignItems: "center", gap: 10, marginTop: 6, flexWrap: "wrap" }}>
        <span style={{ flex: 1, fontSize: c.fontXs, color: c.textMuted }}>
          Do not paste credentials. Notes cannot be edited once added, and each is recorded in {agencyName}'s change log.
        </span>
        <Btn small primary onClick={() => post("note", draft.trim())} disabled={busy || !draft.trim()}>
          Save note
        </Btn>
        <Btn
          small
          onClick={() => {
            setDraft("");
            setWriting(false);
          }}
          disabled={busy}
        >
          Cancel
        </Btn>
      </div>
      </>
      )}
      {(err || q.error) && <div style={{ marginTop: 6, fontSize: c.fontSm, color: c.danger }}>{err ?? q.error}</div>}
    </div>
  );
}
