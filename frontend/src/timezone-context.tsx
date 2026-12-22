import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { api } from "./api/client";
import { c } from "./theme";
import { appZone, clock, setAppZone, setClock, type Clock } from "./utils/datetime";

// The application timezone and the person's clock (2.7.2): what every time on
// screen is drawn in. Plain formatter functions read them from utils/datetime
// at call time; this context is what makes a CHANGE of either redraw the tree.
// TimeProvider sits above App, as ThemeProvider does, and App reads it
// (useTime), so a change re-renders App and with it every view: a provider
// below App would re-render only the components that read the context.
//
// Before 2.7.2 the zone was fetched by a provider nothing read: a view drawn
// before /settings/general answered kept the browser's zone until something
// else re-rendered it (item 20). Now ZoneLoader asks for the zone at once and
// marks it ready (zoneReady) when it answers, fails, or takes longer than
// ZONE_WAIT_MS; the agency gate (agency.tsx), which already waits for
// /me/context, waits for that too. The two requests run side by side, so the
// gate costs no extra round trip, and a slow settings read cannot hold the app
// for long: after the wait it opens in the browser's zone, and a late answer
// still sets the zone and redraws.
interface TimeCtx {
  // zone is the IANA name the app schedules and displays in, or undefined
  // while it is not known (the formatters use the browser's zone then).
  zone: string | undefined;
  // zoneReady is true once the zone has been asked for and answered, failed,
  // or waited for long enough. True by default, for a tree with no ZoneLoader.
  zoneReady: boolean;
  clock: Clock;
  setZone: (z?: string | null) => void;
  setClock: (c?: string | null) => void;
  markZoneReady: () => void;
}

const Ctx = createContext<TimeCtx>({
  zone: undefined,
  zoneReady: true,
  clock: "24h",
  setZone: () => {},
  setClock: () => {},
  markZoneReady: () => {},
});

// ZONE_WAIT_MS is how long the app waits for the zone before it opens in the
// browser's zone (a late answer still applies).
export const ZONE_WAIT_MS = 3000;

export function TimeProvider({ children }: { children: ReactNode }) {
  const [zone, setZoneState] = useState<string | undefined>(appZone());
  const [clk, setClockState] = useState<Clock>(clock());
  // False until ZoneLoader marks it (the signed-in app always has one). A
  // tree with no TimeProvider reads the default context, which is ready.
  const [zoneReady, setZoneReady] = useState(false);
  const markZoneReady = useCallback(() => setZoneReady(true), []);
  // The module holder first, so a formatter called in the render this state
  // change causes reads the new value.
  const setZone = useCallback((z?: string | null) => {
    setAppZone(z);
    setZoneState(appZone());
  }, []);
  const setClockChoice = useCallback((v?: string | null) => {
    setClock(v);
    setClockState(clock());
  }, []);
  const value = useMemo(
    () => ({ zone, zoneReady, clock: clk, setZone, setClock: setClockChoice, markZoneReady }),
    [zone, zoneReady, clk, setZone, setClockChoice, markZoneReady],
  );
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}

export const useTime = () => useContext(Ctx);

// ZoneLoader asks for the application timezone (GET /settings/general, any
// session's) and renders its children AT ONCE, so the agency's request starts
// beside it; the agency gate holds the views until zoneReady. A failed read,
// or none within ZONE_WAIT_MS, opens in the browser's zone, as before.
export function ZoneLoader({ children }: { children: ReactNode }) {
  const { setZone, markZoneReady } = useTime();
  useEffect(() => {
    let cancelled = false;
    const wait = setTimeout(() => {
      if (!cancelled) markZoneReady();
    }, ZONE_WAIT_MS);
    api
      .GET("/settings/general")
      .then(({ data }) => {
        if (!cancelled && data?.appTimezone) setZone(data.appTimezone);
      })
      .catch(() => {})
      .finally(() => {
        clearTimeout(wait);
        if (!cancelled) markZoneReady();
      });
    return () => {
      cancelled = true;
      clearTimeout(wait);
    };
  }, [setZone, markZoneReady]);
  return <>{children}</>;
}

// ZoneGate holds its children on "Loading…" until the zone is ready. The
// agency gate does the same in the app; this is for a tree without it.
export function ZoneGate({ children }: { children: ReactNode }) {
  const { zoneReady } = useTime();
  if (!zoneReady) {
    return <div style={{ height: "100vh", display: "grid", placeItems: "center", background: c.bg, color: c.textSec }}>Loading…</div>;
  }
  return <>{children}</>;
}
