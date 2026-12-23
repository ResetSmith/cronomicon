// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.2 — a workflow that failed because a step could not start says so on its
// own page. It read Failed over a dimmed, struck-through step and no reason.

let RUN: Record<string, unknown> = {};

vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => (path === "/workflow-runs/{traceId}" ? { data: RUN } : { data: { notes: [], acknowledged: null } })),
      POST: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
  };
});

import { WorkflowRunDetail } from "./WorkflowRunDetail";

const show = (run: Record<string, unknown>) => {
  RUN = run;
  render(
    <MemoryRouter>
      <WorkflowRunDetail traceId="wr-1" />
    </MemoryRouter>,
  );
};
const step = (over: Record<string, unknown>) => ({ id: "r-1", stepIndex: 0, stepType: "job", stepName: "importer", jobType: "bash", ...over });

afterEach(cleanup);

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
    show({ status: "danger", statusReason: null, steps: [step({ status: "danger", detail: "its runner stopped answering, restarted or was removed while the job was running" })] });
    expect(await screen.findByText("its runner stopped answering, restarted or was removed while the job was running")).toBeTruthy();
    expect(screen.queryByText(/Why it failed/)).toBeNull();
  });
});
