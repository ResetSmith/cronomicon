// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, render, screen } from "@testing-library/react";

// 2.7.2 (item 20) — the application timezone is known before the first view
// is drawn, and a change of the zone or the clock redraws views that do not
// read the context themselves (as a theme change does).

let resolveGeneral: (v: unknown) => void = () => {};
vi.mock("./api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn((path: string) => {
        if (path === "/settings/general") return new Promise((r) => (resolveGeneral = r));
        return Promise.resolve({ data: {} });
      }),
    } as unknown as typeof actual.api,
  };
});

import { TimeProvider, ZONE_WAIT_MS, ZoneLoader, useTime } from "./timezone-context";

// The agency gate's rule (agency.tsx) without the agency: hold until the zone
// is ready. agency.time.test.tsx exercises the real gate.
function ZoneGate({ children }: { children: React.ReactNode }) {
  const { zoneReady } = useTime();
  return zoneReady ? <>{children}</> : <div>Loading…</div>;
}
import { fmtClock, resetTimeForTests } from "./utils/datetime";

afterEach(() => {
  cleanup();
  resetTimeForTests();
  vi.useRealTimers();
});

const iso = "2026-12-21T14:22:00Z";
// A view that does not read the context: it formats at render, as every view does.
function Plain() {
  return <div data-testid="t">{fmtClock(iso)}</div>;
}
// The App's role: it reads the context, so a change re-renders the tree.
function Top({ children }: { children: React.ReactNode }) {
  useTime();
  return <>{children}</>;
}

describe("the zone and the clock (2.7.2)", () => {
  it("asks for the zone beside what is below it, and draws nothing until it is known", async () => {
    // The agency's own request starts as the zone's does: ZoneLoader renders
    // its children at once (the gate is below it, as the agency gate is).
    let sibling = false;
    function AgencyLike() {
      sibling = true;
      return (
        <ZoneGate>
          <Plain />
        </ZoneGate>
      );
    }
    render(
      <TimeProvider>
        <Top>
          <ZoneLoader>
            <AgencyLike />
          </ZoneLoader>
        </Top>
      </TimeProvider>,
    );
    expect(sibling).toBe(true);
    // The tests run in UTC; nothing may show 14:22 (the browser's zone) first.
    expect(screen.queryByTestId("t")).toBeNull();
    await act(async () => resolveGeneral({ data: { appTimezone: "Asia/Tokyo" } }));
    expect(screen.getByTestId("t").textContent).toBe("23:22");
  });

  it("falls back to the browser's zone when the zone cannot be read", async () => {
    render(
      <TimeProvider>
        <ZoneLoader>
          <ZoneGate>
            <Plain />
          </ZoneGate>
        </ZoneLoader>
      </TimeProvider>,
    );
    await act(async () => resolveGeneral({ error: { message: "nope" } }));
    expect(screen.getByTestId("t").textContent).toBe("14:22");
  });

  it("opens in the browser's zone after the wait, and a late answer still redraws", async () => {
    vi.useFakeTimers();
    function AppLike() {
      useTime();
      return (
        <ZoneLoader>
          <ZoneGate>
            <Plain />
          </ZoneGate>
        </ZoneLoader>
      );
    }
    render(
      <TimeProvider>
        <AppLike />
      </TimeProvider>,
    );
    expect(screen.queryByTestId("t")).toBeNull();
    await act(async () => {
      vi.advanceTimersByTime(ZONE_WAIT_MS);
    });
    expect(screen.getByTestId("t").textContent).toBe("14:22");
    await act(async () => resolveGeneral({ data: { appTimezone: "Asia/Tokyo" } }));
    expect(screen.getByTestId("t").textContent).toBe("23:22");
  });

  it("a change of the clock redraws a view that does not read the context", async () => {
    let setClock: (c: string) => void = () => {};
    function Grab() {
      setClock = useTime().setClock;
      return null;
    }
    // As App does: the views are made in the reader's own render, so its
    // re-render makes them again. (Children passed in from outside would be
    // the same elements, and React would skip them.)
    function AppLike() {
      useTime();
      return (
        <>
          <Grab />
          <Plain />
        </>
      );
    }
    render(
      <TimeProvider>
        <AppLike />
      </TimeProvider>,
    );
    expect(screen.getByTestId("t").textContent).toBe("14:22");
    await act(async () => setClock("12h"));
    expect(screen.getByTestId("t").textContent).toBe("2:22 PM");
  });
});
