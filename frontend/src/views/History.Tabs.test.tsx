// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.2 (item 16, UN-Q4) — Schedule Pushes is offered only while there is a
// record to show, and still opens from an address that names it.

let PUSHES: { totalItems?: number } | null = { totalItems: 0 };
vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/schedule-pushes") return PUSHES ? { data: { items: [], ...PUSHES } } : { error: { message: "no" } };
        return { data: { items: [], totalItems: 0, totalPages: 0, page: 1, pageSize: 25 } };
      }),
    } as unknown as typeof actual.api,
  };
});
// The panels are not what is under test.
vi.mock("./history/ExecutionsTab", () => ({ ExecutionsTab: () => <div>executions</div> }));
vi.mock("./history/WorkflowRunsTab", () => ({ WorkflowRunsTab: () => <div /> }));
vi.mock("./history/ChangeLogTab", () => ({ ChangeLogTab: () => <div /> }));
vi.mock("./history/SchedulePushesTab", () => ({ SchedulePushesTab: () => <div>pushes</div> }));
vi.mock("./history/GitSyncTab", () => ({ GitSyncTab: () => <div /> }));
vi.mock("./history/AnalyticsTab", () => ({ AnalyticsTab: () => <div /> }));

import { History } from "./History";

afterEach(cleanup);

const show = (url = "/history") =>
  render(
    <MemoryRouter initialEntries={[url]}>
      <History />
    </MemoryRouter>,
  );

describe("History's Schedule Pushes tab (2.7.2)", () => {
  it("is not offered while there are no pushes", async () => {
    PUSHES = { totalItems: 0 };
    show();
    await waitFor(() => expect(screen.getByRole("button", { name: "Git Sync" })).toBeTruthy());
    await new Promise((r) => setTimeout(r, 0));
    expect(screen.queryByRole("button", { name: "Schedule Pushes" })).toBeNull();
  });

  it("is offered when there are some", async () => {
    PUSHES = { totalItems: 3 };
    show();
    expect(await screen.findByRole("button", { name: "Schedule Pushes" })).toBeTruthy();
  });

  it("still opens from an address that names it, and when the count fails", async () => {
    PUSHES = { totalItems: 0 };
    show("/history?tab=schedule-pushes");
    expect(screen.getByRole("button", { name: "Schedule Pushes" })).toBeTruthy();
    expect(screen.getByText("pushes")).toBeTruthy();
    // Clicking away does not take it away.
    fireEvent.click(screen.getByRole("button", { name: "Git Sync" }));
    await new Promise((r) => setTimeout(r, 0));
    expect(screen.getByRole("button", { name: "Schedule Pushes" })).toBeTruthy();
    cleanup();
    PUSHES = null;
    show();
    expect(await screen.findByRole("button", { name: "Schedule Pushes" })).toBeTruthy();
  });
});
