// @vitest-environment jsdom
// 2.7.2 phase 12 (P12-6, P12-7): a waiting run says Queued and can be filtered
// for, and how a run was started has one name, once, on the row and its panel.
import { afterEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";

const RUNS = [
  { traceId: "0198aaaa-bbbb-cccc-dddd-eeeeffff0001", jobName: "waits", type: "bash", status: "queued", triggerKind: "manual", triggeredBy: "a@example.com" },
  { traceId: "0198aaaa-bbbb-cccc-dddd-eeeeffff0002", jobName: "goes", type: "bash", status: "running", triggerKind: "reaction", triggeredBy: "reaction", reactedToRunId: "0198aaaa-bbbb-cccc-dddd-eeeeffff0009", reactionDepth: 1 },
];
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string, opts?: { params?: { path?: { traceId?: string } } }) =>
        path === "/runs"
          ? { data: { items: RUNS, page: 1, pageSize: 25, totalItems: 2, totalPages: 1 } }
          : path === "/runs/{traceId}"
            ? { data: RUNS.find((r) => r.traceId === opts?.params?.path?.traceId) }
            : { error: { message: "not in this test" } },
      ),
      POST: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
  };
});

import { ExecutionsTab } from "./ExecutionsTab";

afterEach(cleanup);
const show = (at = "/runs") => render(<MemoryRouter initialEntries={[at]}><ExecutionsTab /></MemoryRouter>);

describe("History's words", () => {
  it("tells a waiting run from a running one, in the row and in the filter", async () => {
    show("/runs?result=queued");
    await screen.findByText("waits");
    expect(screen.queryByText("goes")).toBeNull();
    const result = screen.getByRole("combobox", { name: /Result/ }) as HTMLSelectElement;
    expect(result.value).toBe("Queued");
    fireEvent.change(result, { target: { value: "Running" } });
    await screen.findByText("goes");
    expect(screen.queryByText("waits")).toBeNull();
  });

  it("says how a run was started under one name", async () => {
    show();
    fireEvent.click(await screen.findByText("goes"));
    await waitFor(() => expect(document.body.textContent).toContain("Reaction to"));
    expect(screen.getByRole("columnheader", { name: /Triggered By/ })).toBeTruthy();
    expect(screen.queryByRole("columnheader", { name: /^User/ })).toBeNull();
    const field = [...document.querySelectorAll("*")].filter((e) => e.children.length === 0 && /^triggered by$/i.test(e.textContent ?? "") && !e.closest("thead, label"));
    expect(field).toHaveLength(1);
  });
});
