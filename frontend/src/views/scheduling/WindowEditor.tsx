import { c } from "../../theme";
import { ZoneDateTimeInput } from "../../components/ZoneDateTimeInput";
import { validateWindow, type ActivationWindow } from "./cron";

// Activation-window editor (AW-10/AW-11) — shared by the Schedule Builder and the
// Job Composer's inline-schedule rows so both author the window identically.
//
// 2.7.2 (F7): the two times are typed in the APPLICATION's timezone (the zone
// the scheduler fires in and every time is shown in) through
// ZoneDateTimeInput, which names it. Before, they were the browser's wall
// clock with an "= … (app zone)" hint beside them.

export interface WindowEditorProps {
  value: ActivationWindow;
  onChange: (next: ActivationWindow) => void;
  /** Compact mode drops the explanatory copy — used inside inline-schedule rows. */
  compact?: boolean;
  /** Once-mode: the start IS the fire instant, so it is labelled "Fires at" (FX-F3). */
  startIsFireInstant?: boolean;
}

export function WindowEditor({ value, onChange, compact, startIsFireInstant }: WindowEditorProps) {
  const err = validateWindow(value);
  const labelStyle: React.CSSProperties = { color: c.textSec, fontSize: c.fontXs, marginBottom: 4 };

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
      {!compact && (
        <div style={{ color: c.textSec, fontSize: c.fontSm }}>
          Optional. Leave blank to start firing immediately and never expire. A start date
          defers the first run without changing the cron; an end date stops it after that
          instant. Scheduled runs only — manual runs ignore the window.
        </div>
      )}
      <div style={{ display: "flex", gap: 12, flexWrap: "wrap" }}>
        <div style={{ display: "flex", flexDirection: "column", minWidth: 210 }}>
          <label style={labelStyle} htmlFor="window-start">
            {startIsFireInstant ? "Fires at" : "Starts"}
          </label>
          <ZoneDateTimeInput id="window-start" value={value.startAt} onChange={(startAt) => onChange({ ...value, startAt })} />
        </div>
        <div style={{ display: "flex", flexDirection: "column", minWidth: 210 }}>
          <label style={labelStyle} htmlFor="window-end">
            Ends
          </label>
          <ZoneDateTimeInput id="window-end" value={value.endAt} onChange={(endAt) => onChange({ ...value, endAt })} />
        </div>
      </div>
      {err && <div style={{ color: c.danger, fontSize: c.fontXs }}>{err}</div>}
    </div>
  );
}
