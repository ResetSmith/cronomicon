// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.0 (deferred item 7) — the Workflow Editor in the composer's parts. A
// new workflow opens every part; an edit keeps the choices made in this
// browser, and the graph editor's parts start folded so the canvas has the
// screen. A folded part shows its warnings. A failed reactions write is said
// beside the save's own message in BOTH editors and opens every part (the
// graph editor had no reactions editor and said nothing).

const FLAT = { id: 3, uid: "u3", name: "nightly", source: "cronomicon", ownerAgency: "ag-ops", steps: [{ name: "job-a" }], schedules: [] };
const NESTED = {
  ...FLAT,
  id: 4,
  name: "nested",
  steps: [{ type: "branch", condition: { type: "job_status", jobRef: "job-a" }, pass: { steps: [{ type: "parallel", jobs: [{ name: "job-a" }, { name: "job-b" }] }] }, fail: { steps: [] } }],
};
let reactionsPutFails = false;

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string, opts?: { params?: { path?: { workflowId?: number } } }) => {
        if (path === "/workflows/{workflowId}") return { data: opts?.params?.path?.workflowId === 4 ? NESTED : FLAT };
        if (path === "/jobs") return { data: [{ name: "job-a", source: "cronomicon", uid: "u-a" }, { name: "job-b", source: "cronomicon", uid: "u-b" }] };
        if (path === "/reactions/{ownerKind}/{ownerName}")
          return { data: [{ name: "r1", onKind: "job", onName: "job-a", onSource: "cronomicon", onOutcome: "success", delaySeconds: 0, minIntervalSeconds: 0, includeWorkflowChildren: false, enabled: true }] };
        return { data: [] };
      }),
      POST: vi.fn(async (path: string) => {
        if (path === "/workflows/validate") return { data: { ok: true, errors: [] } };
        return { data: { id: 9 }, response: { ok: true, status: 200 } };
      }),
      PUT: vi.fn(async (path: string) => {
        if (path === "/reactions/{ownerKind}/{ownerName}" && reactionsPutFails) return { data: undefined, error: { message: "the store said no" } };
        return { data: {}, response: { ok: true, status: 200 } };
      }),
      DELETE: vi.fn(async () => ({ data: {}, response: { ok: true, status: 200 } })),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => ({ compose: true, composeUnbound: true })),
  };
});

import { WorkflowEditor } from "./WorkflowEditor";
import { resetSectionChoicesForTests } from "../components/sectionChoices";

globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
} as unknown as typeof ResizeObserver;

beforeEach(() => {
  reactionsPutFails = false;
  localStorage.clear();
  resetSectionChoicesForTests();
});
afterEach(cleanup);

const SLOW = { timeout: 10000 };
const renderAt = (url: string) =>
  render(
    <MemoryRouter initialEntries={[url]}>
      <WorkflowEditor />
    </MemoryRouter>,
  );
const part = (title: string) => screen.getAllByRole("region", { name: title }).at(-1) as HTMLElement;
const headOf = (title: string) => within(part(title)).getByRole("button", { name: title });

describe("WorkflowEditor's parts (2.7.0)", () => {
  it("opens every part of a new workflow, and the form has one preview", async () => {
    renderAt("/workflow-editor");
    for (const t of ["What runs", "Steps", "When it runs"]) {
      expect((await screen.findByRole("button", { name: t }, SLOW)).getAttribute("aria-expanded")).toBe("true");
    }
    expect(screen.queryByText("Preview")).toBeNull();
  }, 60000);

  it("starts the graph editor's parts folded on an edit, with what they hold, and gives it a reactions editor", async () => {
    renderAt("/workflow-editor?id=4");
    await screen.findByRole("button", { name: "Simple editor" }, SLOW);
    expect(headOf("What runs").getAttribute("aria-expanded")).toBe("false");
    expect(headOf("When it runs").getAttribute("aria-expanded")).toBe("false");
    expect(within(part("What runs")).getByText("nested")).toBeTruthy();
    await waitFor(() => expect(within(part("When it runs")).getByText("1 reaction")).toBeTruthy(), SLOW);
    expect(within(part("When it runs")).getByText(/Reactions \(run this workflow/)).toBeTruthy();
  }, 60000);

  it("says a failed reactions write beside the save in the graph editor, and opens its parts", async () => {
    reactionsPutFails = true;
    renderAt("/workflow-editor?id=4");
    await screen.findByRole("button", { name: "Simple editor" }, SLOW);
    const box = await screen.findByLabelText("enabled", { exact: true }, SLOW);
    fireEvent.click(box);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText(/its reactions were not: the store said no/, {}, SLOW)).toBeTruthy();
    expect(headOf("When it runs").getAttribute("aria-expanded")).toBe("true");
    expect(headOf("What runs").getAttribute("aria-expanded")).toBe("true");
  }, 60000);

  it("marks a folded part with a reactions failure, and keeps an edit's choice", async () => {
    reactionsPutFails = true;
    renderAt("/workflow-editor?id=3");
    await screen.findByText("Calendars (optional)", {}, SLOW);
    fireEvent.click(headOf("Steps"));
    expect(headOf("Steps").getAttribute("aria-expanded")).toBe("false");
    cleanup();
    renderAt("/workflow-editor?id=3");
    await screen.findByText("Calendars (optional)", {}, SLOW);
    expect(headOf("Steps").getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(headOf("When it runs")); // fold it
    fireEvent.click(await screen.findByLabelText("enabled", { exact: true }, SLOW));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    // The failure opens every part for the visit and is said beside the save.
    expect(await screen.findByText(/its reactions were not: the store said no/, {}, SLOW)).toBeTruthy();
    expect(headOf("When it runs").getAttribute("aria-expanded")).toBe("true");
    // Folded again by hand, it carries the mark.
    fireEvent.click(headOf("When it runs"));
    expect(within(part("When it runs")).getByText(/reactions not saved/)).toBeTruthy();
  }, 60000);
});
