// CAL-14 / CAL-15 — the Run dialog's calendar note.
//
// A schedule entry's calendars gate SCHEDULED fires only. A manual run — now or
// deferred as an ad-hoc pending run — is never blocked by one, and that is
// deliberate: an operator running a job by hand on a holiday is usually doing so
// precisely because it is a holiday. So for those this is a warning, never a block.
//
// A freeze calendar is the exception (FX-Q2, scheduler/gate.go: OriginManual and
// OriginPromotionAdHoc have globalFreeze): a freeze stops a person's Run too, and
// the server refuses it (409 suppressed_by_calendar). Until 2.5.3 this note named
// the freeze and then said the run "will still happen", which it did not; the
// freeze is judged on its own now, whether or not the job has a schedule, and
// never masked by an entry's own calendar.
//
// It exists because the surprise runs the other way too: someone who bound a
// run-day (only) calendar to a job expects "this runs on business days", and
// discovering at 09:00 on a Sunday that the manual run went through anyway is
// worse learned from the run log than from the dialog.
import { c } from "../../theme";
import { dayInAppZone, suppressionFor, useAgencyCalendars, useCalendars } from "./calendars";

export interface EntryBinding {
  scheduleName?: string;
  skipCalendars?: string[];
  onlyCalendars?: string[];
}

/**
 * `at` is the instant the run would happen: null for "now". `entries` are the
 * job's (or workflow's) schedule entries — the note speaks for whichever of them
 * carries a binding, since a manual run has no entry of its own.
 */
export function RunCalendarNote({
  entries,
  at,
  agency,
  freezeSaidElsewhere,
}: {
  entries: EntryBinding[];
  at: string | null;
  agency?: string;
  /**
   * 2.5.9 FO-9: the server's freeze note speaks for "now" (every freeze in
   * force, the installation's too, with the override): this one then says
   * nothing of a freeze, and still speaks for a deferred instant.
   */
  freezeSaidElsewhere?: boolean;
}) {
  // `agency` (2.4.1): the definition's agency, whose calendars the entries are
  // judged by (see useAgencyCalendars). The Run dialog passes it (2.4.2,
  // present defect 68: it passed none, and every agency's calendars were asked).
  const { calendars } = useCalendars();
  const bound = entries.flatMap((e) => [...(e.skipCalendars ?? []), ...(e.onlyCalendars ?? [])]);
  const { globals, daysByName: days } = useAgencyCalendars(calendars, agency, bound);

  if (bound.length === 0 && globals.length === 0) return null;
  const day = dayInAppZone(at ?? Date.now());

  // The agency's freeze, judged alone: it stops this run, whatever the entries say.
  const frozen = freezeSaidElsewhere ? null : suppressionFor(day, [], [], days, globals);

  // One line per entry whose own calendars disagree with this instant; entries
  // that would have fired normally say nothing.
  const notes: string[] = [];
  for (const e of entries) {
    const sup = suppressionFor(day, e.skipCalendars ?? [], e.onlyCalendars ?? [], days);
    if (!sup) continue;
    const which = e.scheduleName ? `Schedule "${e.scheduleName}"` : "This job's schedule";
    notes.push(
      sup.reason === "only"
        ? `${which} only runs on days in ${sup.by}, and ${at ? "that instant" : "today"} is not one of them.`
        : `${which} would be suppressed ${at ? "then" : "today"} by ${sup.label ? `${sup.label} (${sup.by})` : sup.by}.`,
    );
  }
  if (notes.length === 0 && !frozen) return null;

  return (
    <div
      style={{
        marginTop: 10,
        padding: "8px 10px",
        borderRadius: c.radiusSurface,
        border: `1px solid ${c.warning}30`,
        background: c.warningBg,
        color: c.textSec,
        fontSize: c.fontXs,
        lineHeight: 1.5,
      }}
    >
      {notes.map((n, i) => (
        <div key={i}>{n}</div>
      ))}
      {frozen ? (
        <div data-testid="run-frozen" style={{ marginTop: notes.length > 0 ? 4 : 0, color: c.warning, fontWeight: 600 }}>
          {at ? "That day" : "Today"} is frozen by {frozen.label ? `${frozen.label} (${frozen.by})` : frozen.by}: a freeze stops
          every start of this agency, a person&rsquo;s Run included, so this run{" "}
          {at
            ? "waits at the instant you picked until the freeze ends, and is recorded as missed if that is more than a day later"
            : "will be refused"}.
        </div>
      ) : (
        <div style={{ marginTop: 4 }}>
          A schedule&rsquo;s calendars gate its fires only — this run will still happen{at ? " at the instant you picked" : ""}.
        </div>
      )}
    </div>
  );
}
