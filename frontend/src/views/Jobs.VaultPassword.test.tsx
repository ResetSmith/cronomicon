// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.5.6 VP-1, VP-2 — the job panel's "Ansible Vault password" row. What is
// worth pinning: a job that names passwords shows them (with the vault id when
// there is one) and VP-2's sentence; an Ansible job that requires `vault` and
// names none is told so; any other job has no row at all (not even in the
// "Not recorded" tail).

const DETAIL: Record<number, Record<string, unknown>> = {
  1: {
    id: 1, name: "named-job", type: "ansible", scope: "Prod", source: "git", status: "success", requires: ["vault"],
    vaultPasswords: [{ id: "", secret: "VAULT_PROD" }],
  },
  2: {
    id: 2, name: "ids-job", type: "ansible", scope: "Prod", source: "git", status: "success", requires: [],
    vaultPasswords: [{ id: "dev", secret: "VAULT_DEV" }, { id: "prod", secret: "VAULT_PROD" }],
  },
  3: { id: 3, name: "unnamed-job", type: "ansible", scope: "Prod", source: "git", status: "success", requires: ["vault"], vaultPasswords: [] },
  4: { id: 4, name: "plain-job", type: "bash", scope: "Prod", source: "git", status: "success", requires: [], vaultPasswords: [] },
};

const JOBS = {
  items: Object.values(DETAIL).map(({ id, name, type, scope, source, status }) => ({ id, name, type, scope, source, status })),
  totalItems: 4,
  totalPages: 1,
  page: 1,
  pageSize: 50,
};

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string, opts?: { params?: { path?: { jobId?: number } } }) => {
        if (path === "/jobs") {
          await new Promise((r) => setTimeout(r, 0));
          return { data: JOBS };
        }
        if (path === "/jobs/{jobId}") return { data: DETAIL[opts?.params?.path?.jobId ?? 0] };
        if (path === "/runs") return { data: { items: [] } };
        if (path === "/job-reference-bindings/{jobId}") return { data: { bindings: [] } };
        return { data: [] };
      }),
      POST: vi.fn(async () => ({ data: {} })),
      PUT: vi.fn(async () => ({ data: {} })),
      DELETE: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => ({
      vault: false,
      apprise: false,
      compose: false,
      manageRoles: false,
      configureApp: false,
      manageEnvVars: false,
      publishSchedule: false,
    })),
  };
});

import { Jobs } from "./Jobs";

afterEach(cleanup);

const openJob = async (name: string) => {
  const { container } = render(
    <MemoryRouter>
      <Jobs />
    </MemoryRouter>,
  );
  const q = within(container);
  fireEvent.change(q.getByPlaceholderText("Search jobs…"), { target: { value: "job" } });
  await waitFor(() => expect(q.getByText(name)).toBeTruthy());
  fireEvent.click(q.getByText(name).closest("tr")!);
  await waitFor(() => expect(q.getByText("Run on")).toBeTruthy());
  return q;
};

const DELIVERED = "Given to the run for that run only; a run whose password cannot be read does not start. The runner's own password file is not used.";

describe("Jobs — the panel's Ansible Vault password row (VP)", () => {
  it("shows the one-entry form's secret and VP-2's sentence", async () => {
    const q = await openJob("named-job");
    await waitFor(() => expect(q.getByText("Ansible Vault password")).toBeTruthy());
    expect(q.getByText("VAULT_PROD")).toBeTruthy();
    expect(q.getByText(DELIVERED)).toBeTruthy();
  });

  it("names each password's vault id", async () => {
    const q = await openJob("ids-job");
    await waitFor(() => expect(q.getByText("dev: VAULT_DEV")).toBeTruthy());
    expect(q.getByText("prod: VAULT_PROD")).toBeTruthy();
  });

  it("tells an Ansible job that uses Vault and names none what 2.5.7 will do", async () => {
    const q = await openJob("unnamed-job");
    await waitFor(() => expect(q.getByText("Ansible Vault password")).toBeTruthy());
    expect(q.getByText(/None named\. This job uses Ansible Vault/)).toBeTruthy();
  });

  it("has no row, and no 'not recorded' mention, for a job with no use for one", async () => {
    const q = await openJob("plain-job");
    // The list row and the detail agree here (a bash job), so whichever the
    // panel is drawn from, the tail is the place a wrong row would show up.
    await waitFor(() => expect(q.getByText(/Not recorded:/)).toBeTruthy());
    expect(q.queryByText(/Ansible Vault password/)).toBeNull();
  });
});
