// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.2 (the owner, 2026-12-22) — a failed job that was a workflow's step says
// so on its row, and its detail opens the workflow's run. The link leaves one
// History tab for another, which used to change the address and nothing else.

const STEP = {
  traceId: "0192abcd-1111-7000-8000-000000000001", jobName: "load-customers", jobUid: "j-1", type: "bash", kind: "job",
  status: "danger", triggerKind: "workflow", triggeredBy: "ops@example.com",
  workflowTraceId: "0192abcd-9999-7000-8000-000000000009", workflowName: "nightly-load", ownerAgency: "ag-a",
  startedAt: "2026-12-22T01:00:00Z", completedAt: "2026-12-22T01:01:00Z",
};
const ALONE = { ...STEP, traceId: "0192abcd-2222-7000-8000-000000000002", jobName: "report", triggerKind: "manual", workflowTraceId: null, workflowName: undefined };
const WF = { traceId: STEP.workflowTraceId, workflowName: "nightly-load", status: "danger", triggerKind: "scheduled", scheduleName: "at-two", startedAt: "2026-12-22T01:00:00Z" };

const { GET } = vi.hoisted(() => ({ GET: vi.fn() }));
vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return { ...actual, api: { GET } as unknown as typeof actual.api };
});
vi.mock("../agency", async (importOriginal) => ({ ...(await importOriginal<typeof import("../agency")>()), useEnsureAgency: () => {} }));

import { History } from "./History";

const page = (items: unknown[]) => ({ data: { items, totalItems: items.length, totalPages: 1, page: 1, pageSize: 25 } });
type Call = [string, { params?: { query?: Record<string, unknown> } } | undefined];
const last = (path: string) => (GET.mock.calls as Call[]).filter((x) => x[0] === path).at(-1)?.[1]?.params?.query ?? {};

beforeEach(() => {
  localStorage.clear();
  GET.mockReset();
  GET.mockImplementation(async (path: string) => {
    if (path === "/runs") return page([STEP, ALONE]);
    if (path === "/runs/{traceId}") return { data: STEP };
    if (path === "/workflow-runs") return page([WF]);
    if (path === "/workflow-runs/{traceId}") return { data: { ...WF, steps: [], jobRuns: [] } };
    if (path.startsWith("/runs/{traceId}/log")) return { data: "", response: new Response("") };
    if (path.startsWith("/runs/{traceId}/")) return { data: { items: [], entries: [] } };
    return page([]);
  });
});
afterEach(cleanup);

const show = (url: string) =>
  render(
    <MemoryRouter initialEntries={[url]}>
      <History />
    </MemoryRouter>,
  );

describe("History: a run that was a workflow's step", () => {
  it("names the workflow on its row, and not on a run of its own", async () => {
    show("/runs");
    const row = (await screen.findByText("load-customers")).closest("tr")!;
    expect(row.textContent).toContain("in nightly-load");
    expect(row.textContent).toContain("Workflow step of nightly-load");
    expect(screen.getByText("report").closest("tr")!.textContent).not.toContain("in ");
  });

  it("opens the workflow's run, on its own tab", async () => {
    show("/runs");
    fireEvent.click(await screen.findByText("load-customers"));
    const link = await screen.findByRole("link", { name: "nightly-load" });
    expect(link.getAttribute("href")).toBe(`/runs?tab=workflow-runs&trace=${STEP.workflowTraceId}&agency=ag-a`);
    fireEvent.click(link);
    // The tab, the one run asked for, opened, and said to be the only one shown.
    await waitFor(() => expect(last("/workflow-runs").trace).toBe(STEP.workflowTraceId));
    await waitFor(() => expect((GET.mock.calls as Call[]).some((x) => x[0] === "/workflow-runs/{traceId}")).toBe(true));
    expect(screen.getAllByTestId("reacted-to-chip").length).toBe(1);
    // The Executions tab stays mounted, and does not look for a job run of that id.
    expect(last("/runs").trace).toBeUndefined();
    // Back to Executions by its tab: every run again.
    fireEvent.click(screen.getByRole("button", { name: "Executions" }));
    await waitFor(() => expect(screen.queryByTestId("reacted-to-chip")).toBeNull());
    await waitFor(() => expect(last("/workflow-runs").trace).toBeUndefined());
  });

  it("says that a run a link names is not there, not that no workflow ever ran", async () => {
    GET.mockImplementation(async () => page([]));
    show(`/runs?tab=workflow-runs&trace=${STEP.workflowTraceId}`);
    expect(await screen.findByText(/The run this link names is not in this agency's history/)).toBeTruthy();
    expect(screen.queryByText("No workflow runs yet")).toBeNull();
    // A filter may be what hides it: then the filter is offered back.
    fireEvent.change(screen.getByLabelText(/^Result/), { target: { value: "Success" } });
    expect(await screen.findByRole("button", { name: "Clear filters" })).toBeTruthy();
    expect(screen.queryByText(/The run this link names/)).toBeNull();
  });
});
