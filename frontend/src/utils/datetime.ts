// Shared timestamp formatting in the application timezone (timezone-update §5).
//
// Every absolute timestamp in the UI renders in the *app* zone — the same zone
// the scheduler fires in — so "2 a.m." means the same thing in the schedule
// editor, the Upcoming list, run History, and reality. The app zone is held in a
// module-level variable (NOT a captured const — it is read at call time) set once
// at startup by TimezoneProvider from GET /settings/general.appTimezone. Plain
// formatter functions can't use React context, so the holder is the bridge.
//
// `undefined` means "no app zone resolved yet / fall back to the browser zone" —
// toLocaleString/Intl treat `timeZone: undefined` as the runtime default, so the
// UI degrades gracefully to browser-local before the fetch completes.

let _appZone: string | undefined;

// setAppZone installs the effective app zone (an IANA name). Empty/nullish clears
// it back to the browser-default behavior.
export function setAppZone(z?: string | null): void {
  _appZone = z && z.trim() ? z : undefined;
}

// appZone returns the current app zone, or undefined when unset (browser default).
export function appZone(): string | undefined {
  return _appZone;
}

// 2.7.2 (UN-3) — the person's clock, "24h" (the default) or "12h", from GET
// /me/context. Held here beside the zone for the same reason: plain formatter
// functions read it at call time. A change re-renders the tree through
// TimeProvider (timezone-context.tsx).
export type Clock = "24h" | "12h";
let _clock: Clock = "24h";

// setClock installs the person's clock; anything but "12h" is the default.
export function setClock(c?: string | null): void {
  _clock = c === "12h" ? "12h" : "24h";
}

// clock returns the person's clock.
export function clock(): Clock {
  return _clock;
}

// resetTimeForTests puts the zone and the clock back to their defaults (the
// browser's zone, 24-hour), as resetSectionChoicesForTests does for folds.
export function resetTimeForTests(): void {
  _appZone = undefined;
  _clock = "24h";
}

// fmtInAppZone formats an ISO instant in the app zone. The shared core every
// absolute-timestamp formatter routes through. Returns "—" for nullish input and
// the raw string for an unparseable one (matching the prior per-view formatters).
//
// 2.7.2: the hours follow the person's clock. `hour12` is DROPPED from the
// caller's options, since Intl lets it override hourCycle and a caller that
// still passed it would defeat the choice; the guard test refuses one anyway.
// (Not `hour12: false` for 24-hour either: some engines draw midnight "24:05".)
export function fmtInAppZone(iso?: string | null, opts?: Intl.DateTimeFormatOptions): string {
  if (iso == null || iso === "") return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return String(iso);
  const o: Intl.DateTimeFormatOptions = { ...(opts ?? {}) };
  delete o.hour12;
  // "2-digit" pads a 12-hour clock ("02:22 PM"), unlike every other time;
  // "numeric" pads the 24-hour clock anyway ("02:22"), so it is used for both.
  if (o.hour === "2-digit") o.hour = "numeric";
  return d.toLocaleString(undefined, { ...o, hourCycle: _clock === "12h" ? "h12" : "h23", timeZone: _appZone });
}

// isCurrentYear reports whether an instant falls in this year in the app zone.
function isCurrentYear(d: Date, now: number): boolean {
  const year = (t: Date) => t.toLocaleString("en-US", { year: "numeric", timeZone: _appZone });
  return year(d) === year(new Date(now));
}

// fmtStamp is THE absolute form (2.7.2 UN-1, UN-Q13): month, day, hour and
// minute in the app zone and the person's clock, the year only when it is not
// this year: "Dec 21, 14:22", "Dec 21, 2:22 PM", "Dec 21, 2025, 14:22". For a
// table cell and a fact; fmtStampFull for a detail field.
export function fmtStamp(iso?: string | null, now: number = Date.now()): string {
  if (iso == null || iso === "") return "—";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return String(iso);
  return fmtInAppZone(iso, {
    month: "short",
    day: "numeric",
    ...(isCurrentYear(d, now) ? {} : { year: "numeric" as const }),
    hour: "numeric",
    minute: "2-digit",
  });
}

// fmtStampFull is the absolute form with the year always and the seconds, for
// a detail field where the exact moment matters (a run's "Started at").
export function fmtStampFull(iso?: string | null): string {
  return fmtInAppZone(iso, { year: "numeric", month: "short", day: "numeric", hour: "numeric", minute: "2-digit", second: "2-digit" });
}

// fmtClock is the time of day alone, in the app zone and the person's clock:
// "14:22" / "2:22 PM" (Activity's time column, the Score's axis).
export function fmtClock(iso?: string | null, withSeconds = false): string {
  return fmtInAppZone(iso, { hour: "numeric", minute: "2-digit", ...(withSeconds ? { second: "2-digit" as const } : {}) });
}

// fmtRelative is THE relative form (2.7.2 UN-1): "just now" under 10 s; then
// seconds, minutes under an hour, hours under 48 h, days; "… ago" for the
// past and "in …" for the future. Rounded DOWN, so a label never says more
// time has passed (or is left) than has. `now` is passed for tests; "—" for no
// value (a caller that means "never" says so itself).
export function fmtRelative(iso?: string | null, now: number = Date.now()): string {
  if (iso == null || iso === "") return "—";
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return String(iso);
  const delta = now - t;
  const abs = Math.abs(delta);
  const s = Math.floor(abs / 1000);
  if (s < 10) return "just now";
  let amount: string;
  if (s < 60) amount = `${s}s`;
  else if (s < 3600) amount = `${Math.floor(s / 60)}m`;
  else if (s < 48 * 3600) amount = `${Math.floor(s / 3600)}h`;
  else amount = `${Math.floor(s / 86400)}d`;
  return delta >= 0 ? `${amount} ago` : `in ${amount}`;
}

// fmtDuration renders a run duration compactly: "45s", "3m 08s" (seconds padded),
// or "1h 05m" (drops seconds past an hour). One formatter across History,
// Workflows, Dashboard and Jobs (CC.19), superseding four drifted copies.
// Returns "—" for nullish input.
//
// 2.7.2 (F6): `precise` is Analytics' form (it had its own fmtMs): under a
// second in milliseconds ("850ms"), under a minute to a tenth ("4.5s"), and
// "—" for zero or less (no measure); past a minute as above.
export function fmtDuration(ms?: number | null, opts?: { precise?: boolean }): string {
  if (ms == null) return "—";
  if (opts?.precise) {
    if (ms <= 0) return "—";
    if (ms < 1000) return `${Math.round(ms)}ms`;
    if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  }
  const s = Math.round(ms / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${String(s % 60).padStart(2, "0")}s`;
  return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, "0")}m`;
}

const WEEKDAY_IDX: Record<string, number> = {
  Sun: 0,
  Mon: 1,
  Tue: 2,
  Wed: 3,
  Thu: 4,
  Fri: 5,
  Sat: 6,
};

// appZoneParts returns the wall-clock minute/hour/day-of-week of an absolute
// instant AS SEEN IN THE APP ZONE — so the client-side cron preview matches the
// zone the server fires in, not the browser's (timezone-update §5.3, OD-TZ2).
// The parts formatter is cached per zone: constructing Intl.DateTimeFormat is
// ~100× the cost of formatToParts, and the cron preview probes thousands of
// instants per keystroke through this function.
let _partsFmt: Intl.DateTimeFormat | undefined;
let _partsFmtZone: string | undefined;

export function appZoneParts(d: Date): { minute: number; hour: number; dow: number; dom: number; month: number } {
  if (!_partsFmt || _partsFmtZone !== _appZone) {
    _partsFmt = new Intl.DateTimeFormat("en-US", {
      timeZone: _appZone,
      hour: "2-digit",
      minute: "2-digit",
      day: "numeric",
      month: "numeric",
      weekday: "short",
      hour12: false,
    });
    _partsFmtZone = _appZone;
  }
  const parts = _partsFmt.formatToParts(d);
  let minute = 0;
  let hour = 0;
  let dow = 0;
  // dom/month (FX-F2): the cron preview matched only minute/hour/weekday, so
  // the shipped "Monthly 1st 00:00" preset previewed as DAILY at 00:00 — the
  // server's projection was right and the editor's live preview lied.
  let dom = 1;
  let month = 1;
  for (const p of parts) {
    if (p.type === "minute") minute = parseInt(p.value, 10);
    else if (p.type === "hour") hour = parseInt(p.value, 10) % 24; // "24:xx" midnight → 0
    else if (p.type === "weekday") dow = WEEKDAY_IDX[p.value] ?? 0;
    else if (p.type === "day") dom = parseInt(p.value, 10);
    else if (p.type === "month") month = parseInt(p.value, 10);
  }
  return { minute, hour, dow, dom, month };
}

// appZoneName is the zone times are entered and shown in: the app zone, else
// the browser's (as fmtInAppZone falls back).
export function appZoneName(): string {
  return _appZone ?? Intl.DateTimeFormat().resolvedOptions().timeZone;
}

// zoneOffsetMs is the app zone's wall clock minus UTC at an instant, in ms.
function zoneOffsetMs(at: number): number {
  const parts = new Intl.DateTimeFormat("en-US", {
    timeZone: _appZone,
    hourCycle: "h23",
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  }).formatToParts(new Date(at));
  const get = (type: string) => Number(parts.find((p) => p.type === type)?.value ?? 0);
  // setUTCFullYear, not Date.UTC's year: Date.UTC reads 0 to 99 as 1900 to 1999.
  const asDate = new Date(Date.UTC(2000, get("month") - 1, get("day"), get("hour"), get("minute"), get("second")));
  asDate.setUTCFullYear(get("year"));
  const asUTC = asDate.getTime();
  return asUTC - Math.floor(at / 1000) * 1000;
}

// appZoneLocalToISO turns a wall-clock time typed IN THE APP ZONE (a
// datetime-local value, "YYYY-MM-DDTHH:mm") into the UTC instant it names
// (2.5.2 FZ: a datetime-local input speaks the browser's clock, so it is read
// through the app zone instead, and the label says which). Null for a value
// that is not one.
export function appZoneLocalToISO(local: string): string | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})$/.exec(local.trim());
  if (!m) return null;
  const [y, mo, d, h, mi] = m.slice(1).map(Number);
  // setUTCFullYear, not Date.UTC's year: Date.UTC reads 0 to 99 as 1900 to
  // 1999, which a year being typed digit by digit passes through.
  const base = new Date(Date.UTC(2000, mo - 1, d, h, mi));
  base.setUTCFullYear(y);
  const wall = base.getTime();
  let t = wall;
  for (let i = 0; i < 3; i++) t = wall - zoneOffsetMs(t);
  return new Date(t).toISOString().replace(/\.\d{3}Z$/, "Z");
}

// nextHourInAppZone is one hour from now, on the hour IN THE APP ZONE (a
// zone half an hour off the browser's would otherwise land on :30): the
// default of a run-later picker (2.7.2).
//
// The instant is floored, not its wall-clock text: during a fall-back's
// repeated hour the text "01:00" names the FIRST 01:00, which may be in the
// past (the review of phase 5). It is never at or before now.
export function nextHourInAppZone(now: number = Date.now()): string {
  const HOUR = 60 * 60 * 1000;
  const t = now + HOUR;
  const wall = t + zoneOffsetMs(t);
  let at = t - (((wall % HOUR) + HOUR) % HOUR);
  if (at <= now) at += HOUR;
  return new Date(Math.floor(at / 1000) * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");
}

// isoToAppZoneLocal is the reverse, for prefilling a datetime-local input.
export function isoToAppZoneLocal(iso: string): string {
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return "";
  return new Date(t + zoneOffsetMs(t)).toISOString().slice(0, 16);
}
