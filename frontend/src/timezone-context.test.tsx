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

import { TimeProvider, ZoneLoader, useTime } from "./timezone-context";
import { fmtClock, resetTimeForTests } from "./utils/datetime";

afterEach(() => {
  cleanup();
  resetTimeForTests();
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
  it("draws nothing until the zone is known, then draws in it", async () => {
    render(
      <TimeProvider>
        <Top>
          <ZoneLoader>
            <Plain />
          </ZoneLoader>
        </Top>
      </TimeProvider>,
    );
    // The tests run in UTC; nothing may show 14:22 (the browser's zone) first.
    expect(screen.queryByTestId("t")).toBeNull();
    await act(async () => resolveGeneral({ data: { appTimezone: "Asia/Tokyo" } }));
    expect(screen.getByTestId("t").textContent).toBe("23:22");
  });

  it("falls back to the browser's zone when the zone cannot be read", async () => {
    render(
      <TimeProvider>
        <ZoneLoader>
          <Plain />
        </ZoneLoader>
      </TimeProvider>,
    );
    await act(async () => resolveGeneral({ error: { message: "nope" } }));
    expect(screen.getByTestId("t").textContent).toBe("14:22");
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
