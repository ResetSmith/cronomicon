// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// The Scripts detail pane's "Create job" hand-off into JobComposer. What is worth
// pinning: the link carries the selected script's NAME (URL-encoded — script names
// contain slashes) as ?script=, and it is compose-gated like every other create
// affordance (never offer a button that dead-ends on the composer's notice).

let composeOn = true;
// GC (v2.2.2) — POST /git/sync needs a global administrator for configureApp.
let syncOn = true;
let scripts: unknown = null;

const SCRIPTS = {
  items: [
    {
      name: "tools/backup.sh",
      runType: "bash",
      sourceKind: "file",
      sourcePath: "scripts/tools/backup.sh",
      usedByCount: 0,
      tags: ["old"],
      repoId: "repo-fin",
    },
  ],
  totalItems: 1,
  totalPages: 1,
  page: 1,
  pageSize: 200,
};

const laterTick = () => new Promise((resolve) => setTimeout(resolve, 0));

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/scripts") {
          await laterTick();
          return { data: scripts ?? SCRIPTS };
        }
        if (path === "/scripts/{name}") return { data: SCRIPTS.items[0] };
        if (path === "/git-repo-names") return { data: { items: [{ id: "global", agencyId: "global", agencyName: "Global" }] } };
        if (path === "/script-content/{name}") return { data: { content: "echo hi", encoding: "utf-8" } };
        if (path === "/job-reference-bindings/{jobId}" || path === "/script-reference-bindings/{name}") {
          return { data: { bindings: [] } };
        }
        return { data: [] };
      }),
      POST: vi.fn(async () => ({ data: {} })),
      PUT: vi.fn(async () => ({ data: {} })),
      DELETE: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => ({
      vault: false,
      apprise: false,
      compose: composeOn,
      manageRoles: false,
      configureApp: false,
      configureAppGlobal: syncOn,
      manageEnvVars: false,
    })),
  };
});

import { Scripts } from "./Scripts";
import { api } from "../api/client";

beforeEach(() => {
  composeOn = true;
  syncOn = true;
  scripts = null;
});
afterEach(cleanup);

// Search to leave browse mode (flat rows, no folder tree), then expand the row.
const renderAndExpand = async () => {
  const { container } = render(
    <MemoryRouter>
      <Scripts />
    </MemoryRouter>,
  );
  const q = within(container);
  fireEvent.change(q.getByPlaceholderText("Search scripts…"), { target: { value: "backup" } });
  await waitFor(() => expect(q.getByText("tools/backup.sh")).toBeTruthy());
  fireEvent.click(q.getByText("tools/backup.sh").closest("tr")!);
  // The detail pane is up once its field row renders.
  await waitFor(() => expect(q.getByText("Run type")).toBeTruthy());
  return q;
};

// 2.7.2 — a script's name is one per repository, so what the panel reads and
// writes says whose. Without it the server meant the built-in agency's, which
// has none: every agency's script answered 404.
describe("Scripts — the row's own repository", () => {
  it("reads the script's references and saves its tags in it", async () => {
    const q = await renderAndExpand();
    const repoOf = (fn: unknown, path: string) =>
      (fn as { mock: { calls: [string, { params?: { query?: { repo?: string } } }][] } }).mock.calls
        .filter((a) => a[0] === path)
        .map((a) => a[1]?.params?.query?.repo);
    await waitFor(() => expect(repoOf(api.GET, "/script-reference-bindings/{name}")).toContain("repo-fin"));
    expect(repoOf(api.GET, "/script-reference-bindings/{name}").every((r) => r === "repo-fin")).toBe(true);
    fireEvent.click(q.getByRole("button", { name: /remove tag old/i }));
    await waitFor(() => expect(repoOf(api.PUT, "/script-tags/{name}")).toEqual(["repo-fin"]));
  });
});

describe("Scripts — detail-pane Create job", () => {
  it("links to the composer with the script preset (URL-encoded name)", async () => {
    const q = await renderAndExpand();
    const link = await waitFor(() => {
      const el = q.getByRole("link", { name: "Create job" });
      expect(el).toBeTruthy();
      return el;
    });
    expect(link.getAttribute("href")).toBe("/compose?script=tools%2Fbackup.sh");
  });

  it("hides Create job without the compose capability", async () => {
    composeOn = false;
    const q = await renderAndExpand();
    // The detail pane rendered (Run type is on screen), so the absence is the
    // gate, not a loading race.
    expect(q.queryByRole("link", { name: "Create job" })).toBeNull();
  });
});

// GC (v2.2.2, gate closing) — the Git pull re-reads the WHOLE definitions repo,
// every agency's files included, so POST /git/sync is a global administrator's
// (configureApp on every agency). The button sits on a catalog everyone reads and
// used to be live for all of them, 403ing on click. It stays — disabled, with
// the reason (FX-7) — in the toolbar and in the empty catalog's call to action.
// 2.4.0 (R8): the pull names a repository, and an agency's administrators
// pull their own (GR-9); here the only repository is Global's, a global
// administrator's.
describe("Scripts — Git Pull needs a global administrator (GC)", () => {
  const WHY = "Only an agency's administrators (or a global administrator) can pull its repository, and you administer none.";
  const renderScripts = () =>
    within(
      render(
        <MemoryRouter>
          <Scripts />
        </MemoryRouter>,
      ).container,
    );

  it("disables the toolbar pull with the reason for anyone who is not one", async () => {
    syncOn = false;
    const q = renderScripts();
    const pull = q.getByRole("button", { name: /^↻/ }) as HTMLButtonElement;
    await waitFor(() => expect(pull.title).toBe(WHY));
    expect(pull.disabled).toBe(true);

    const { api } = await import("../api/client");
    vi.mocked(api.POST).mockClear();
    fireEvent.click(pull);
    expect(vi.mocked(api.POST)).not.toHaveBeenCalled();
  });

  it("disables the empty catalog's Pull from the repository the same way", async () => {
    syncOn = false;
    scripts = { items: [], totalItems: 0, totalPages: 1, page: 1, pageSize: 200 };
    const q = renderScripts();
    const pull = (await waitFor(() => q.getByRole("button", { name: "Pull from the repository" }))) as HTMLButtonElement;
    await waitFor(() => expect(pull.title).toBe(WHY));
    expect(pull.disabled).toBe(true);
  });

  it("enables both for a global administrator", async () => {
    scripts = { items: [], totalItems: 0, totalPages: 1, page: 1, pageSize: 200 };
    const q = renderScripts();
    const empty = (await waitFor(() => q.getByRole("button", { name: "Pull from the repository" }))) as HTMLButtonElement;
    const toolbar = () => q.getByRole("button", { name: /^↻/ }) as HTMLButtonElement;
    await waitFor(() => expect(toolbar().disabled).toBe(false));
    expect(toolbar().textContent).toBe("↻ Pull Global");
    expect(toolbar().title).toMatch(/Pulls Global repository \(jobs/);
    expect(empty.disabled).toBe(false);
    expect(empty.title).toBe("");
  });
});

// 2.7.2 — the row says whether the caller may change what the script declares,
// and the panel must hand it on: without it the editor is read-only for everyone.
describe("what the script receives is edited where its row says so", () => {
  for (const may of [true, false]) {
    it(may ? "offers the editor" : "offers none", async () => {
      const item = SCRIPTS.items[0] as { canManageReferences?: boolean };
      item.canManageReferences = may;
      try {
        const q = await renderAndExpand();
        fireEvent.click(await waitFor(() => q.getByText(/^What this script receives/)));
        await waitFor(() => expect(q.getByText(/Nothing declared: jobs that run this script/)).toBeTruthy());
        expect(!!q.queryByPlaceholderText("reference name…")).toBe(may);
      } finally {
        delete item.canManageReferences;
      }
    });
  }
});
