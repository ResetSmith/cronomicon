// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.2 (item 25): the Jobs page's status tabs. The mocks are
// Jobs.BrowseSort.test.tsx's.

const JOBS = {
  items: [
    { id: "0198f0a0-0000-7000-8000-000000000001", name: "warned-job", type: "bash", scope: "Prod", source: "cronomicon", status: "warning", schedule: "manual", sourcePath: null },
    { id: "0198f0a0-0000-7000-8000-000000000002", name: "failed-job", type: "bash", scope: "Prod", source: "cronomicon", status: "danger", schedule: "manual", sourcePath: null },
    { id: "0198f0a0-0000-7000-8000-000000000003", name: "fine-job", type: "bash", scope: "Prod", source: "cronomicon", status: "success", schedule: "manual", sourcePath: null },
  ],
  totalItems: 3,
  totalPages: 1,
  page: 1,
  pageSize: 50,
};

const laterTick = () => new Promise((resolve) => setTimeout(resolve, 0));

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/jobs") {
          await laterTick();
          return { data: JOBS };
        }
        if (path === "/me") return { data: { email: "op@ex.com", roles: ["operator"] } };
        if (path === "/jobs/{jobId}") return { data: undefined };
        if (path === "/runs") return { data: { items: [] } };
        if (path === "/job-reference-bindings/{jobId}") return { data: { bindings: [] } };
        return { data: [] };
      }),
      POST: vi.fn(async () => ({ data: {} })),
      PUT: vi.fn(async () => ({ data: {} })),
      DELETE: vi.fn(async () => ({ data: {}, response: { ok: true, status: 200 } })),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => ({
      vault: false,
      apprise: false,
      compose: false,
      manageRoles: false,
      configureApp: false,
      manageEnvVars: false,
      triggerJobs: true,
      killJobs: true,
    })),
  };
});

import { Jobs } from "./Jobs";
import { AuthProvider } from "../auth";

// jsdom shares one localStorage per FILE — a stored `sort:jobs` from an earlier
// test would override the Name default and silently pass the wrong thing.
beforeEach(() => localStorage.clear());
afterEach(cleanup);

const nameColumn = (container: HTMLElement) =>
  Array.from(container.querySelectorAll("tbody tr"))
    .map((tr) => tr.querySelector("td")?.textContent?.trim())
    .filter((t): t is string => !!t && t.endsWith("-job"));

// 2.7.2 (item 25, UN-Q18) — a job whose last run warned has a Warn tab of its
// own: it is counted there, not under Failed, and the tab lists it alone.
describe("Jobs — the Warn tab (2.7.2)", () => {
  it("counts a warned job under Warn, not Failed, and lists it there", async () => {
    const { container } = render(
      <MemoryRouter>
        <AuthProvider>
          <Jobs />
        </AuthProvider>
      </MemoryRouter>,
    );
    const q = within(container);
    await waitFor(() => expect(q.getByText("warned-job")).toBeTruthy());
    const warn = q.getByRole("button", { name: /^Warn \(1\)/ });
    expect(q.getByRole("button", { name: /^Failed \(1\)/ })).toBeTruthy();
    fireEvent.click(warn);
    await waitFor(() => expect(nameColumn(container)).toEqual(["warned-job"]));
  });
});
