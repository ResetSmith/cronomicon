// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.5.9 FO-4, FO-9 through the whole view (the review of FO2, finding 7): the
// reason the dialog holds reaches POST /jobs/{jobId}/run's body through act(),
// and a refusal's top-level `freezes` come back into the dialog, which then
// sends no reason until one is given again.

const INST = { kind: "installation", setAt: "2026-12-01T00:00:00Z", reason: "year-end", overridable: true };
const JOB = { id: 7, name: "freeze-job", type: "bash", scope: "Prod", source: "cronomicon", status: "success", canRun: true, canKill: true, canPause: true };
const DETAIL = { ...JOB, freezes: [INST] };

const { POST } = vi.hoisted(() => ({ POST: vi.fn() }));
vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/jobs") {
          await new Promise((r) => setTimeout(r, 0));
          return { data: { items: [JOB], totalItems: 1, totalPages: 1, page: 1, pageSize: 50 } };
        }
        if (path === "/jobs/{jobId}") return { data: DETAIL };
        if (path === "/runs") return { data: { items: [] } };
        if (path === "/job-reference-bindings/{jobId}") return { data: { bindings: [] } };
        return { data: [] };
      }),
      POST,
      PUT: vi.fn(async () => ({ data: {} })),
      DELETE: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => ({ vault: false, apprise: false, compose: false, manageRoles: false, configureApp: false, manageEnvVars: false, publishSchedule: false })),
  };
});

import { Jobs } from "./Jobs";

beforeEach(() => POST.mockReset());
afterEach(cleanup);

type Body = { freezeOverride?: { reason: string } };
const runBodies = () =>
  POST.mock.calls.filter((c) => c[0] === "/jobs/{jobId}/run").map((c) => (c[1] as { body: Body }).body);

const openRunDialog = async () => {
  const { container } = render(
    <MemoryRouter>
      <Jobs />
    </MemoryRouter>,
  );
  const q = within(container);
  await waitFor(() => expect(q.getByText("freeze-job")).toBeTruthy());
  fireEvent.click(q.getByText("freeze-job").closest("tr")!);
  fireEvent.click(await q.findByRole("button", { name: "▶ Run" }));
  return await screen.findByTestId("freeze-note");
};

const override = (note: HTMLElement, reason: string) => {
  fireEvent.click(within(note).getByRole("button", { name: "Run during the freeze…" }));
  fireEvent.change(screen.getByLabelText("Why it must start during the freeze"), { target: { value: reason } });
  fireEvent.click(screen.getByRole("button", { name: "Run during the freeze" }));
};

const runAndConfirm = async () => {
  fireEvent.click(screen.getByRole("button", { name: "Run now" }));
  fireEvent.click(await screen.findByRole("button", { name: "Confirm & run" }));
};

describe("Jobs — running during a freeze, through the view (2.5.9)", () => {
  it("sends the reason, and after a refusal sends none until one is given again", async () => {
    POST.mockResolvedValueOnce({
      error: {
        code: "suppressed_by_calendar",
        message: "a freeze came into force as the run was started: start it again",
        overridable: true,
        freezes: [INST, { kind: "calendar", uid: "u1", name: "audit", agencyId: "ag", agency: "FIN", day: "2026-12-10", overridable: true }],
      },
    });
    const note = await openRunDialog();
    override(note, "incident 42");
    await runAndConfirm();
    await waitFor(() => expect(runBodies()).toHaveLength(1));
    expect(runBodies()[0].freezeOverride).toEqual({ reason: "incident 42" });
    // The refusal's freezes are shown, and the reason is dropped.
    await waitFor(() => expect(screen.getByTestId("freeze-note").textContent).toMatch(/the freeze calendar audit of FIN/));
    expect(screen.getByTestId("freeze-note").textContent).not.toMatch(/will start during the freeze/);
    POST.mockResolvedValueOnce({
      error: { code: "suppressed_by_calendar", message: "Suppressed", overridable: true, freezes: [INST] },
    });
    await runAndConfirm();
    await waitFor(() => expect(runBodies()).toHaveLength(2));
    expect(runBodies()[1].freezeOverride).toBeUndefined();
  });
});
