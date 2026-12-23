// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.2 (item 20, UN-3) — through the REAL agency gate: /me/context and the
// zone are asked for side by side, no view is drawn before both are known,
// and the first view is drawn in the app zone and the person's clock.

const asked: string[] = [];
let answerGeneral: (v: unknown) => void = () => {};
let answerContext: (v: unknown) => void = () => {};
vi.mock("./api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api/client")>();
  return {
    ...actual,
    setRequestAgency: vi.fn(),
    api: {
      GET: vi.fn((path: string) => {
        asked.push(path);
        if (path === "/settings/general") return new Promise((r) => (answerGeneral = r));
        if (path === "/me/context") return new Promise((r) => (answerContext = r));
        return Promise.resolve({ data: [] });
      }),
    } as unknown as typeof actual.api,
  };
});

import { AgencyProvider } from "./agency";
import { TimeProvider, ZoneLoader } from "./timezone-context";
import { fmtClock, resetTimeForTests } from "./utils/datetime";

afterEach(() => {
  cleanup();
  resetTimeForTests();
  asked.length = 0;
});

function View() {
  return <div data-testid="t">{fmtClock("2026-12-21T14:22:00Z")}</div>;
}

const context = {
  choices: [{ id: "ag-a", name: "agency-alpha", kind: "agency" }],
  effectiveDefault: "ag-a",
  workingAgency: "ag-a",
  canOverview: false,
  globalName: "Administration",
  clock: "12h",
};

function renderApp() {
  render(
    <MemoryRouter initialEntries={["/"]}>
      <TimeProvider>
        <ZoneLoader>
          <AgencyProvider>
            <View />
          </AgencyProvider>
        </ZoneLoader>
      </TimeProvider>
    </MemoryRouter>,
  );
}

describe("the agency gate waits for the zone (2.7.2)", () => {
  it("asks both at once, and draws nothing until both answer", async () => {
    renderApp();
    expect(asked).toContain("/settings/general");
    expect(asked).toContain("/me/context"); // not after the zone: beside it
    await act(async () => answerContext({ data: context }));
    expect(screen.queryByTestId("t")).toBeNull(); // the agency is known, the zone is not
    await act(async () => answerGeneral({ data: { appTimezone: "Asia/Tokyo" } }));
    // Tokyo, and the person's 12-hour clock, from the first draw.
    expect(screen.getByTestId("t").textContent).toBe("11:22 PM");
  });

  it("the zone first, then the agency: the same first draw", async () => {
    renderApp();
    await act(async () => answerGeneral({ data: { appTimezone: "Asia/Tokyo" } }));
    expect(screen.queryByTestId("t")).toBeNull();
    await act(async () => answerContext({ data: context }));
    expect(screen.getByTestId("t").textContent).toBe("11:22 PM");
  });
});
