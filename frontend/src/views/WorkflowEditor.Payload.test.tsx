// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.0 (deferred item 7) — the Workflow Editor's writes, pinned against the
// editor as it was before its parts were regrouped: every request either
// editor sends, in order, byte for byte. The form's save has no `layout`
// (the stored one is kept); the graph editor's always has one, `{}` included.
// Reactions are written only when changed, and a change made in the form
// survives a switch to the graph editor. The repair is sent again with its
// reason. In the graph editor every field marks the workflow unsaved. A
// create clears what it clears today and nothing more.

const FLAT = {
  id: 3,
  uid: "wf-uid-3",
  name: "nightly",
  description: "the nightly chain",
  source: "cronomicon",
  ownerAgency: "ag-ops",
  disabled: false,
  layout: { "step-1": { x: 10, y: 20 } },
  steps: [
    {
      type: "job",
      name: "job-a",
      jobUid: "u-a",
      label: "first",
      retries: 2,
      backoffSeconds: 30,
      continueOnError: true,
    },
    { type: "job", name: "job-b", inputs: { BUILD_ID: { fromStep: "job-a", fromOutput: "id" } } },
    { type: "parallel", label: "fan", jobs: [{ name: "job-a" }, { name: "job-b", jobUid: "u-b" }] },
    {
      type: "branch",
      label: "gate",
      condition: { type: "output_match", jobRef: "job-a", field: "status", operator: "==", value: "ok" },
      pass: { steps: [{ name: "job-b" }] },
      fail: { steps: [{ name: "job-a" }] },
    },
  ],
  schedules: [
    { name: "nightly-2am", sourceRef: "nightly-2am", cron: "0 2 * * *" },
    { name: "inline-1", cron: "0 4 * * 1", env: { MODE: "full" }, startAt: null, endAt: null, interval: null, skipCalendars: ["holidays"], onlyCalendars: [] },
  ],
  forbidCalendars: ["holidays"],
  allowCalendars: ["weekdays"],
};
const NESTED = {
  ...FLAT,
  id: 4,
  uid: "wf-uid-4",
  name: "nested",
  layout: undefined as unknown,
  steps: [
    {
      type: "branch",
      condition: { type: "job_status", jobRef: "job-a" },
      pass: { steps: [{ type: "parallel", jobs: [{ name: "job-a" }, { name: "job-b" }] }] },
      fail: { steps: [] },
    },
  ],
  schedules: [],
};
const REACTION = {
  name: "after-build",
  onKind: "job",
  onName: "job-a",
  onSource: "cronomicon",
  onOutcome: "success",
  delaySeconds: 0,
  minIntervalSeconds: 0,
  includeWorkflowChildren: false,
  enabled: true,
};

type Call = { method: string; path: string; params?: unknown; body?: unknown };
const calls: Call[] = [];
let failNextPut: unknown = null;

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string, opts?: { params?: { path?: { workflowId?: number; ownerName?: string } } }) => {
        if (path === "/workflows/{workflowId}") return { data: opts?.params?.path?.workflowId === 4 ? NESTED : FLAT };
        if (path === "/jobs") return { data: [{ name: "job-a", source: "cronomicon", uid: "u-a" }, { name: "job-b", source: "cronomicon", uid: "u-b" }] };
        if (path === "/schedule-defs") return { data: [{ name: "nightly-2am", source: "cronomicon", cron: "0 2 * * *" }, { name: "hourly", source: "cronomicon", cron: "0 * * * *" }] };
        if (path === "/calendars")
          return { data: { items: [{ name: "holidays", ownerAgency: "ag-ops" }, { name: "weekdays", ownerAgency: "ag-ops" }] } };
        if (path === "/reactions/{ownerKind}/{ownerName}") return { data: opts?.params?.path?.ownerName === "nightly" ? [REACTION] : [] };
        return { data: [] };
      }),
      POST: vi.fn(async (path: string, opts: { body?: unknown; params?: unknown }) => {
        calls.push({ method: "POST", path, body: opts?.body });
        if (path === "/workflows/validate") return { data: { ok: true, errors: [] } };
        return { data: { id: 9 }, response: { ok: true, status: 200 } };
      }),
      PUT: vi.fn(async (path: string, opts: { body?: unknown; params?: { path?: unknown } }) => {
        calls.push({ method: "PUT", path, params: opts?.params?.path, body: opts?.body });
        if (failNextPut && path === "/workflows/{workflowId}") {
          const error = failNextPut;
          failNextPut = null;
          return { data: undefined, error, response: { ok: false, status: 409 } };
        }
        return { data: {}, response: { ok: true, status: 200 } };
      }),
      DELETE: vi.fn(async () => ({ data: {}, response: { ok: true, status: 200 } })),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => ({ compose: true, composeUnbound: true })),
  };
});

import { WorkflowEditor } from "./WorkflowEditor";

globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
} as unknown as typeof ResizeObserver;

beforeEach(() => {
  calls.length = 0;
  failNextPut = null;
});
afterEach(cleanup);

const renderAt = (url: string) =>
  render(
    <MemoryRouter initialEntries={[url]}>
      <WorkflowEditor />
    </MemoryRouter>,
  );
const SLOW = { timeout: 10000 };
const workflowWrites = () => calls.filter((c) => c.path === "/workflows/{workflowId}" || c.path === "/workflows");

describe("WorkflowEditor's writes (pinned before the 2.7.0 regrouping)", () => {
  it("form: an untouched edit sends validate then the save, with no layout and no reactions write", async () => {
    renderAt("/workflow-editor?id=3");
    await screen.findByText("Calendars (optional)", {}, SLOW);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(workflowWrites().length).toBe(1), SLOW);
    await new Promise((r) => setTimeout(r, 50));
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual(["POST /workflows/validate", "PUT /workflows/{workflowId}"]);
    expect(calls[0].body).toEqual(calls[1].body);
    expect(calls[1].body).not.toHaveProperty("layout");
    expect(calls[1].params).toEqual({ workflowId: 3 });
    expect(calls[1].body).toMatchSnapshot();
  }, 60000);

  it("form: a changed reaction is written after the save", async () => {
    renderAt("/workflow-editor?id=3");
    await screen.findByText("Calendars (optional)", {}, SLOW);
    const box = await screen.findByLabelText("enabled", { exact: true }, SLOW);
    fireEvent.click(box);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls.some((c) => c.path === "/reactions/{ownerKind}/{ownerName}")).toBe(true), SLOW);
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual([
      "POST /workflows/validate",
      "PUT /workflows/{workflowId}",
      "PUT /reactions/{ownerKind}/{ownerName}",
    ]);
    expect(calls[2].params).toEqual({ ownerKind: "workflow", ownerName: "nightly" });
    expect(calls[2].body).toMatchSnapshot();
  }, 60000);

  it("form then graph editor: a reaction changed in the form is still written by the graph editor's save", async () => {
    renderAt("/workflow-editor?id=3");
    await screen.findByText("Calendars (optional)", {}, SLOW);
    fireEvent.click(await screen.findByLabelText("enabled", { exact: true }, SLOW));
    fireEvent.click(screen.getByRole("button", { name: /Graph editor \(Advanced\)/ }));
    await screen.findByRole("button", { name: "Simple editor" }, SLOW);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls.some((c) => c.path === "/reactions/{ownerKind}/{ownerName}")).toBe(true), SLOW);
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual([
      "POST /workflows/validate",
      "PUT /workflows/{workflowId}",
      "PUT /reactions/{ownerKind}/{ownerName}",
    ]);
    // The graph editor sends the stored layout, and the same steps.
    expect(calls[1].body).toHaveProperty("layout", { "step-1": { x: 10, y: 20 } });
    expect(calls[1].body).toMatchSnapshot();
  }, 60000);

  it("graph editor: a nested workflow's save sends layout, {} when none is stored", async () => {
    renderAt("/workflow-editor?id=4");
    await screen.findByRole("button", { name: "Simple editor" }, SLOW);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(workflowWrites().length).toBe(1), SLOW);
    await new Promise((r) => setTimeout(r, 50));
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual(["POST /workflows/validate", "PUT /workflows/{workflowId}"]);
    expect(calls[0].body).toEqual(calls[1].body);
    expect(calls[1].body).toHaveProperty("layout", {});
    expect(calls[1].params).toEqual({ workflowId: 4 });
    expect(calls[1].body).toMatchSnapshot();
  }, 60000);

  it("graph editor: every field marks the workflow unsaved", async () => {
    const steps: [string, () => void][] = [
      ["description", () => fireEvent.change(screen.getByPlaceholderText("(optional)"), { target: { value: "changed" } })],
      ["enabled", () => fireEvent.click(screen.getByLabelText(/^Enabled/))],
      ["a schedule", () => fireEvent.click(screen.getByLabelText(/^hourly/))],
      [
        "a calendar",
        () => {
          const allow = screen.getByText(/^Allow — only on days in$/).parentElement as HTMLElement;
          fireEvent.click(allow.querySelector("button") as HTMLElement);
        },
      ],
    ];
    for (const [what, act] of steps) {
      cleanup();
      renderAt("/workflow-editor?id=4");
      await screen.findByRole("button", { name: "Simple editor" }, SLOW);
      await screen.findByText("Calendars (optional)", {}, SLOW);
      expect(screen.queryByText(/unsaved changes/), what).toBeNull();
      act();
      expect(screen.queryByText(/unsaved changes/), what).toBeTruthy();
    }
  }, 60000);

  it("form: a repair is sent again with its reason", async () => {
    failNextPut = { code: "repair_required", message: "its jobs are another agency's" };
    renderAt("/workflow-editor?id=3");
    await screen.findByText("Calendars (optional)", {}, SLOW);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    const reason = await screen.findByLabelText("Reason", {}, SLOW);
    fireEvent.change(reason, { target: { value: "moved on purpose" } });
    // The dialog's own Save: the reason field's nearest container that holds it.
    let box: HTMLElement | null = reason.parentElement;
    while (box && !within(box).queryByRole("button", { name: "Save" })) box = box.parentElement;
    fireEvent.click(within(box as HTMLElement).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(workflowWrites().length).toBe(2), SLOW);
    const [first, second] = workflowWrites();
    expect(second.body).toEqual({ ...(first.body as object), repair: true, reason: "moved on purpose" });
  }, 60000);

  it("form: a create clears the name, description, steps and schedules, and keeps the rest", async () => {
    renderAt("/workflow-editor");
    await screen.findByText("Calendars (optional)", {}, SLOW);
    fireEvent.change(screen.getByPlaceholderText("release-pipeline"), { target: { value: "fresh" } });
    fireEvent.click(screen.getByRole("button", { name: "Add a job step" }));
    const select = (await screen.findByDisplayValue("— pick a job —")) as HTMLSelectElement;
    fireEvent.change(select, { target: { value: "u-a" } });
    fireEvent.click(screen.getByLabelText(/^hourly/));
    fireEvent.click(screen.getByLabelText(/^Enabled/)); // off
    fireEvent.click(screen.getByRole("button", { name: "Create workflow" }));
    await waitFor(() => expect(workflowWrites().length).toBe(1), SLOW);
    expect(workflowWrites()[0].path).toBe("/workflows");
    expect(workflowWrites()[0].body).toMatchSnapshot();
    await screen.findByText(/created \(built in the app\)/, {}, SLOW);
    expect((screen.getByPlaceholderText("release-pipeline") as HTMLInputElement).value).toBe("");
    expect((screen.getByLabelText(/^hourly/) as HTMLInputElement).checked).toBe(false);
    // Kept as today: enabled stays as it was set.
    expect((screen.getByLabelText(/^Enabled/) as HTMLInputElement).checked).toBe(false);
  }, 60000);
});
