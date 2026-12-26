// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.2 P12-4: a step's row names its workflow, and a run or workflow that did
// not succeed says why. Two failures for two reasons stay two rows.
const base = { kind: "run-end", outcome: "failure", actor: "scheduler", jobName: "load", workflowName: "nightly", summary: "" };
const ROWS = [
  { ...base, id: 1, reason: "its runner stopped answering", reasonCode: "runner_lost", at: "2026-12-10T10:00:00Z" },
  { ...base, id: 2, reason: "a script it needs is gone", at: "2026-12-10T09:00:00Z" },
  { ...base, id: 3, reason: "a script it needs is gone", at: "2026-12-10T08:00:00Z" },
  { id: 4, kind: "workflow-end", outcome: "failure", actor: "scheduler", workflowName: "month-end", reason: "load did not start: x", at: "2026-12-10T07:00:00Z" },
  { id: 5, kind: "run-end", outcome: "success", actor: "scheduler", jobName: "alone", note: "the end of its log was not kept", at: "2026-12-10T06:00:00Z" },
];

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/activity") return { data: { items: ROWS, totalItems: ROWS.length, totalPages: 1, page: 1, pageSize: 25 } };
        if (path === "/activity/actors") return { data: { users: [], runners: [], system: [] } };
        if (path === "/me") return { data: { email: "op@ex.com", roles: ["operator"] } };
        return { data: [] };
      }),
    } as unknown as typeof actual.api,
  };
});

import { Activity, activityKey } from "./Activity";

afterEach(cleanup);

it("does not tell two entries apart by the code behind the same words", () => {
  const e = { kind: "run-end", reason: "the server failed" };
  expect(activityKey({ ...e, reasonCode: "internal" })).toBe(activityKey({ ...e, reasonCode: "db_error" }));
});

describe("Activity: whose step it was, and why it failed", () => {
  it("says both, and does not fold two reasons into one row", async () => {
    render(<MemoryRouter><Activity /></MemoryRouter>);
    await waitFor(() => expect(screen.getAllByText("load")).toHaveLength(2)); // three rows, the last two folded
    expect(screen.getAllByText("· in nightly")).toHaveLength(2);
    // 2.7.3: the code is the tooltip, where there is one.
    expect(screen.getByText("its runner stopped answering").title).toBe("runner_lost");
    expect(screen.getByText("its runner stopped answering").parentElement!.textContent).toBe("Reason: its runner stopped answering");
    expect(screen.getByText("a script it needs is gone").title).toBe("");
    expect(screen.getByText("×2")).toBeTruthy();
    // A workflow's own row is not "in" itself; a run on its own is in none.
    expect(screen.getByText("load did not start: x").parentElement!.textContent).toBe("Reason: load did not start: x");
    expect(screen.queryByText("· in month-end")).toBeNull();
    expect(screen.getByText("the end of its log was not kept").parentElement!.textContent).toBe("Note: the end of its log was not kept");
    expect(screen.queryByText(/a workflow/)).toBeNull();
    // One line per entry: the line's tooltip gives the whole of it, code included.
    fireEvent.click(screen.getByRole("button", { name: /compact/i }));
    expect(screen.getByText("Reason: its runner stopped answering").title).toBe("Reason: its runner stopped answering (runner_lost)");
    expect(screen.getByText("Reason: a script it needs is gone").title).toBe("Reason: a script it needs is gone");
  });
});
