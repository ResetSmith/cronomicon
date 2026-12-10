// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.5.6 VP-1, VP-2 — the composer names a job's Ansible Vault password(s). What
// is worth pinning: an edit resends the names it loaded (the PUT replaces, so a
// list left out is a cleared one), the field states that nothing uses them
// before 2.5.7, and a job of another run type sends none and shows no field.

let scriptRunType = "ansible";
let loadedJob: Record<string, unknown> = {};
const puts: { path: string; body?: Record<string, unknown> }[] = [];

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/jobs/{jobId}") return { data: loadedJob };
        if (path === "/job-reference-bindings/{jobId}") return { data: { bindings: [] } };
        if (path === "/scripts/{name}") {
          return { data: { name: "site.yml", runType: scriptRunType, variables: [], prompts: [] } };
        }
        if (path === "/env-secrets") return { data: [{ key: "VAULT_DEV" }, { key: "VAULT_PROD" }] };
        return { data: [] };
      }),
      POST: vi.fn(async () => ({ data: { id: 99 }, response: { ok: true, status: 200 } })),
      PUT: vi.fn(async (path: string, opts?: { body?: Record<string, unknown> }) => {
        puts.push({ path, body: opts?.body });
        return { data: {}, response: { ok: true, status: 200 } };
      }),
      DELETE: vi.fn(async () => ({ data: {}, response: { ok: true, status: 200 } })),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => ({
      vault: false,
      apprise: false,
      compose: true,
      composeUnbound: true,
      manageRoles: false,
      configureApp: false,
      manageEnvVars: true,
      publishSchedule: false,
    })),
  };
});

import { JobComposer } from "./JobComposer";

const job = (extra: Record<string, unknown>) => ({
  id: 7,
  name: "deploy",
  source: "cronomicon",
  scriptRef: "site.yml",
  scope: "Prod",
  env: {},
  prompts: [],
  schedules: [],
  enabled: true,
  ...extra,
});

beforeEach(() => {
  scriptRunType = "ansible";
  puts.length = 0;
});
afterEach(cleanup);

const renderEdit = () => {
  const { container } = render(
    <MemoryRouter initialEntries={["/compose?id=7"]}>
      <JobComposer />
    </MemoryRouter>,
  );
  return within(container);
};

const jobPut = () => puts.filter((p) => p.path === "/jobs/{jobId}");

describe("JobComposer — the Ansible Vault password (VP)", () => {
  it("shows the names it loaded with VP-2's sentence, and resends them unchanged", async () => {
    loadedJob = job({
      vaultPasswords: [
        { id: "dev", secret: "VAULT_DEV" },
        { id: "prod", secret: "VAULT_PROD" },
      ],
    });
    const q = renderEdit();
    await waitFor(() => expect((q.getByLabelText("Vault id 2") as HTMLInputElement).value).toBe("prod"));
    expect(q.getByText("Given to the run for that run only; a run whose password cannot be read does not start. The runner's own password file is not used.")).toBeTruthy();

    fireEvent.click(q.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(jobPut()).toHaveLength(1));
    expect(jobPut()[0].body?.vaultPasswords).toEqual([
      { id: "dev", secret: "VAULT_DEV" },
      { id: "prod", secret: "VAULT_PROD" },
    ]);
  });

  it("sends the one-entry form as a list of one with no id, and none as an empty list", async () => {
    loadedJob = job({ vaultPasswords: [] });
    const q = renderEdit();
    const sel = await waitFor(() => q.getByLabelText("Ansible Vault password") as HTMLSelectElement);
    // The secrets have loaded once the select offers them (the become password
    // offers the same names, so ask this select, not the page).
    await waitFor(() => expect(Array.from(sel.options).map((o) => o.value)).toContain("VAULT_PROD"));
    fireEvent.change(sel, { target: { value: "VAULT_PROD" } });
    fireEvent.click(q.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(jobPut()).toHaveLength(1));
    expect(jobPut()[0].body?.vaultPasswords).toEqual([{ id: "", secret: "VAULT_PROD" }]);

    fireEvent.change(sel, { target: { value: "" } });
    fireEvent.click(q.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(jobPut()).toHaveLength(2));
    expect(jobPut()[1].body?.vaultPasswords).toEqual([]);
  });

  // The form has no control for `requires`, and until 2.5.6 it did not send
  // it, so the full-replace PUT cleared it: a job that needed `vault` was
  // handed to runners without it on the first save.
  it("resends the job's requires, which the form does not show", async () => {
    loadedJob = job({ requires: ["vault", "collection:community.general"], vaultPasswords: [] });
    const q = renderEdit();
    await waitFor(() => expect(q.getByLabelText("Ansible Vault password")).toBeTruthy());
    fireEvent.click(q.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(jobPut()).toHaveLength(1));
    expect(jobPut()[0].body?.requires).toEqual(["vault", "collection:community.general"]);
  });

  it("shows no field on a job of another run type, and sends no password", async () => {
    scriptRunType = "bash";
    loadedJob = job({ vaultPasswords: [] });
    const q = renderEdit();
    await waitFor(() => expect(q.getByRole("button", { name: "Save" })).toBeTruthy());
    // The script's run type has been read once the "Runs on" line shows.
    await waitFor(() => expect(q.getByText("Runs on")).toBeTruthy());
    expect(q.queryByText(/Ansible Vault password/)).toBeNull();
    fireEvent.click(q.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(jobPut()).toHaveLength(1));
    expect(jobPut()[0].body?.vaultPasswords).toEqual([]);
  });
});
