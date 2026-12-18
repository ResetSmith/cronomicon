// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.6.3 — everything a job hands its script is ONE list with one Add control
// (views/jobs/ScriptReceives.tsx), where it was five fields. What is pinned:
// one item of each kind, added through that control, is saved exactly where
// its kind always was (bindings, env, prompts, envPassthrough); what a job
// already holds is listed under the name the script reads; the script's own
// declarations are shown and cannot be removed here; and a kind a run type
// cannot take is offered disabled with the reason.

const SCOPES = [
  { id: "sc1", scope: "Prod", hosts: ["db-01", "web-01"], groups: [{ name: "web", hostCount: 1 }], agencies: ["FIN"] },
];

const FULL_JOB = {
  id: 7,
  uid: "uid-7",
  name: "full-job",
  source: "cronomicon",
  type: "ansible",
  scriptRef: "plays/site.yml",
  scope: "Prod",
  host: "",
  targetGroups: ["web"],
  sshUser: "deploy",
  sshCredential: "login_key",
  becomePasswordSecret: "BECOME",
  vaultPasswords: [{ id: "", secret: "VP_MAIN" }],
  env: { REGION: "eu-west-1", EMPTY: "" },
  prompts: [
    { name: "TICKET", label: "Change ticket", required: true, default: "", options: [] },
    { name: "MODE", label: "", required: false, default: "dry", options: ["dry", "live"] },
  ],
  promptEnforcement: "block",
  envPassthrough: ["SITE_LICENCE_KEY", "VAULT_ADDR"],
  description: "Everything set.",
  enabled: true,
  timeoutSeconds: 600,
  retries: 2,
  backoffSeconds: 30,
  continueOnError: true,
  concurrencyPolicy: "Queue",
  concurrencyKey: "site",
  tags: ["a", "b"],
  requestable: true,
  warnAfterSeconds: 300,
  mustFinishBy: "06:00",
  watch: [{ path: "/drop/*.csv", stableSeconds: 20 }],
  forbidCalendars: ["holidays"],
  allowCalendars: [],
  requires: ["collection:community.general"],
  schedules: [
    { name: "nightly", cron: "0 2 * * *", sourceRef: "nightly", env: {} },
    { name: "own", cron: "30 1 * * *", sourceRef: null, env: { MODE: "own" }, skipCalendars: ["holidays"], onlyCalendars: [] },
  ],
};

const BINDINGS = [
  { kind: "secret", name: "DB_PASSWORD", reference: "CRONOMICON_SECRET_DB_PASSWORD" },
  { kind: "secret", name: "TLS_CERT", as: "CERT", reference: "CRONOMICON_SECRET_TLS_CERT", delivery: "file" },
  { kind: "var", name: "REGION_URL", reference: "CRONOMICON_VAR_REGION_URL" },
  { kind: "key", name: "deploy_key", reference: "CRONOMICON_KEY_deploy_key" },
];

const writes: { method: string; path: string; body: unknown }[] = [];
let scriptRunType = "ansible";

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  const record = (method: string) =>
    vi.fn(async (path: string, opts?: { body?: unknown }) => {
      writes.push({ method, path, body: opts?.body });
      if (path === "/references/validate") return { data: { results: [] }, response: { ok: true, status: 200 } };
      return { data: { id: 99 }, response: { ok: true, status: 200 } };
    });
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/jobs/{jobId}") return { data: FULL_JOB };
        if (path === "/scopes") return { data: SCOPES };
        if (path === "/job-reference-bindings/{jobId}") return { data: { bindings: BINDINGS } };
        if (path === "/script-reference-bindings/{name}") {
          return { data: { bindings: [{ kind: "secret", name: "FROM_SCRIPT", reference: "CRONOMICON_SECRET_FROM_SCRIPT" }] } };
        }
        if (path === "/scripts/{name}") return { data: { name: "plays/site.yml", runType: scriptRunType, variables: [], prompts: [] } };
        if (path === "/env-secrets") return { data: [{ id: "1", key: "DB_PASSWORD" }, { id: "2", key: "TLS_CERT" }, { id: "3", key: "BECOME" }, { id: "4", key: "VP_MAIN" }] };
        if (path === "/env-vars") return { data: [{ id: "1", key: "REGION_URL" }] };
        if (path === "/ssh/credentials") return { data: [{ id: "1", label: "deploy_key" }, { id: "2", label: "login_key" }] };
        return { data: [] };
      }),
      POST: record("POST"),
      PUT: record("PUT"),
      DELETE: record("DELETE"),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => ({
      vault: false,
      apprise: false,
      compose: true,
      composeUnbound: true,
      manageRoles: false,
      configureApp: false,
      manageEnvVars: true,
    })),
  };
});

import { JobComposer } from "./JobComposer";

beforeEach(() => {
  writes.length = 0;
  scriptRunType = "ansible";
});
afterEach(cleanup);

const renderComposer = (url: string) => {
  const { container } = render(
    <MemoryRouter initialEntries={[url]}>
      <JobComposer />
    </MemoryRouter>,
  );
  return within(container);
};

// What was sent that changes something: the validator's POSTs are questions.
const sent = () => writes.filter((w) => w.path !== "/references/validate");

describe("JobComposer — what the script receives (2.6.3)", () => {
  const list = (q: ReturnType<typeof within>) => within(q.getByRole("group", { name: "What the script receives" }));
  const addKind = (q: ReturnType<typeof within>, kind: string) =>
    fireEvent.change(q.getByLabelText("Add something the script receives"), { target: { value: kind } });

  it("lists what a job holds, of every kind, under the name the script reads", async () => {
    const q = renderComposer("/compose?id=7");
    await waitFor(() => expect(q.getByDisplayValue("BECOME")).toBeTruthy());
    await waitFor(() => expect(q.getAllByText(/CRONOMICON_SECRET_DB_PASSWORD/).length).toBeGreaterThan(0));
    const l = list(q);

    expect(l.getByText("CRONOMICON_SECRET_DB_PASSWORD")).toBeTruthy();
    expect(l.getByText("CRONOMICON_VAR_REGION_URL")).toBeTruthy();
    expect(l.getByText("CRONOMICON_KEY_deploy_key")).toBeTruthy();
    expect(l.getAllByText("Stored secret").length).toBeGreaterThanOrEqual(2);
    expect(l.getByText("Stored variable")).toBeTruthy();
    expect(l.getByText("SSH key file")).toBeTruthy();
    // Fixed values and run inputs are rows of the same list.
    expect(l.getByDisplayValue("REGION")).toBeTruthy();
    expect(l.getByDisplayValue("eu-west-1")).toBeTruthy();
    expect(l.getAllByText("Fixed value")).toHaveLength(2);
    expect(l.getByDisplayValue("TICKET")).toBeTruthy();
    expect(l.getAllByText("Asked at run time")).toHaveLength(2);
    expect(l.getByText(/required · no default/)).toBeTruthy();
    expect(l.getByText(/optional · default dry · 2 options/)).toBeTruthy();
    // What the runner passes from its own environment, out of Advanced.
    expect(l.getByText("SITE_LICENCE_KEY")).toBeTruthy();
    expect(l.getAllByText(/From the runner.s environment/)).toHaveLength(2);
    // What the script itself declares: shown, and not removable here.
    expect(l.getByText("CRONOMICON_SECRET_FROM_SCRIPT")).toBeTruthy();
    expect(l.getByText(/from the script: change it on the Scripts page/)).toBeTruthy();
    expect(l.queryByRole("button", { name: "Remove reference FROM_SCRIPT" })).toBeNull();
    // The login key and the passwords are not in the list.
    expect(l.queryByText(/login_key/)).toBeNull();
    expect(l.queryByText(/BECOME|VP_MAIN/)).toBeNull();
  });

  it("lists an inline schedule's values read-only, and where to change them", async () => {
    const q = renderComposer("/compose?id=7");
    const list = within(await waitFor(() => q.getByRole("list", { name: "Handed by the job's schedules" })));
    expect(list.getByText("MODE")).toBeTruthy();
    expect(list.getAllByText("own").length).toBe(2); // the value, and the schedule it is named after
    expect(list.getByText("From a schedule")).toBeTruthy();
    expect(list.getByText(/on its runs only; change it under When it runs/)).toBeTruthy();
    // Read-only: no input, no remove.
    expect(list.queryByRole("textbox")).toBeNull();
    expect(list.queryByRole("button")).toBeNull();
  });

  it("a run input's details open on request, and a new one opens itself", async () => {
    const q = renderComposer("/compose?id=7");
    await waitFor(() => expect(q.getByDisplayValue("BECOME")).toBeTruthy());
    expect(q.queryByDisplayValue("Change ticket")).toBeNull();
    fireEvent.click(q.getByRole("button", { name: "Show the details of TICKET, asked at run time" }));
    expect(q.getByDisplayValue("Change ticket")).toBeTruthy();

    addKind(q, "prompt");
    expect(q.getByRole("button", { name: "Hide the details of (unnamed), asked at run time" })).toBeTruthy();
  });

  it("one of each kind, added through the one control, is saved where its kind always was", async () => {
    const q = renderComposer("/compose?script=plays%2Fsite.yml");
    await waitFor(() => expect(q.getAllByText("plays/site.yml").length).toBeGreaterThan(0));
    await waitFor(() => expect(q.getByText("How it logs in")).toBeTruthy());
    fireEvent.change(q.getByPlaceholderText("nightly-backup"), { target: { value: "one-of-each" } });
    fireEvent.click(q.getByRole("combobox", { name: "Scope" }));
    fireEvent.click(q.getByRole("option", { name: /^Prod/ }));

    addKind(q, "secret");
    fireEvent.change(q.getByLabelText("Reference name"), { target: { value: "DB_PASSWORD" } });
    fireEvent.click(q.getByRole("button", { name: "Add" }));
    addKind(q, "var");
    fireEvent.change(q.getByLabelText("Reference name"), { target: { value: "REGION_URL" } });
    fireEvent.click(q.getByRole("button", { name: "Add" }));
    addKind(q, "key");
    fireEvent.change(await q.findByLabelText("Assign an SSH key"), { target: { value: "deploy_key" } });
    addKind(q, "fixed");
    fireEvent.change(q.getByLabelText("Fixed value name"), { target: { value: "REGION" } });
    fireEvent.change(q.getByLabelText("Value of REGION"), { target: { value: "eu-west-1" } });
    addKind(q, "prompt");
    fireEvent.change(q.getByLabelText("Name, asked at run time"), { target: { value: "TICKET" } });
    fireEvent.click(q.getByRole("checkbox", { name: "required" }));
    addKind(q, "passthrough");
    fireEvent.change(q.getByLabelText("Name in the runner's environment"), { target: { value: "SITE_LICENCE_KEY, VAULT_ADDR" } });
    fireEvent.click(q.getByRole("button", { name: "Add" }));

    fireEvent.click(q.getByRole("button", { name: "Create job" }));
    await waitFor(() => expect(sent().some((w) => w.path === "/job-reference-bindings/{jobId}")).toBe(true));
    const job = sent().find((w) => w.method === "POST" && w.path === "/jobs")?.body as Record<string, unknown>;
    expect(job).toMatchObject({
      name: "one-of-each",
      env: { REGION: "eu-west-1" },
      prompts: [{ name: "TICKET", required: true }],
      envPassthrough: ["SITE_LICENCE_KEY", "VAULT_ADDR"],
    });
    const bindings = (sent().find((w) => w.path === "/job-reference-bindings/{jobId}")?.body as { bindings: { kind: string; name: string }[] }).bindings;
    expect(bindings.map((b) => `${b.kind}:${b.name}`).sort()).toEqual(["key:deploy_key", "secret:DB_PASSWORD", "var:REGION_URL"]);
  });

  it("a fixed value named twice says which is kept, and one that answers an input says so", async () => {
    const q = renderComposer("/compose?id=7");
    await waitFor(() => expect(q.getByDisplayValue("BECOME")).toBeTruthy());
    addKind(q, "fixed");
    const names = q.getAllByLabelText("Fixed value name");
    fireEvent.change(names[names.length - 1], { target: { value: "REGION" } });
    expect(q.getAllByText(/Named twice: the last one is the one kept/)).toHaveLength(2);

    fireEvent.change(names[names.length - 1], { target: { value: "TICKET" } });
    expect(q.getByText(/The fixed value of this name answers it when nobody does/)).toBeTruthy();
  });

  it("a shell job has no passthrough, said on the option, and no Ansible passwords", async () => {
    scriptRunType = "bash";
    const q = renderComposer("/compose?script=plays%2Fsite.yml");
    await waitFor(() => expect(q.getByText("How it logs in")).toBeTruthy());
    const opt = within(q.getByLabelText("Add something the script receives")).getByRole("option", { name: /^From the runner/ }) as HTMLOptionElement;
    expect(opt.disabled).toBe(true);
    expect(opt.textContent).toMatch(/Ansible and Terraform jobs only/);
    expect(q.queryByText(/Become password/)).toBeNull();
    expect(q.getByText(/Neither is handed to the script/)).toBeTruthy();
  });

  it("a terraform job has no login section at all", async () => {
    scriptRunType = "terraform";
    const q = renderComposer("/compose?script=plays%2Fsite.yml");
    await waitFor(() => expect(q.getByText("What the script receives")).toBeTruthy());
    await waitFor(() => expect(q.getByText(/needs the local toolchain/)).toBeTruthy());
    expect(q.queryByText("How it logs in")).toBeNull();
  });

  it("the six parts, in order", async () => {
    const q = renderComposer("/compose?script=plays%2Fsite.yml");
    await waitFor(() => expect(q.getByText("How it logs in")).toBeTruthy());
    expect(q.getAllByRole("heading", { level: 2 }).map((h) => h.textContent)).toEqual([
      "What runs",
      "Where it runs",
      "How it logs in",
      "What the script receives",
      "When it runs",
    ]);
    expect(q.getByText("Limits, retries and tags")).toBeTruthy();
    expect(q.getByText("Log in with key (optional)")).toBeTruthy();
  });
});
