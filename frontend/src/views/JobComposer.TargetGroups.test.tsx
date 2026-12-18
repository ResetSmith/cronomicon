// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.0 — a job names inventory groups of its scope as its target, in place
// of one host. What is pinned: the scope's groups are offered and sent, a host
// and groups exclude each other in the form (the server refuses the pair),
// an edit loads the job's groups (the save is a full replace: what is not
// loaded is cleared), and a scope that lists no groups takes typed names.

const SCOPES = [
  { id: "sc1", scope: "Prod", hosts: ["db-01", "web-01"], groups: [{ name: "web", hostCount: 1 }, { name: "db", hostCount: 1 }], agencies: ["FIN"] },
  // Lists no hosts and no groups: they are in a runner's own inventory.
  { id: "sc2", scope: "Local", hosts: [], groups: [], agencies: ["FIN"] },
];

const GLOBAL_JOB = {
  id: 8,
  name: "legacy-global",
  source: "cronomicon",
  scriptRef: "tools/backup.sh",
  scope: "Prod",
  targetGroups: ["db", "retired"],
  prompts: [],
  schedules: [],
  enabled: true,
};

const posts: { path: string; body: Record<string, unknown> }[] = [];

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string, opts?: { params?: { path?: { jobId?: number } } }) => {
        if (path === "/jobs/{jobId}") {
          return opts?.params?.path?.jobId === 8 ? { data: GLOBAL_JOB } : { data: undefined, error: {} };
        }
        if (path === "/scopes") return { data: SCOPES };
        if (path === "/job-reference-bindings/{jobId}") return { data: { bindings: [] } };
        if (path === "/scripts/{name}") {
          return { data: { name: "tools/backup.sh", runType: "bash", variables: [], prompts: [] } };
        }
        return { data: [] };
      }),
      POST: vi.fn(async (path: string, opts: { body: Record<string, unknown> }) => {
        posts.push({ path, body: opts.body });
        return { data: { id: 99 }, response: { ok: true, status: 200 } };
      }),
      PUT: vi.fn(async () => ({ data: {}, response: { ok: true, status: 200 } })),
      DELETE: vi.fn(async () => ({ data: {}, response: { ok: true, status: 200 } })),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => ({
      vault: false,
      apprise: false,
      compose: true,
      // An unrestricted composer: until 2.5.3 it was offered "No scope".
      composeUnbound: true,
      manageRoles: false,
      configureApp: false,
      manageEnvVars: true,
    })),
  };
});

import { JobComposer } from "./JobComposer";

beforeEach(() => {
  posts.length = 0;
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

const pickScope = (q: ReturnType<typeof within>, optionName: RegExp) => {
  fireEvent.click(q.getByRole("combobox", { name: "Scope" }));
  fireEvent.click(q.getByRole("option", { name: optionName }));
};

describe("JobComposer — target groups (2.7.0)", () => {
  const ready = async (q: ReturnType<typeof within>) => {
    await waitFor(() => expect(q.getAllByText("tools/backup.sh").length).toBeGreaterThan(0));
    fireEvent.change(q.getByPlaceholderText("nightly-backup"), { target: { value: "grouped" } });
  };
  const create = async (q: ReturnType<typeof within>) => {
    fireEvent.click(q.getByRole("button", { name: "Create job" }));
    await waitFor(() => expect(posts.filter((p) => p.path === "/jobs")).toHaveLength(1));
    return posts[0].body;
  };

  it("offers the scope's groups and sends the ones ticked", async () => {
    const q = renderComposer("/compose?script=tools%2Fbackup.sh");
    await ready(q);
    pickScope(q, /^Prod/);
    const groups = within(q.getByRole("group", { name: "Target groups" }));
    fireEvent.click(groups.getByRole("checkbox", { name: /^web/ }));
    fireEvent.click(groups.getByRole("checkbox", { name: /^db/ }));

    expect(q.getByText(/Every run of this job is limited to these groups/)).toBeTruthy();
    expect(await create(q)).toMatchObject({ scope: "Prod", targetHost: "", targetGroups: ["web", "db"] });
  });

  it("a host and groups exclude each other", async () => {
    const q = renderComposer("/compose?script=tools%2Fbackup.sh");
    await ready(q);
    pickScope(q, /^Prod/);
    const groups = within(q.getByRole("group", { name: "Target groups" }));
    fireEvent.click(groups.getByRole("checkbox", { name: /^web/ }));
    // Choosing one host clears the groups.
    fireEvent.change(q.getByDisplayValue(/none: the groups below/), { target: { value: "db-01" } });
    expect((groups.getByRole("checkbox", { name: /^web/ }) as HTMLInputElement).checked).toBe(false);
    // Ticking a group clears the host.
    fireEvent.click(groups.getByRole("checkbox", { name: /^db/ }));

    expect(await create(q)).toMatchObject({ targetHost: "", targetGroups: ["db"] });
  });

  // The review of 2.7.0: ticking chips and then moving to a scope that lists
  // no groups showed an empty typed box over names that were still saved.
  it("the typed box shows the groups ticked before the scope changed", async () => {
    const q = renderComposer("/compose?script=tools%2Fbackup.sh");
    await ready(q);
    pickScope(q, /^Prod/);
    fireEvent.click(within(q.getByRole("group", { name: "Target groups" })).getByRole("checkbox", { name: /^web/ }));
    pickScope(q, /^Local/);
    expect((q.getByRole("textbox", { name: "Target groups" }) as HTMLInputElement).value).toBe("web");
    // A shell job on a scope that lists no groups is told its run is refused.
    expect(q.getByText(/only an Ansible job can be limited by a typed name/)).toBeTruthy();
    expect(await create(q)).toMatchObject({ scope: "Local", targetGroups: ["web"] });
  });

  it("sends none for a job that names none", async () => {
    const q = renderComposer("/compose?script=tools%2Fbackup.sh");
    await ready(q);
    pickScope(q, /^Prod/);
    expect(await create(q)).toMatchObject({ targetGroups: [] });
  });

  it("takes typed names on a scope that lists no groups", async () => {
    const q = renderComposer("/compose?script=tools%2Fbackup.sh");
    await ready(q);
    pickScope(q, /^Local/);
    fireEvent.change(q.getByRole("textbox", { name: "Target groups" }), { target: { value: "web, db ," } });

    expect(await create(q)).toMatchObject({ scope: "Local", targetGroups: ["web", "db"] });
  });

  it("an edit loads the job's groups, shows one the scope has lost, and resends them", async () => {
    const q = renderComposer("/compose?id=8");
    const groups = within(await waitFor(() => q.getByRole("group", { name: "Target groups" })));
    expect((groups.getByRole("checkbox", { name: /^db/ }) as HTMLInputElement).checked).toBe(true);
    expect(groups.getByRole("checkbox", { name: /retired \(not in Prod\)/ })).toBeTruthy();
    // Untick the one the inventory lost.
    fireEvent.click(groups.getByRole("checkbox", { name: /retired/ }));
    fireEvent.click(q.getByRole("button", { name: "Save" }));

    const { api } = await import("../api/client");
    await waitFor(() => expect(api.PUT).toHaveBeenCalled());
    const sent = (api.PUT as unknown as { mock: { calls: [string, { body: Record<string, unknown> }][] } }).mock.calls[0][1].body;
    expect(sent).toMatchObject({ targetGroups: ["db"] });
  });
});
