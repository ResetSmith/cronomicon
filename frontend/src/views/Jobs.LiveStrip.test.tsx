// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.2 (the panels' review) — the job's strip agrees with the row above it. The
// row is polled; the panel is read once, and kept saying "Last run succeeded"
// under a row that had moved to Failed.

let row: Record<string, unknown>;
let runs: Record<string, unknown>[];
let runReads: Record<string, unknown>[];

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string, opts?: { params?: { query?: Record<string, unknown> } }) => {
        if (path === "/jobs") return { data: { items: [row], totalItems: 1, totalPages: 1, page: 1, pageSize: 200 } };
        if (path === "/jobs/{jobId}") return { data: { ...row } };
        if (path === "/runs") {
          const q = opts?.params?.query ?? {};
          runReads.push(q);
          const size = Number(q.pageSize), from = (Number(q.page) - 1) * size;
          return { data: { items: runs.slice(from, from + size), totalItems: runs.length } };
        }
        return { data: { items: [], bindings: [] } };
      }),
      POST: vi.fn(async () => ({ data: {} })),
      PUT: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
  };
});

import { Jobs } from "./Jobs";

const run = (n: number, status: string) => ({ traceId: `t-${n}`, jobName: "nightly", status, durationMs: 1000, startedAt: `2026-12-22T${String(n).padStart(2, "0")}:00:00Z` });
const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });
const poll = async () => {
  await act(async () => { vi.advanceTimersByTime(5000); });
  await settle();
  await settle();
};
const open = async () => {
  render(<MemoryRouter><Jobs /></MemoryRouter>);
  fireEvent.click(await screen.findByText("nightly"));
  await screen.findByText("Last run succeeded");
};

beforeEach(() => {
  localStorage.clear();
  vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
  runReads = [];
  row = { id: 1, uid: "u-1", name: "nightly", type: "bash", scope: "Prod", source: "cronomicon", status: "success", lastRunAt: "2026-12-22T02:00:00Z", nextRunAt: "2026-12-23T02:00:00Z" };
  runs = [run(2, "success"), run(1, "success")];
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

describe("a job's strip under a row that moves", () => {
  it("says the run that just failed failed, and leaves the panel open", async () => {
    await open();
    expect(screen.getByText("2 of the last 2")).toBeTruthy();
    row = { ...row, status: "danger", lastRunAt: "2026-12-22T03:00:00Z" };
    runs = [run(3, "danger"), ...runs];
    await poll();
    expect(await screen.findByText("Last run failed")).toBeTruthy();
    expect(screen.queryByText("Last run succeeded")).toBeNull();
    expect(screen.getByText("2 of the last 3")).toBeTruthy();
  });

  it("does not read the runs again while the row stands still", async () => {
    await open();
    const n = runReads.length;
    await poll();
    await poll();
    expect(runReads.length).toBe(n);
  });

  it("says Paused for the next run once the row is paused", async () => {
    await open();
    expect(screen.getByText("Next run").parentElement!.textContent).not.toMatch(/Paused/);
    row = { ...row, status: "paused" };
    await poll();
    expect(screen.getByText("Next run").parentElement!.textContent).toMatch(/Paused/);
  });

  it("reads the newest runs whatever page the table is on", async () => {
    runs = Array.from({ length: 60 }, (_, i) => run(20, i === 0 ? "success" : "danger")).map((r, i) => ({ ...r, traceId: `p-${i}` }));
    await open();
    fireEvent.click(screen.getAllByRole<HTMLButtonElement>("button", { name: /Next/ }).filter((b) => !b.disabled)[0]); // the runs table's
    await settle();
    expect(runReads.some((q) => q.page === 2)).toBe(true);
    runs = [{ ...run(21, "danger"), traceId: "newest" }, ...runs];
    row = { ...row, status: "danger", lastRunAt: "2026-12-22T21:00:00Z" };
    await poll();
    expect(await screen.findByText("Last run failed")).toBeTruthy();
  });
});
