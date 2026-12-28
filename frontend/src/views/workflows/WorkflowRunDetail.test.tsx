// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.2 — a workflow that failed because a step could not start says so on its
// own page. It read Failed over a dimmed, struck-through step and no reason.

let RUN: Record<string, unknown> = {};
let FAILS = false;

vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => (path === "/workflow-runs/{traceId}" ? (FAILS ? { error: { message: "no answer" } } : { data: RUN }) : { data: { notes: [], acknowledged: null } })),
      POST: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
  };
});

import { WorkflowRunDetail } from "./WorkflowRunDetail";

const show = (run: Record<string, unknown>, showOwner = true) => {
  RUN = run;
  render(
    <MemoryRouter>
      <WorkflowRunDetail traceId="wr-1" showOwner={showOwner} />
    </MemoryRouter>,
  );
};
const step = (over: Record<string, unknown>) => ({ id: "r-1", stepIndex: 0, stepType: "job", stepName: "importer", jobType: "bash", ...over });

afterEach(() => {
  FAILS = false;
  cleanup();
});

describe("WorkflowRunDetail", () => {
  it("says which step did not start and why, and says it on the step", async () => {
    show({
      status: "danger",
      statusReason: "importer did not start: a run for this job is already active",
      steps: [step({ status: "skipped", detail: "Skipped: a run for this job is already active" })],
    });
    const why = await screen.findByRole("note");
    expect(why.textContent).toBe("Why it failed: importer did not start: a run for this job is already active");
    const detail = screen.getByText("Skipped: a run for this job is already active");
    // Not inside the dimmed row: it is there to be read.
    for (let el: HTMLElement | null = detail; el; el = el.parentElement) expect(el.style.opacity || "1").toBe("1");
  });

  it("says nothing more of a step that ran and failed, and says why its run ended", async () => {
    show({ status: "danger", statusReason: null, steps: [step({ status: "danger", detail: "its runner stopped answering, restarted or was removed while the job was running", detailCode: "runner_lost" })] });
    expect((await screen.findByText("its runner stopped answering, restarted or was removed while the job was running")).title).toBe("runner_lost"); // 2.7.3: the code
    expect(screen.queryByText(/Why it failed/)).toBeNull();
  });

  it("leaves how it was started to the row: the answer does not say", async () => {
    show({ status: "success", triggeredBy: "alice@example.com", scheduleName: "default", steps: [step({ status: "success" })] });
    await screen.findByText("Steps");
    expect(screen.queryByText("Triggered By")).toBeNull();
    expect(screen.queryByText("alice@example.com")).toBeNull();
  });

  it("still says why it failed inside the workflow's own panel, which has no strip", async () => {
    show({ status: "danger", statusReason: "importer did not start", steps: [step({ status: "skipped" })] }, false);
    expect((await screen.findByText(/Why it failed/)).closest('[role="note"]')!.textContent).toMatch(/importer did not start/);
  });

  // 2.7.3: the step's last attempt is how it went; the first stays in the timeline.
  it("counts a retried step once, as it ended, and numbers its attempts", async () => {
    show({
      status: "success",
      steps: [step({ status: "danger", attempt: 1, attempts: 2 }), step({ id: "r-2", status: "success", attempt: 2, attempts: 2 }), step({ id: "r-3", stepName: "report", status: "success" })],
    });
    expect(await screen.findByText("attempt 1 of 2")).toBeTruthy();
    expect(screen.getByText("attempt 2 of 2")).toBeTruthy();
    expect(screen.getAllByText(/^attempt /)).toHaveLength(2);
    expect(screen.getByText("Steps").parentElement!.textContent).toBe("Steps2");
  });

  it("says who stopped the step it failed at, and marks that step", async () => {
    show({
      status: "danger",
      stoppedStep: { kind: "job", name: "importer", by: "svc:ci", started: false },
      steps: [step({ status: "danger", stoppedBy: "svc:ci" })],
    });
    expect((await screen.findByRole("note")).textContent).toBe("Why it failed: importer was stopped by Token ci before it started");
    expect(screen.getByText("Stopped by Token ci before it started")).toBeTruthy();
    expect(screen.getByTitle("Stopped by Token ci")).toBeTruthy();
  });

  it("says it of a step in a sub-workflow, and of a sub-workflow that was cancelled", async () => {
    show({ status: "danger", stoppedStep: { kind: "job", name: "importer", by: "ops@example.com", started: true, inWorkflow: "load" } });
    expect((await screen.findByRole("note")).textContent).toBe("Why it failed: importer, a step of load, was stopped by ops@example.com");
    cleanup();
    show({ status: "danger", stoppedStep: { kind: "workflow", name: "load", started: true } });
    expect((await screen.findByRole("note")).textContent).toBe("Why it failed: load was cancelled");
  });

  it.each([true, false])("names and links the workflow whose step it was (its own page: %s)", async (own) => {
    show({ status: "success", ownerAgency: "ag-1", parentWorkflowName: "nightly-load", parentTraceId: "wr-0", steps: [step({ status: "success" })] }, own);
    const link = await screen.findByRole("link", { name: "nightly-load" });
    expect(link.getAttribute("href")).toBe("/runs?tab=workflow-runs&trace=wr-0&agency=ag-1");
    expect(link.parentElement!.textContent).toContain("Workflow step of nightly-load");
  });

  it("counts a sub-workflow that was reached as a step, wherever it is", async () => {
    show({
      status: "danger",
      steps: [step({ status: "success" })],
      graph: [
        { type: "job", name: "importer", status: "success" },
        { type: "branch", pass: [{ type: "sequence", steps: [{ type: "workflow", workflow: "load", status: "danger" }] }], fail: [] },
        { type: "workflow", workflow: "never" },
      ],
    });
    expect((await screen.findByText("Steps")).parentElement!.textContent).toBe("Steps21 failed");
  });

  // A workflow of sub-workflows only has no job run: its graph was not drawn.
  it("draws the graph of a workflow that runs sub-workflows only", async () => {
    show({ status: "success", steps: [], graph: [{ type: "workflow", name: "s", workflow: "load", status: "success" }] });
    expect(await screen.findByText("Step graph")).toBeTruthy();
    expect(screen.getByText(/load/)).toBeTruthy();
    expect(screen.queryByText(/No step-level detail/)).toBeNull();
  });

  // The read when a run ends is a first load to useGet, which clears the data
  // when it fails: the panel, and a note being written in it, went with it.
  it("keeps the run and a note being written when the read at its end fails, and says so", async () => {
    RUN = { status: "running", steps: [step({ status: "running" })] };
    const at = (live: boolean) => (
      <MemoryRouter>
        <WorkflowRunDetail traceId="wr-1" live={live} />
      </MemoryRouter>
    );
    const { rerender } = render(at(true));
    fireEvent.click(await screen.findByRole("button", { name: "Add note" }));
    const box = (await screen.findByRole("textbox")) as HTMLTextAreaElement;
    fireEvent.change(box, { target: { value: "called the DBA" } });
    FAILS = true;
    rerender(at(false));
    expect((await screen.findByRole("alert")).textContent).toMatch(/Could not read this run again: no answer/);
    expect((screen.getByRole("textbox") as HTMLTextAreaElement).value).toBe("called the DBA");
    expect(screen.getAllByText("importer").length).toBeGreaterThan(0);
  });
});
