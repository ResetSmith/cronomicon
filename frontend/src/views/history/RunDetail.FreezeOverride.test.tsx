// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.5.9 FO-6: a run started during a freeze says so, who, why and which, in
// the server's shape (scheduler.FreezeOverride's JSON).

let RUN: Record<string, unknown> = {};
const { GET } = vi.hoisted(() => ({ GET: vi.fn() }));
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return { ...actual, api: { GET } as unknown as typeof actual.api };
});

import { RunDetail } from "./ExecutionsTab";

beforeEach(() => {
  GET.mockReset();
  GET.mockImplementation(async (path: string) => (path === "/runs/{traceId}" ? { data: RUN } : { data: "" }));
});
afterEach(cleanup);

describe("the run detail of a run started during a freeze", () => {
  it("names who started it, why, and each freeze", async () => {
    RUN = {
      traceId: "t-fo",
      jobName: "deploy",
      status: "success",
      freezeOverride: {
        by: "alice@example.com",
        reason: "incident 42",
        at: "2026-12-10T10:00:00Z",
        relation: "member",
        freezes: [
          { kind: "installation", setAt: "2026-12-01T00:00:00Z", reason: "year-end" },
          { kind: "calendar", uid: "uid-fz", name: "audit", agencyId: "ag-fin", agency: "FIN", day: "2026-12-10", label: "close" },
        ],
      },
    };
    render(<MemoryRouter><RunDetail traceId="t-fo" /></MemoryRouter>);
    expect(await screen.findByText(/^Started during the installation freeze/)).toBeTruthy();
    expect(
      screen.getByText(/Started during the installation freeze \(year-end\); the freeze calendar audit of FIN \(close\) by/),
    ).toBeTruthy();
    expect(screen.getByText("alice@example.com")).toBeTruthy();
    expect(screen.getByText(/incident 42/)).toBeTruthy();
  });

  it("says nothing of a freeze on an ordinary run", async () => {
    RUN = { traceId: "t-2", jobName: "deploy", status: "success" };
    render(<MemoryRouter><RunDetail traceId="t-2" /></MemoryRouter>);
    await new Promise((r) => setTimeout(r, 20));
    expect(screen.queryByText(/^Started during/)).toBeNull();
  });

  it("names a setup run by what it does, never by its reserved name", async () => {
    RUN = { traceId: "t-3", jobName: "cronomicon:setup:prepare_new", setupAction: "prepare_new", status: "success" };
    render(<MemoryRouter><RunDetail traceId="t-3" /></MemoryRouter>);
    expect(await screen.findByText(/^Setup: /)).toBeTruthy();
    expect(screen.queryByText(/cronomicon:setup/)).toBeNull();
  });
});
