import { describe, it, expect, afterEach } from "vitest";
import {
  fmtInAppZone, setAppZone, appZone, appZoneParts, appZoneLocalToISO, isoToAppZoneLocal, appZoneName,
  setClock, clock, resetTimeForTests, fmtStamp, fmtStampFull, fmtClock, fmtRelative, fmtDuration, nextHourInAppZone,
} from "./datetime";

// fmtInAppZone is the single formatter every absolute timestamp routes through
// (timezone-update §5). These tests pin that the app zone is honored: a fixed UTC
// instant renders at different wall-clock hours in different app zones.

afterEach(() => resetTimeForTests()); // the zone and the clock, between tests

describe("fmtInAppZone", () => {
  it("returns the em-dash placeholder for nullish input", () => {
    expect(fmtInAppZone(null)).toBe("—");
    expect(fmtInAppZone(undefined)).toBe("—");
    expect(fmtInAppZone("")).toBe("—");
  });

  it("returns the raw string for an unparseable instant", () => {
    expect(fmtInAppZone("not-a-date")).toBe("not-a-date");
  });

  it("renders a known UTC instant in the configured app zone", () => {
    // 2026-01-15T12:00:00Z → 07:00 in New York (EST, UTC-5) that day.
    const iso = "2026-01-15T12:00:00Z";
    setAppZone("America/New_York");
    const ny = fmtInAppZone(iso, { hour: "2-digit", minute: "2-digit", hour12: false });
    expect(ny).toContain("07:00");

    // Same instant in UTC → 12:00.
    setAppZone("UTC");
    const utc = fmtInAppZone(iso, { hour: "2-digit", minute: "2-digit", hour12: false });
    expect(utc).toContain("12:00");

    expect(ny).not.toBe(utc); // the zone is actually honored
  });
});

describe("setAppZone / appZone", () => {
  it("stores and clears the zone (empty ⇒ undefined browser default)", () => {
    setAppZone("Europe/Berlin");
    expect(appZone()).toBe("Europe/Berlin");
    setAppZone("");
    expect(appZone()).toBeUndefined();
    setAppZone("Asia/Tokyo");
    setAppZone(null);
    expect(appZone()).toBeUndefined();
  });
});

describe("appZoneParts", () => {
  it("derives wall-clock parts in the app zone (for the cron preview)", () => {
    // 2026-01-15T12:00:00Z is a Thursday; in NY it is 07:00 Thu.
    const d = new Date("2026-01-15T12:00:00Z");
    setAppZone("America/New_York");
    expect(appZoneParts(d)).toEqual({ minute: 0, hour: 7, dow: 4, dom: 15, month: 1 });
    setAppZone("UTC");
    expect(appZoneParts(d)).toEqual({ minute: 0, hour: 12, dow: 4, dom: 15, month: 1 });
  });
});

// VC.2: the Activity feed stopped rendering raw ISO UTC and now routes through
// fmtInAppZone with History's exact options. Assert the formatter (a) drops the
// raw-ISO markers (no "T"/"Z"), (b) honours the app zone, and (c) is 24-hour.
describe("fmtInAppZone — Activity/History format (VC.2)", () => {
  const ACTIVITY_OPTS = { month: "short", day: "numeric", year: "numeric", hour: "2-digit", minute: "2-digit", hour12: false } as const;

  it("renders a formatted date, not the raw ISO instant", () => {
    setAppZone("UTC");
    const out = fmtInAppZone("2026-07-01T21:43:55Z", ACTIVITY_OPTS);
    expect(out).not.toContain("T");
    expect(out).not.toContain("Z");
    expect(out).toContain("2026");
    expect(out).toMatch(/21:43/); // 24-hour, app zone (UTC)
  });

  it("shifts the wall-clock time into the configured app zone", () => {
    setAppZone("America/New_York"); // UTC-4 in July
    const out = fmtInAppZone("2026-07-01T21:43:55Z", ACTIVITY_OPTS);
    expect(out).toMatch(/17:43/);
  });
});

// 2.5.2 FZ — a time typed for the freeze's window is read in the app zone,
// whatever the browser's clock says.
describe("appZoneLocalToISO / isoToAppZoneLocal", () => {
  afterEach(() => setAppZone(undefined));
  it("reads a wall time in the app zone, summer and winter", () => {
    setAppZone("America/Los_Angeles");
    expect(appZoneName()).toBe("America/Los_Angeles");
    expect(appZoneLocalToISO("2026-07-01T09:30")).toBe("2026-07-01T16:30:00Z"); // PDT, UTC-7
    expect(appZoneLocalToISO("2026-12-24T18:00")).toBe("2026-12-25T02:00:00Z"); // PST, UTC-8
    setAppZone("Europe/Berlin");
    expect(appZoneLocalToISO("2026-12-24T18:00")).toBe("2026-12-24T17:00:00Z");
  });
  it("goes back to the same wall time", () => {
    setAppZone("Asia/Tokyo");
    expect(isoToAppZoneLocal("2026-10-24T09:00:00Z")).toBe("2026-10-24T18:00");
    expect(isoToAppZoneLocal(appZoneLocalToISO("2026-10-24T18:00") as string)).toBe("2026-10-24T18:00");
  });
  it("refuses what is not a datetime-local value", () => {
    expect(appZoneLocalToISO("tomorrow")).toBeNull();
    expect(appZoneLocalToISO("")).toBeNull();
  });
});

// 2.7.2 (UN-1, UN-3, UN-Q13) — the shared forms, in the app zone and the
// person's clock.
describe("the clock and the shared forms (2.7.2)", () => {
  const iso = "2026-12-21T14:22:05Z";
  const now = Date.parse("2026-12-30T00:00:00Z");

  it("is 24-hour until a person chooses, and only '12h' is the other", () => {
    expect(clock()).toBe("24h");
    setClock("12h");
    expect(clock()).toBe("12h");
    setClock("anything");
    expect(clock()).toBe("24h");
    setClock(null);
    expect(clock()).toBe("24h");
  });

  it("fmtStamp leaves this year out, and follows the clock", () => {
    setAppZone("UTC");
    expect(fmtStamp(iso, now)).toBe("Dec 21, 14:22");
    setClock("12h");
    expect(fmtStamp(iso, now)).toBe("Dec 21, 2:22 PM");
    setClock("24h");
    expect(fmtStamp("2025-03-04T02:05:00Z", now)).toBe("Mar 4, 2025, 02:05");
  });

  it("fmtStamp's year is the app zone's: 23:30 on Dec 31 in UTC is next year in Tokyo", () => {
    setAppZone("Asia/Tokyo");
    const newYear = Date.parse("2027-01-02T00:00:00Z");
    expect(fmtStamp("2026-12-31T23:30:00Z", newYear)).toBe("Jan 1, 08:30");
  });

  it("the clock wins over an hour12 a caller still passes", () => {
    setAppZone("UTC");
    setClock("24h");
    expect(fmtInAppZone(iso, { hour: "numeric", minute: "2-digit", hour12: true })).toBe("14:22");
    setClock("12h");
    expect(fmtInAppZone(iso, { hour: "numeric", minute: "2-digit", hour12: false })).toBe("2:22 PM");
  });

  it("fmtStampFull has the year and the seconds; fmtClock the time alone", () => {
    setAppZone("UTC");
    expect(fmtStampFull(iso)).toBe("Dec 21, 2026, 14:22:05");
    expect(fmtClock(iso)).toBe("14:22");
    expect(fmtClock(iso, true)).toBe("14:22:05");
    setClock("12h");
    expect(fmtClock(iso)).toBe("2:22 PM");
    expect(fmtStamp(null)).toBe("—");
    expect(fmtStampFull("")).toBe("—");
  });

  it("a caller's 2-digit hour is not padded on the 12-hour clock", () => {
    setAppZone("UTC");
    setClock("12h");
    expect(fmtInAppZone(iso, { hour: "2-digit", minute: "2-digit" })).toBe("2:22 PM");
    setClock("24h");
    expect(fmtInAppZone("2026-12-21T02:05:00Z", { hour: "2-digit", minute: "2-digit" })).toBe("02:05");
  });

  it("the parsers stay 24-hour whatever the clock (they read the parts)", () => {
    setAppZone("UTC");
    setClock("12h");
    expect(appZoneParts(new Date("2026-12-21T14:22:00Z")).hour).toBe(14);
    expect(appZoneParts(new Date("2026-12-21T00:07:00Z")).hour).toBe(0);
    expect(isoToAppZoneLocal("2026-12-21T14:22:00Z")).toBe("2026-12-21T14:22");
    expect(appZoneLocalToISO("2026-12-21T14:22")).toBe("2026-12-21T14:22:00Z");
  });

  it("midnight is 00:xx on the 24-hour clock, never 24:xx", () => {
    setAppZone("UTC");
    expect(fmtClock("2026-12-21T00:07:00Z")).toBe("00:07");
  });

  it("fmtRelative rounds down, past and future", () => {
    const at = (secs: number) => new Date(now - secs * 1000).toISOString();
    expect(fmtRelative(at(5), now)).toBe("just now");
    expect(fmtRelative(at(-5), now)).toBe("just now");
    expect(fmtRelative(at(42), now)).toBe("42s ago");
    expect(fmtRelative(at(119), now)).toBe("1m ago");
    expect(fmtRelative(at(3599), now)).toBe("59m ago");
    expect(fmtRelative(at(47 * 3600 + 3599), now)).toBe("47h ago");
    expect(fmtRelative(at(48 * 3600), now)).toBe("2d ago");
    expect(fmtRelative(at(-3 * 3600), now)).toBe("in 3h");
    expect(fmtRelative(null, now)).toBe("—");
    expect(fmtRelative("not-a-date", now)).toBe("not-a-date");
  });

  it("fmtDuration's precise form is Analytics'", () => {
    expect(fmtDuration(850, { precise: true })).toBe("850ms");
    expect(fmtDuration(4500, { precise: true })).toBe("4.5s");
    expect(fmtDuration(0, { precise: true })).toBe("—");
    expect(fmtDuration(188_000, { precise: true })).toBe("3m 08s");
    expect(fmtDuration(850)).toBe("1s");
  });
});

// 2.7.2 (phase 5 and its review): a run-later picker's default, and a year
// typed digit by digit.
describe("nextHourInAppZone and the year (2.7.2)", () => {
  it("is an hour out, on the hour in the app zone", () => {
    setAppZone("UTC");
    expect(nextHourInAppZone(Date.parse("2026-12-21T14:22:10Z"))).toBe("2026-12-21T15:00:00Z");
    // A zone half an hour off UTC: on ITS hour, not on UTC's.
    setAppZone("Asia/Kolkata");
    // 14:22Z is 19:52 in Kolkata; an hour out is 20:52, on the hour 20:00 = 14:30Z.
    expect(nextHourInAppZone(Date.parse("2026-12-21T14:22:10Z"))).toBe("2026-12-21T14:30:00Z");
  });

  it("is never in the past, through a fall-back's repeated hour", () => {
    setAppZone("America/New_York");
    const now = Date.parse("2026-11-01T05:10:00Z"); // 01:10 EDT; an hour on is 01:10 EST
    const got = Date.parse(nextHourInAppZone(now));
    expect(got).toBeGreaterThan(now);
    expect(nextHourInAppZone(now)).toBe("2026-11-01T06:00:00Z"); // 01:00 EST
  });

  it("reads a year below 100 as that year, not as 19xx", () => {
    setAppZone("UTC");
    expect(appZoneLocalToISO("0026-03-04T05:06")).toBe("0026-03-04T05:06:00Z");
    expect(appZoneLocalToISO("2026-03-04T05:06")).toBe("2026-03-04T05:06:00Z");
  });
});

