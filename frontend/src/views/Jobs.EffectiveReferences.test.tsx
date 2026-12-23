// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// JP-4b — the expanded view's Secrets & variables section is READ-ONLY and shows
// the EFFECTIVE set (the job's own bindings ∪ the referenced script's), hidden
// entirely when that set is empty. What is worth pinning: no add/remove controls
// survive here, script-declared references are shown and labelled, the section
// disappears for a job that uses none, and the "Edit" affordance
// follows the same gate as the row's Edit button.

let composeOn = true;
// Per-job binding fixtures, keyed by the id the detail fetch asks for.
const JOB_BINDINGS: Record<number, { kind: string; name: string; reference?: string }[]> = {
  1: [{ kind: "secret", name: "DB_PASSWORD", reference: "CRONOMICON_SECRET_DB_PASSWORD" }],
  2: [],
  3: [{ kind: "key", name: "git_key", reference: "CRONOMICON_KEY_git_key" }],
  4: [{ kind: "key", name: "deploy", reference: "CRONOMICON_KEY_deploy" }],
  5: [],
  7: [{ kind: "key", name: "deploy", reference: "CRONOMICON_KEY_deploy" }],
};
const SCRIPT_BINDINGS: Record<string, { kind: string; name: string; reference?: string }[]> = {
  "tools/deploy.sh": [{ kind: "var", name: "REGION", reference: "CRONOMICON_VAR_REGION" }],
};

const JOBS = {
  items: [
    { id: 1, name: "job-with-refs", type: "bash", scope: "Prod", source: "cronomicon", status: "success" },
    { id: 2, name: "job-no-refs", type: "bash", scope: "Prod", source: "cronomicon", status: "success" },
    { id: 3, name: "job-script-refs", type: "bash", scope: "Prod", source: "git", status: "success" },
    { id: 4, name: "job-everything", type: "ansible", scope: "Prod", source: "cronomicon", status: "success" },
    { id: 5, name: "job-terraform", type: "terraform", scope: "Prod", source: "cronomicon", status: "success" },
    { id: 6, name: "job-scheduled", type: "bash", scope: "Prod", source: "cronomicon", status: "success" },
    { id: 7, name: "job-folded", type: "bash", scope: "Prod", source: "cronomicon", status: "success" },
  ],
  totalItems: 7,
  totalPages: 1,
  page: 1,
  pageSize: 50,
};

// Job 3 references a script that declares its own binding — the case only this
// section surfaces (the script half was never visible on this page before).
const DETAILS: Record<number, object> = {
  1: JOBS.items[0],
  2: JOBS.items[1],
  3: { ...JOBS.items[2], scriptRef: "tools/deploy.sh" },
  4: {
    ...JOBS.items[3],
    env: { REGION: "eu-1" },
    envPassthrough: ["SITE_LICENCE_KEY"],
    sshUser: "deploy",
    sshCredential: "login_key",
    becomePasswordSecret: "BECOME",
    targetGroups: ["web"],
    prompts: [{ name: "TICKET", required: true }],
  },
  5: JOBS.items[4],
  6: {
    ...JOBS.items[5],
    env: { MODE: "safe" },
    schedules: [
      { name: "nightly", cron: "0 2 * * *", sourceRef: "nightly", env: { MODE: "fast", BATCH: "500" } },
      { name: "weekly", cron: "0 3 * * 0", sourceRef: null, env: {} },
    ],
  },
  // Scheduled, with a required input nothing answers and a key file a shell
  // run takes only on an agent: both are said by a folded section's title.
  7: {
    ...JOBS.items[6],
    prompts: [{ name: "TICKET", required: true }],
    schedules: [{ name: "nightly", cron: "0 2 * * *", sourceRef: "nightly", env: {} }],
  },
};

// Paths that answer an error, and the words it carries.
let failing: Record<string, string> = {};

const laterTick = () => new Promise((resolve) => setTimeout(resolve, 0));

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string, opts?: { params?: { path?: { jobId?: number; name?: string } } }) => {
        if (failing[path]) return { error: { code: "x", message: failing[path] } };
        if (path === "/jobs") {
          await laterTick();
          return { data: JOBS };
        }
        if (path === "/jobs/{jobId}") return { data: DETAILS[opts?.params?.path?.jobId ?? 0] };
        if (path === "/runs") return { data: { items: [] } };
        if (path === "/job-reference-bindings/{jobId}")
          return { data: { bindings: JOB_BINDINGS[opts?.params?.path?.jobId ?? 0] ?? [] } };
        if (path === "/script-reference-bindings/{name}")
          return { data: { bindings: SCRIPT_BINDINGS[opts?.params?.path?.name ?? ""] ?? [] } };
        return { data: [] };
      }),
      POST: vi.fn(async () => ({ data: { results: [] } })),
      PUT: vi.fn(async () => ({ data: {} })),
      DELETE: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => ({
      vault: false,
      apprise: false,
      compose: composeOn,
      // AF-2 — an unrestricted composer, so the All scope option is offered.
      composeUnbound: true,
      manageRoles: false,
      configureApp: false,
      manageEnvVars: true,
    })),
  };
});

import { Jobs } from "./Jobs";

beforeEach(() => {
  composeOn = true;
  failing = {};
});
afterEach(cleanup);

const renderJobs = async (search: string) => {
  const { container } = render(
    <MemoryRouter>
      <Jobs />
    </MemoryRouter>,
  );
  const q = within(container);
  fireEvent.change(q.getByPlaceholderText("Search jobs…"), { target: { value: search } });
  await waitFor(() => expect(q.getAllByText(/^job-/).length).toBeGreaterThan(0));
  return q;
};

const expandRow = (q: ReturnType<typeof within>, name: string) => {
  fireEvent.click(q.getByText(name).closest("tr")!);
};

describe("Jobs — effective references (JP-4b)", () => {
  it("shows the job's declared references read-only, with no add or remove controls", async () => {
    const q = await renderJobs("job-with-refs");
    expandRow(q, "job-with-refs");
    await waitFor(() => expect(q.getByText("CRONOMICON_SECRET_DB_PASSWORD")).toBeTruthy());
    // The editor's controls are gone: no Add button, no name field, no remove ×.
    expect(q.queryByRole("button", { name: "Add" })).toBeNull();
    expect(q.queryByPlaceholderText("reference name…")).toBeNull();
    expect(q.queryByRole("button", { name: /^Remove reference/ })).toBeNull();
  });

  it("omits the section entirely when the job receives no references", async () => {
    const q = await renderJobs("job-no-refs");
    expandRow(q, "job-no-refs");
    // "Recent runs" is a detail-only sibling section that always renders —
    // waiting on it proves the detail is open before asserting this one's
    // absence. (Tags would be ambiguous: the table has a Tags column header.)
    await waitFor(() => expect(q.getByText("Recent runs")).toBeTruthy());
    expect(q.queryByText(/Secrets & variables/)).toBeNull();
    expect(q.getByText(/Nothing declared/)).toBeTruthy();
    expect(q.queryByText("No secrets or variables declared.")).toBeNull();
  });

  it("surfaces a script-declared reference and labels its provenance", async () => {
    const q = await renderJobs("job-script-refs");
    expandRow(q, "job-script-refs");
    await waitFor(() => expect(q.getByText("CRONOMICON_VAR_REGION")).toBeTruthy());
    expect(q.getByText("from the script")).toBeTruthy();
  });

  // 2.7.2 — a read that failed is not "nothing", folded or open.
  it.each([
    ["/job-reference-bindings/{jobId}", "job-no-refs"],
    ["/script-reference-bindings/{name}", "job-script-refs"],
  ])("never says Nothing when %s could not be read", async (path, name) => {
    failing = { [path]: "boom" };
    const q = await renderJobs(name);
    expandRow(q, name);
    expect(await q.findByText(/Could not read what .*boom/)).toBeTruthy();
    expect(q.queryByText("Nothing")).toBeNull();
    expect(q.queryByText(/Nothing declared/)).toBeNull();
  });

  it("does not say any runner may take a job when its scope could not be read", async () => {
    failing = { "/scopes": "boom" };
    const q = await renderJobs("job-no-refs");
    expandRow(q, "job-no-refs");
    expect(await q.findByText(/Could not read which runners its scope is bound to: boom/)).toBeTruthy();
    expect(q.queryByText(/Any runner that serves/i)).toBeNull();
  });

  it("offers Edit only for an cronomicon row the caller may compose", async () => {
    const q = await renderJobs("job-with-refs");
    expandRow(q, "job-with-refs");
    await waitFor(() => expect(q.getByText("CRONOMICON_SECRET_DB_PASSWORD")).toBeTruthy());
    expect(q.getByRole("link", { name: "Edit what the script receives" })).toBeTruthy();
  });

  it("withholds Edit on a git-source row", async () => {
    const q = await renderJobs("job-script-refs");
    expandRow(q, "job-script-refs");
    await waitFor(() => expect(q.getByText("CRONOMICON_VAR_REGION")).toBeTruthy());
    expect(q.queryByRole("link", { name: "Edit what the script receives" })).toBeNull();
  });

  it("withholds Edit when the caller cannot compose", async () => {
    composeOn = false;
    const q = await renderJobs("job-with-refs");
    expandRow(q, "job-with-refs");
    await waitFor(() => expect(q.getByText("CRONOMICON_SECRET_DB_PASSWORD")).toBeTruthy());
    expect(q.queryByRole("link", { name: "Edit what the script receives" })).toBeNull();
  });
});

// 2.7.0 — the panel is in the composer's four parts and shows what the
// composer sets: the login, the fixed values, the runner's names, the inputs.
describe("Jobs — the panel in the composer's words (2.7.0)", () => {
  const sectionTitles = (q: ReturnType<typeof within>) =>
    // 2.7.0: a list's heading carries its count, "What the script receives (5)".
    ["Where it runs", "How it logs in", "What the script receives", "When it runs"].filter((t) =>
      q.queryByText(new RegExp(`^${t}( \\(\\d+\\))?$`)),
    );

  it("shows a job's login, fixed values, runner names and inputs, read-only", async () => {
    const q = await renderJobs("job-everything");
    expandRow(q, "job-everything");
    await waitFor(() => expect(q.getByText("CRONOMICON_KEY_deploy")).toBeTruthy());
    expect(sectionTitles(q)).toEqual(["Where it runs", "How it logs in", "What the script receives"]);
    expect(q.getByText("Runs on")).toBeTruthy();
    expect(q.getByText(/^Target groups \(\d+\)$/)).toBeTruthy();
    expect(q.getByText(/^What the script receives \(\d+\)$/)).toBeTruthy();
    // How it logs in.
    expect(q.getByText("Connect as")).toBeTruthy();
    expect(q.getByText("Log in with key")).toBeTruthy();
    expect(q.getByText("login_key")).toBeTruthy();
    expect(q.getByText("BECOME")).toBeTruthy();
    // What the script receives: a key FILE (a row, no editor, for a job built in the app),
    // the fixed value, the runner's name and the input.
    const list = within(q.getByRole("list", { name: "What this job's runs receive" }));
    expect(list.getByText("SSH key file")).toBeTruthy();
    expect(list.getByText("REGION")).toBeTruthy();
    expect(list.getByText("eu-1")).toBeTruthy();
    expect(list.getByText("Fixed value")).toBeTruthy();
    expect(list.getByText("SITE_LICENCE_KEY")).toBeTruthy();
    expect(q.getByText("Asked at run time")).toBeTruthy();
    expect(q.getByText("TICKET")).toBeTruthy();
    expect(q.queryByLabelText("Assign an SSH key")).toBeNull();
    expect(q.queryByRole("button", { name: /^Remove reference/ })).toBeNull();
  });

  it("lists what a schedule hands its runs, and which fixed value it replaces", async () => {
    const q = await renderJobs("job-scheduled");
    expandRow(q, "job-scheduled");
    const list = within(await waitFor(() => q.getByRole("list", { name: "What this job's runs receive" })));
    expect(list.getByText("safe")).toBeTruthy();
    expect(list.getByText("fast")).toBeTruthy();
    expect(list.getByText("BATCH")).toBeTruthy();
    expect(list.getAllByText("From a schedule")).toHaveLength(2);
    // The clash, said from both sides.
    expect(list.getByText(/replaced by schedule nightly on its runs/)).toBeTruthy();
    expect(list.getAllByText(/on its runs only; replaces the job's fixed value/)).toHaveLength(1);
    // The fixed value and the two schedule values.
    expect(q.getByText("What the script receives (3)")).toBeTruthy();
  });

  it("keeps the key-file editor for a job from Git, its only in-app home", async () => {
    const q = await renderJobs("job-script-refs");
    expandRow(q, "job-script-refs");
    await waitFor(() => expect(q.getByText("CRONOMICON_KEY_git_key")).toBeTruthy());
    expect(q.getByText("SSH key files")).toBeTruthy();
  });

  it("has no login section on a terraform job, and says when nothing is declared", async () => {
    const q = await renderJobs("job-terraform");
    expandRow(q, "job-terraform");
    await waitFor(() => expect(q.getByText(/Nothing declared: this job.s runs receive nothing from it/)).toBeTruthy());
    expect(q.queryByText("How it logs in")).toBeNull();
  });

  it("says a job with no login of its own uses each host's", async () => {
    const q = await renderJobs("job-no-refs");
    expandRow(q, "job-no-refs");
    await waitFor(() => expect(q.getByText(/Each host.s own user and key/)).toBeTruthy());
  });
});

describe("Jobs — a folded What the script receives still says what needs a look (2.7.0)", () => {
  it("marks inputs no schedule can answer and key files that need an agent", async () => {
    const { resetSectionChoicesForTests } = await import("../components/sectionChoices");
    localStorage.clear();
    resetSectionChoicesForTests();
    localStorage.setItem("am_sections", JSON.stringify({ "jobs.receives": false }));
    const q = await renderJobs("job-folded");
    expandRow(q, "job-folded");
    expect(await q.findByText("⚠ 1 input no schedule can answer · key files need an agent")).toBeTruthy();
    localStorage.clear();
    resetSectionChoicesForTests();
  });
});
