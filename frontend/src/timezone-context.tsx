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
// else re-rendered it (item 20). ZoneLoader now holds the signed-in app until
// the zone is known; the clock arrives with /me/context, which the agency
// gate already waits for.
interface TimeCtx {
  // zone is the IANA name the app schedules and displays in, or undefined
  // while it is not known (the formatters use the browser's zone then).
  zone: string | undefined;
  clock: Clock;
  setZone: (z?: string | null) => void;
  setClock: (c?: string | null) => void;
}

const Ctx = createContext<TimeCtx>({ zone: undefined, clock: "24h", setZone: () => {}, setClock: () => {} });

export function TimeProvider({ children }: { children: ReactNode }) {
  const [zone, setZoneState] = useState<string | undefined>(appZone());
  const [clk, setClockState] = useState<Clock>(clock());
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
  const value = useMemo(() => ({ zone, clock: clk, setZone, setClock: setClockChoice }), [zone, clk, setZone, setClockChoice]);
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>;
}

export const useTime = () => useContext(Ctx);

// ZoneLoader resolves the application timezone (GET /settings/general, any
// session's) before anything below it is drawn. A failed read is not a
// failed page: the browser's zone stands in, as before.
export function ZoneLoader({ children }: { children: ReactNode }) {
  const { setZone } = useTime();
  const [ready, setReady] = useState(false);
  useEffect(() => {
    let cancelled = false;
    api
      .GET("/settings/general")
      .then(({ data }) => {
        if (!cancelled && data?.appTimezone) setZone(data.appTimezone);
      })
      .catch(() => {})
      .finally(() => {
        if (!cancelled) setReady(true);
      });
    return () => {
      cancelled = true;
    };
  }, [setZone]);
  if (!ready) {
    return <div style={{ height: "100vh", display: "grid", placeItems: "center", background: c.bg, color: c.textSec }}>Loading…</div>;
  }
  return <>{children}</>;
}
