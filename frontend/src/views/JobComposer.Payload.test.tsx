// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.0 — the composer's sections were regrouped and everything a script
// receives became one list. That is a different drawing of the same form: what
// a save SENDS must not move. This file was written against the form as it was
// before the regrouping and its snapshot is the proof: a fully populated job
// opened and saved untouched sends exactly what it did, to the same routes, in
// the same order.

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
// When set, the server refuses the job's save (a 422 on a field).
let refusePut = false;
// When set, the reactions' save fails after the job saved.
let refuseReactions = false;
// When set, the validator says DB_PASSWORD will not resolve in the scope.
let dbPasswordMissing = false;

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  const record = (method: string) =>
    vi.fn(async (path: string, opts?: { body?: unknown }) => {
      writes.push({ method, path, body: opts?.body });
      if (path === "/references/validate")
        return {
          data: { results: dbPasswordMissing ? [{ kind: "secret", name: "DB_PASSWORD", ok: false, reason: "not found in Prod" }] : [] },
          response: { ok: true, status: 200 },
        };
      if (refuseReactions && method === "PUT" && path === "/reactions/{ownerKind}/{ownerName}")
        return { error: { code: "validation_failed", message: "every reaction needs a name" }, response: { ok: false, status: 422 } };
      if (refusePut && method === "PUT" && path === "/jobs/{jobId}")
        return { error: { code: "validation_failed", message: "timeoutSeconds is out of range" }, response: { ok: false, status: 422 } };
      return { data: { id: 99 }, response: { ok: true, status: 200 } };
    });
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/jobs/{jobId}") return { data: FULL_JOB };
        if (path === "/scopes") return { data: SCOPES };
        if (path === "/job-reference-bindings/{jobId}") return { data: { bindings: BINDINGS } };
        if (path === "/script-reference-bindings/{name}") return { data: { bindings: [] } };
        if (path === "/scripts/{name}") return { data: { name: "plays/site.yml", runType: "ansible", variables: [], prompts: [] } };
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
import { resetSectionChoicesForTests, sectionChoice } from "../components/sectionChoices";

beforeEach(() => {
  writes.length = 0;
  refusePut = false;
  refuseReactions = false;
  dbPasswordMissing = false;
  localStorage.clear();
  resetSectionChoicesForTests();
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

describe("JobComposer — what a save sends does not move (2.7.0)", () => {
  it("a fully populated job, opened and saved untouched", async () => {
    const q = renderComposer("/compose?id=7");
    // Loaded: the job's own values are in the form.
    await waitFor(() => expect(q.getByDisplayValue("Everything set.")).toBeTruthy());
    await waitFor(() => expect(q.getAllByText(/CRONOMICON_SECRET_DB_PASSWORD/).length).toBeGreaterThan(0));
    // And its script is known to be Ansible: the become password, the Vault
    // password and the runner passthrough are sent only for one.
    await waitFor(() => expect(q.getByDisplayValue("BECOME")).toBeTruthy());
    fireEvent.click(q.getByRole("button", { name: "Save" }));

    await waitFor(() => expect(sent().some((w) => w.method === "PUT" && w.path === "/jobs/{jobId}")).toBe(true));
    // Nothing was changed, so the bindings are not written again: saving a job
    // needs the permission to manage variables only when they were edited.
    await new Promise((r) => setTimeout(r, 200));
    expect(sent().map((w) => `${w.method} ${w.path}`)).toEqual(["PUT /jobs/{jobId}"]);
    expect(sent()).toMatchSnapshot();
  });
});

// 2.7.0 — the composer's parts fold. Folding is a drawing too: a part folded
// still sends what it holds, a new job opens everything and ignores (and does
// not write) the stored choices, and a failed save opens every part.
describe("JobComposer — folding parts (2.7.0)", () => {
  const partOpen = (q: ReturnType<typeof within>, title: string) =>
    q.getByRole("button", { name: title }).getAttribute("aria-expanded") === "true";

  it("an edit folded everywhere still sends exactly what it did", async () => {
    localStorage.setItem(
      "am_sections",
      JSON.stringify({ "compose.what": false, "compose.where": false, "compose.login": false, "compose.receives": false, "compose.when": false }),
    );
    const q = renderComposer("/compose?id=7");
    await waitFor(() => expect(q.getByDisplayValue("Everything set.")).toBeTruthy());
    await waitFor(() => expect(q.getByDisplayValue("BECOME")).toBeTruthy());
    expect(partOpen(q, "Where it runs")).toBe(false);
    // Folded, the part says what it holds.
    expect(q.getByText("Prod · groups web")).toBeTruthy();
    fireEvent.click(q.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent().some((w) => w.method === "PUT" && w.path === "/jobs/{jobId}")).toBe(true));
    await new Promise((r) => setTimeout(r, 200));
    expect(sent().map((w) => `${w.method} ${w.path}`)).toEqual(["PUT /jobs/{jobId}"]);
    const folded = sent()[0].body;

    // The same job, opened with every part open and saved untouched: the
    // bodies are the same, field for field (the review of 2.7.0).
    cleanup();
    writes.length = 0;
    localStorage.clear();
    resetSectionChoicesForTests();
    const q2 = renderComposer("/compose?id=7");
    await waitFor(() => expect(q2.getByDisplayValue("Everything set.")).toBeTruthy());
    await waitFor(() => expect(q2.getByDisplayValue("BECOME")).toBeTruthy());
    fireEvent.click(q2.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent().some((w) => w.method === "PUT" && w.path === "/jobs/{jobId}")).toBe(true));
    await new Promise((r) => setTimeout(r, 200));
    expect(folded).toEqual(sent().find((w) => w.method === "PUT")!.body);
  });

  it("a folded part still says what needs a look", async () => {
    localStorage.setItem("am_sections", JSON.stringify({ "compose.receives": false }));
    const q = renderComposer("/compose?id=7");
    await waitFor(() => expect(q.getByDisplayValue("Everything set.")).toBeTruthy());
    expect(partOpen(q, "What the script receives")).toBe(false);
    // EMPTY is a blank fixed value; TICKET is required, has no default and the
    // job is scheduled, so no schedule can answer it.
    expect(q.getByText(/⚠ 1 empty fixed value · 1 input no schedule can answer/)).toBeTruthy();
  });

  it("a folded part counts the references that will not resolve", async () => {
    localStorage.setItem("am_sections", JSON.stringify({ "compose.receives": false }));
    dbPasswordMissing = true;
    const q = renderComposer("/compose?id=7");
    await waitFor(() => expect(q.getByDisplayValue("Everything set.")).toBeTruthy());
    expect(await q.findByText(/⚠ 1 will not resolve · 1 empty fixed value/)).toBeTruthy();
  });

  // The review of 2.7.0: the job saved, its reactions did not, and the
  // sentence saying so is in When it runs, which a folded part hid.
  it("a reactions failure after the save opens the folded parts", async () => {
    localStorage.setItem("am_sections", JSON.stringify({ "compose.when": false }));
    refuseReactions = true;
    const q = renderComposer("/compose?id=7");
    await waitFor(() => expect(q.getByDisplayValue("Everything set.")).toBeTruthy());
    await waitFor(() => expect(q.getByDisplayValue("BECOME")).toBeTruthy());
    fireEvent.click(q.getByRole("button", { name: "When it runs" }));
    fireEvent.click(q.getByRole("button", { name: "+ Add reaction" }));
    fireEvent.click(q.getByRole("button", { name: "When it runs" }));
    expect(partOpen(q, "When it runs")).toBe(false);
    fireEvent.click(q.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(q.getByText(/but its reactions were not: every reaction needs a name/)).toBeTruthy());
    expect(partOpen(q, "When it runs")).toBe(true);
  });

  it("a save the server refuses opens every part, Limits included", async () => {
    localStorage.setItem("am_sections", JSON.stringify({ "compose.where": false, "compose.when": false }));
    refusePut = true;
    const q = renderComposer("/compose?id=7");
    await waitFor(() => expect(q.getByDisplayValue("Everything set.")).toBeTruthy());
    await waitFor(() => expect(q.getByDisplayValue("BECOME")).toBeTruthy());
    const limits = q.getByText("Limits, retries and tags").closest("details") as HTMLDetailsElement;
    expect(limits.open).toBe(false);
    fireEvent.click(q.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(q.getByText("timeoutSeconds is out of range")).toBeTruthy());
    expect(partOpen(q, "Where it runs")).toBe(true);
    expect(partOpen(q, "When it runs")).toBe(true);
    expect(limits.open).toBe(true);
  });

  it("a value typed, then folded away, is sent", async () => {
    const q = renderComposer("/compose?id=7");
    await waitFor(() => expect(q.getByDisplayValue("Everything set.")).toBeTruthy());
    await waitFor(() => expect(q.getByDisplayValue("BECOME")).toBeTruthy());
    fireEvent.change(q.getByDisplayValue("deploy"), { target: { value: "ops" } });
    fireEvent.click(q.getByRole("button", { name: "How it logs in" }));
    expect(partOpen(q, "How it logs in")).toBe(false);
    expect(sectionChoice("compose.login")).toBe(false);
    fireEvent.click(q.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(sent().some((w) => w.method === "PUT")).toBe(true));
    expect(sent().find((w) => w.method === "PUT")!.body).toMatchObject({ sshUser: "ops" });
  });

  it("a new job opens every part, whatever is stored, and folding one is for this visit", async () => {
    localStorage.setItem("am_sections", JSON.stringify({ "compose.where": false }));
    const q = renderComposer("/compose");
    await waitFor(() => expect(q.getByRole("button", { name: "Where it runs" })).toBeTruthy());
    expect(partOpen(q, "Where it runs")).toBe(true);
    fireEvent.click(q.getByRole("button", { name: "What runs" }));
    expect(partOpen(q, "What runs")).toBe(false);
    expect(sectionChoice("compose.what")).toBeUndefined();
  });

  it("a failed save opens every folded part", async () => {
    const q = renderComposer("/compose");
    await waitFor(() => expect(q.getByRole("button", { name: "What runs" })).toBeTruthy());
    fireEvent.click(q.getByRole("button", { name: "What runs" }));
    fireEvent.click(q.getByRole("button", { name: "When it runs" }));
    expect(partOpen(q, "What runs")).toBe(false);
    // No name, no script: refused before anything is sent.
    fireEvent.click(q.getByRole("button", { name: /^(Create|Save)/ }));
    await waitFor(() => expect(partOpen(q, "What runs")).toBe(true));
    expect(partOpen(q, "When it runs")).toBe(true);
    // The same refusal again, after folding: it opens again.
    fireEvent.click(q.getByRole("button", { name: "What runs" }));
    expect(partOpen(q, "What runs")).toBe(false);
    fireEvent.click(q.getByRole("button", { name: /^(Create|Save)/ }));
    await waitFor(() => expect(partOpen(q, "What runs")).toBe(true));
    expect(sent()).toEqual([]);
  });
});
