// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.5.9 FO-13 (the review of FO2, finding 7): the freeze tick ends a queued
// run with a run-end row of outcome warning (the table allows no skipped) and
// its "Skipped: …" reason as the summary; the feed badges it Skipped. Any
// other warning row keeps its badge.

const ROWS = [
  { id: 1, kind: "run-end", outcome: "warning", actor: "system", jobName: "frozen-job", summary: "Skipped: the installation is frozen (year-end)", at: "2026-12-10T10:00:00Z" },
  { id: 2, kind: "run-end", outcome: "warning", actor: "bob@corp.example", jobName: "stopped-job", summary: "Stopped by bob", at: "2026-12-10T09:00:00Z" },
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

import { Activity } from "./Activity";

afterEach(cleanup);

describe("Activity — a queued run a freeze ended", () => {
  it("is badged Skipped, and another warning row is not", async () => {
    const q = within(render(<MemoryRouter><Activity /></MemoryRouter>).container);
    await waitFor(() => expect(q.getByText("frozen-job")).toBeTruthy());
    const card = (name: string) => {
      let el: HTMLElement | null = q.getByText(name);
      while (el && !el.style.borderLeft) el = el.parentElement;
      return el as HTMLElement;
    };
    expect(within(card("frozen-job")).getByText("Skipped")).toBeTruthy();
    expect(within(card("stopped-job")).queryByText("Skipped")).toBeNull();
  });
});
