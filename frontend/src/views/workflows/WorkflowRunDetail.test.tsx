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
    show({ status: "danger", statusReason: null, steps: [step({ status: "danger", detail: "its runner stopped answering, restarted or was removed while the job was running" })] });
    expect(await screen.findByText("its runner stopped answering, restarted or was removed while the job was running")).toBeTruthy();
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
