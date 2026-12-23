// @vitest-environment jsdom
import { resetSectionChoicesForTests } from "../../components/sectionChoices";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// "Delete Scope" in an expanded scope row is gated on TWO things, and both carry
// meaning: the scope must be cronomicon-authored (a git-source scope is owned by its
// repository, deleting it here would be a lie), and the caller must hold
// ConfigureApp. Before the second half of the gate a read-only viewer was offered
// a button whose only possible outcome was a 403 — the regression pinned below.

const deletes: { path: string; params: unknown }[] = [];
const puts: { path: string; params: unknown; body: unknown }[] = [];
const posts: { path: string; body: unknown }[] = [];
// 2.7.1: the scope editor's save, and what the server answers it.
const patches: { path: string; body: unknown }[] = [];
let patchAnswer: { data?: unknown; error?: { code: string; message: string } } = { data: {} };
// SB — the notice list the Scopes tab reads for callers who may configure the app.
let bindingNotices: unknown[] = [];
// GC (v2.2.2) — what GET /capabilities answers. The Add Scope dialog reads it to
// decide whether the creator must name an agency (useCreationAgencies), so the
// default here is the global administrator every pre-GC test was written as.
let caps: Record<string, boolean> = {};
let agencies: { id: string; name: string }[] = [];
// 2.4.2 (question 53) — the repositories the caller may read, each saying
// whether it may sync it; the scope resync is of one of them.
let repoNames: unknown[] = [{ id: "global", agencyId: "global", agencyName: "Global", canSync: true }];

let ACCESS: unknown = null;
const NO_INVENTORY = { editable: false, hasInventory: false };
let inventory: unknown = NO_INVENTORY;
vi.mock("../../api/access", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/access")>();
  return { ...actual, fetchMyAccess: vi.fn(async () => ACCESS), useMyAccess: () => ACCESS };
});

vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    fetchCapabilities: vi.fn(async () => ({ configureApp: true, configureAppGlobal: true, unrestricted: true, ...caps })),
    api: {
      // The tab fetches /agencies for the binding selector, and each expanded row
      // lazily fetches its inventory. Neither is under test — resolve both to
      // something inert so the panels render nothing of consequence.
      GET: vi.fn(async (path: string) =>
        path === "/agencies"
          ? { data: agencies }
          : path === "/scope-binding-notices"
            ? { data: bindingNotices }
            : path === "/git-repo-names"
              ? { data: { items: repoNames } }
              : { data: inventory },
      ),
      DELETE: vi.fn(async (path: string, opts: { params?: unknown }) => {
        deletes.push({ path, params: opts.params });
        return { data: {} };
      }),
      POST: vi.fn(async (path: string, opts: { body?: unknown }) => {
        posts.push({ path, body: opts.body });
        // The runner dialog previews a selection before it saves.
        if (path === "/scopes/{scopeId}/runners/preview") {
          return {
            data: { scope: "edge-lab", currentlyBound: false, willBeBound: false, runnersLosing: [], runnersGaining: [], jobsNeedingAgent: [], runTypes: [], jobsNeedingInjection: 0, scopeHosts: 0, runners: [] },
          };
        }
        return { data: {} };
      }),
      PATCH: vi.fn(async (path: string, opts: { body?: unknown }) => {
        patches.push({ path, body: opts.body });
        return patchAnswer;
      }),
      // The scope-tags write answers with the scope carrying its normalized tags.
      PUT: vi.fn(async (path: string, opts: { params?: unknown; body?: { tags?: string[] } }) => {
        puts.push({ path, params: opts.params, body: opts.body });
        return { data: { tags: opts.body?.tags ?? [] } };
      }),
    } as unknown as typeof actual.api,
  };
});

import { ScopesTab, type ScopeRow } from "./ScopesTab";

const LOCAL: ScopeRow = {
  id: "019fa189-0001-7000-8000-000000000001",
  scope: "edge-lab",
  source: "cronomicon",
  description: "operator-authored",
  hosts: ["host1.internal"],
};
const GIT: ScopeRow = {
  id: "019fa189-0002-7000-8000-000000000002",
  scope: "prod-web",
  source: "git",
  description: "from GitLab",
  gitlabUrl: "https://gitlab.example/inventories/prod-web",
};

// `globalAdmin` defaults to canEdit: before GC "may configure the app" and "may
// configure all of it" were one fact, and every test above the GC block means it
// that way. The GC block passes the two apart.
const renderTab = (scopes: ScopeRow[], canEdit: boolean, globalAdmin: boolean = canEdit) =>
  render(
    <MemoryRouter>
      <ScopesTab scopes={scopes} loading={false} error={null} refetch={vi.fn()} canEdit={canEdit} globalAdmin={globalAdmin} />
    </MemoryRouter>,
  );

// Expanding is a click on the row itself (the actions cell stops propagation).
const expand = (q: ReturnType<typeof within>, scope: string) => fireEvent.click(q.getByText(scope));

// The panel's settings are sections that open on demand (2026-12-15); one with
// a problem (a scope in no agency or several, a binding nobody serves) is open
// already. openSection opens one that is closed.
const openSection = (q: ReturnType<typeof within>, name: RegExp) => {
  const head = q.getByRole("button", { name });
  if (head.getAttribute("aria-expanded") !== "true") fireEvent.click(head);
};
const PLACEMENT = /Placement & host keys/;
const SSH_SECTION = /SSH logins & certificates/;

// 2.6.2: the panel's strip says Delete; the confirmation says Delete Scope.
const deleteButtons = (q: ReturnType<typeof within>) => q.queryAllByRole("button", { name: /^Delete( Scope)?$/ });

beforeEach(() => {
  // 2.7.0: the panel's sections are remembered in this browser; start each
  // test with no choice made.
  localStorage.clear();
  resetSectionChoicesForTests();
  ACCESS = null;
  deletes.length = 0;
  puts.length = 0;
  posts.length = 0;
  patches.length = 0;
  patchAnswer = { data: {} };
  bindingNotices = [];
  caps = {};
  agencies = [];
});
afterEach(cleanup);

describe("ScopesTab — Delete Scope gating", () => {
  it("offers Delete on an expanded Cronomicon scope when the caller may configure the app", async () => {
    const { container } = renderTab([LOCAL, GIT], true);
    const q = within(container);
    expand(q, "edge-lab");
    await waitFor(() => expect(deleteButtons(q)).toHaveLength(1));
    // Sanity: the row really is the Cronomicon-source one that was expanded.
    expect(q.getByText("Cronomicon")).toBeTruthy();
    expect(q.getByText("host1.internal")).toBeTruthy();
  });

  it("hides Delete from a read-only viewer (it could only ever 403)", async () => {
    const { container } = renderTab([LOCAL, GIT], false);
    const q = within(container);
    expand(q, "edge-lab");
    // The row still expands — a viewer may inspect it; only the mutation is gone.
    await waitFor(() => expect(q.getByText("host1.internal")).toBeTruthy());
    expect(deleteButtons(q)).toHaveLength(0);
    // The other mutation affordances stay gone too, so Delete is not an outlier.
    expect(q.queryByRole("button", { name: "Edit" })).toBeNull();
    expect(q.queryByRole("button", { name: "+ Add Scope" })).toBeNull();
  });

  it("never offers Delete on a git-source scope, even with ConfigureApp", async () => {
    const { container } = renderTab([LOCAL, GIT], true);
    const q = within(container);
    expand(q, "prod-web");
    await waitFor(() => expect(q.getByText("Git")).toBeTruthy());
    expect(deleteButtons(q)).toHaveLength(0);
    // Its destructive path is upstream, in the repository that owns it.
    expect(q.getByRole("link", { name: /Edit in GitLab/ })).toBeTruthy();
  });

  it("confirms first, then DELETEs the expanded scope by id", async () => {
    const { container } = renderTab([LOCAL, GIT], true);
    const q = within(container);
    expand(q, "edge-lab");
    await waitFor(() => expect(deleteButtons(q)).toHaveLength(1));
    fireEvent.click(deleteButtons(q)[0]);

    // The confirm dialog names the scope and adds its own "Delete Scope" button,
    // so the row button and the confirm are now both present; the dialog's is last.
    await waitFor(() => expect(q.getByText(/cannot be undone/)).toBeTruthy());
    expect(deletes).toHaveLength(0);

    const buttons = deleteButtons(q);
    expect(buttons).toHaveLength(2);
    fireEvent.click(buttons[buttons.length - 1]);
    await waitFor(() => expect(deletes).toHaveLength(1));
    expect(deletes[0].path).toBe("/scopes/{scopeId}");
    // K-3 — a scope id is a UUIDv7 string, not a rowid. The spec claimed
    // `integer` until v0.52.24 and this fixture faithfully reproduced the lie.
    expect((deletes[0].params as { path: { scopeId: string } }).path.scopeId).toBe(LOCAL.id);
  });
});

// ST band — scope tags. Operator-owned labels (migration 1160): shown to anyone
// who can see the scope, edited only with ConfigureApp, and available on a
// git-source scope too, because the tags never come from Git.
describe("ScopesTab — tags", () => {
  const TAGGED_LOCAL: ScopeRow = { ...LOCAL, tags: ["prod", "linux"] };
  const TAGGED_GIT: ScopeRow = { ...GIT, tags: ["staging"] };
  const tagInput = (q: ReturnType<typeof within>) => q.queryByPlaceholderText("Add a tag…");

  it("shows each scope's tags in its row", () => {
    const { container } = renderTab([TAGGED_LOCAL, TAGGED_GIT], true);
    const q = within(container);
    expect(q.getByText("prod")).toBeTruthy();
    expect(q.getByText("linux")).toBeTruthy();
    expect(q.getByText("staging")).toBeTruthy();
  });

  it("narrows the list to the scopes carrying a selected tag, and offers the filter back", async () => {
    const { container } = renderTab([TAGGED_LOCAL, TAGGED_GIT], true);
    const q = within(container);
    fireEvent.click(q.getByRole("button", { name: /All/ }));
    fireEvent.click(within(q.getByRole("listbox")).getByLabelText("staging"));
    await waitFor(() => expect(q.queryByText("edge-lab")).toBeNull());
    expect(q.getByText("prod-web")).toBeTruthy();

    // "All" mode with a second tag no scope shares leaves nothing — the empty
    // state must name filters (not a search that was never typed) and reset them.
    fireEvent.click(within(q.getByRole("listbox")).getByRole("button", { name: "All" }));
    fireEvent.click(within(q.getByRole("listbox")).getByLabelText("prod"));
    await waitFor(() => expect(q.getByText("No scopes match the current filters.")).toBeTruthy());
    fireEvent.click(q.getByRole("button", { name: "Clear filters" }));
    await waitFor(() => expect(q.getByText("edge-lab")).toBeTruthy());
    expect(q.getByText("prod-web")).toBeTruthy();
  });

  it("saves an added tag through PUT /scope-tags/{scopeId} and repaints the row", async () => {
    const { container } = renderTab([TAGGED_LOCAL], true);
    const q = within(container);
    expand(q, "edge-lab");
    await waitFor(() => expect(tagInput(q)).toBeTruthy());
    fireEvent.change(tagInput(q)!, { target: { value: "dmz" } });
    fireEvent.keyDown(tagInput(q)!, { key: "Enter" });

    await waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0].path).toBe("/scope-tags/{scopeId}");
    expect((puts[0].params as { path: { scopeId: string } }).path.scopeId).toBe(LOCAL.id);
    expect(puts[0].body).toEqual({ tags: ["prod", "linux", "dmz"] });
    // The editor chip appears at once; the row cell caps at two chips plus "+1".
    await waitFor(() => expect(q.getAllByText("dmz").length).toBeGreaterThan(0));
  });

  it("lets a git-source scope be tagged — the tags are not part of the repository", async () => {
    const { container } = renderTab([TAGGED_GIT], true);
    const q = within(container);
    expand(q, "prod-web");
    await waitFor(() => expect(tagInput(q)).toBeTruthy());
    fireEvent.click(q.getByRole("button", { name: "Remove tag staging" }));
    await waitFor(() => expect(puts).toHaveLength(1));
    expect((puts[0].params as { path: { scopeId: string } }).path.scopeId).toBe(GIT.id);
    expect(puts[0].body).toEqual({ tags: [] });
  });

  // 2.5.8 (the review of SC6, finding 3): the SSH choice is an operator
  // overlay like the tags, so a Git scope's row (canEdit false: the
  // definition is Git's) still offers its certificate panel to configureApp.
  it("offers a git-source scope's certificate panel, an overlay like its tags", async () => {
    const { container } = renderTab([{ ...TAGGED_GIT, canEdit: false }], true);
    const q = within(container);
    expand(q, "prod-web");
    openSection(q, SSH_SECTION);
    await waitFor(() => expect(q.getByRole("button", { name: "Record the break-glass key" })).toBeTruthy());
  });

  // 2.5.9 FOa (the review of 2.5.8, item 16): configureApp on one agency is
  // not configureApp on another's scope the caller can read. The panel follows
  // the row's own canConfigure, not the flat flag.
  it("follows the row's canConfigure for the certificate panel", async () => {
    const { container } = renderTab([{ ...TAGGED_GIT, canEdit: false, canConfigure: false }], true);
    const q = within(container);
    expand(q, "prod-web");
    // The summary says which it is; the section and its controls are not theirs.
    await waitFor(() => expect(q.getByText("Keys")).toBeTruthy());
    expect(q.queryByRole("button", { name: SSH_SECTION })).toBeNull();
    await new Promise((r) => setTimeout(r, 50));
    expect(q.queryByRole("button", { name: "Record the break-glass key" })).toBeNull();
  });

  // 2.5.9 FOa: the rest of the row follows its own flags too: an app-built
  // scope's Edit its canEdit, the tags (and the runners, the inventory) its
  // canConfigure. Someone with ConfigureApp elsewhere sees them read-only.
  it("follows the row's flags for Edit and the tags", async () => {
    const { container } = renderTab([{ ...TAGGED_LOCAL, canEdit: false, canDelete: false, canConfigure: false }], true);
    const q = within(container);
    expect(q.queryByRole("button", { name: "Edit" })).toBeNull();
    expand(q, "edge-lab");
    await waitFor(() => expect(q.getByText("host1.internal")).toBeTruthy());
    expect(tagInput(q)).toBeNull();
    expect(q.queryByRole("button", { name: /Remove tag/ })).toBeNull();
  });

  it("shows the tags read-only to a viewer without ConfigureApp", async () => {
    const { container } = renderTab([TAGGED_LOCAL], false);
    const q = within(container);
    expand(q, "edge-lab");
    await waitFor(() => expect(q.getByText("host1.internal")).toBeTruthy());
    // Still visible (row cell + the read-only editor chips)…
    expect(q.getAllByText("prod").length).toBeGreaterThan(1);
    // …but with nothing to type into and nothing to remove.
    expect(tagInput(q)).toBeNull();
    expect(q.queryByRole("button", { name: /Remove tag/ })).toBeNull();
    expect(puts).toHaveLength(0);
  });
});

// ST band — "supported run types" are gone from a scope. They were advisory and
// nothing acted on them; what a scope shows now is its tags and, for a git-source
// scope, the Git metadata that used to ride along with the capability.
describe("ScopesTab — no supported run types", () => {
  const GIT_META: ScopeRow = {
    ...GIT,
    name: "prod-web.ini",
    owner: "infra-platform",
    sidecarPath: "inventory/prod-web.cronomicon.yaml",
    pragmaErrors: [{ line: 2, message: 'unknown directive: "ownr"' }],
  };

  it("has no Supported Types column and no capability origin", async () => {
    const { container } = renderTab([LOCAL, GIT_META], true);
    const q = within(container);
    expect(q.queryByText("Supported Types")).toBeNull();
    expect(q.getByText("Tags")).toBeTruthy();
    expand(q, "prod-web");
    await waitFor(() => expect(q.getByText("Owner")).toBeTruthy());
    expect(q.queryByText("Capability origin")).toBeNull();
    expect(q.queryByText(/inferred types/i)).toBeNull();
  });

  it("keeps the Git metadata: owner, inventory file, sidecar and the pragma errors", async () => {
    const { container } = renderTab([LOCAL, GIT_META], true);
    const q = within(container);
    // The row flags the unparsed pragma beside the scope name…
    expect(q.getByLabelText("1 pragma parse error")).toBeTruthy();
    expand(q, "prod-web");
    // …and the expanded row says what and where.
    await waitFor(() => expect(q.getByText("infra-platform")).toBeTruthy());
    // The file is named twice since 2.7.2: whose the scope is, and its inventory file.
    expect(q.getAllByText("prod-web.ini").map((n) => n.parentElement!.textContent)).toEqual(["Managed in Git: prod-web.ini", "Inventory fileprod-web.ini"]);
    expect(q.getByText("inventory/prod-web.cronomicon.yaml")).toBeTruthy();
    expect(q.getByText(/unknown directive/)).toBeTruthy();
    expect(q.getByText("line 2")).toBeTruthy();
  });

  it("creates a scope without asking for, or sending, run types", async () => {
    const { container } = renderTab([LOCAL], true);
    const q = within(container);
    fireEvent.click(q.getByRole("button", { name: "+ Add Scope" }));
    // The modal renders in a portal, so query the document.
    const body = within(document.body);
    await waitFor(() => expect(body.getByPlaceholderText("e.g. Edge-Lab")).toBeTruthy());
    expect(body.queryByText(/Supported run types/)).toBeNull();
    expect(body.queryByText(/bash floor/i)).toBeNull();

    fireEvent.change(body.getByPlaceholderText("e.g. Edge-Lab"), { target: { value: "New-Scope" } });
    fireEvent.change(body.getByPlaceholderText(/host1\.internal/), { target: { value: "h1.internal" } });
    fireEvent.click(body.getByRole("button", { name: "Create Scope" }));
    await waitFor(() => expect(posts.some((p) => p.path === "/scopes")).toBe(true));
    const sent = posts.find((p) => p.path === "/scopes")!.body as Record<string, unknown>;
    expect(sent.scope).toBe("New-Scope");
    expect(sent.hosts).toEqual(["h1.internal"]);
    expect("supportedTypes" in sent).toBe(false);
  });
});

// SB — where a scope's runner binding shows up in this view. The components are
// tested on their own (ScopeRunners.test.tsx); what is pinned here is the wiring:
// the column, the expanded-row section, the notice banner and who sees it, and
// the Agencies column no longer calling a general-pool scope "unrestricted".
describe("ScopesTab — runner bindings (SB)", () => {
  const BOUND: ScopeRow = {
    ...GIT,
    boundRunners: [{ runnerId: "r1", name: "runner-dmz-01", registered: false, status: "", eligible: false }],
  };

  it("shows the binding in the Runners column and the expanded row, on a Git scope too", async () => {
    const { container } = renderTab([LOCAL, BOUND], true);
    const q = within(container);
    // Column: the unbound scope says so, the bound one names its runner and warns.
    expect(q.getByText("any eligible")).toBeTruthy();
    expect(q.getByLabelText("No bound runner can claim work")).toBeTruthy();

    expand(q, "prod-web");
    await waitFor(() => expect(container.textContent).toMatch(/No bound runner can claim work right now/));
    // The binding is an operator overlay, so a Git-source scope is editable here.
    expect(q.getByRole("button", { name: "Change…" })).toBeTruthy();
    expect(q.getByRole("button", { name: "replace" })).toBeTruthy();
  });

  // Every scope belongs to an agency since 2.3.0 (Global, when no other). One
  // in none is damage, and says so: it read "general pool" until then, which
  // made a broken row look like a placement.
  it("says a scope in no agency is in none, and that nothing can run it", () => {
    const { container } = renderTab([LOCAL], true);
    const q = within(container);
    const cell = q.getByText("no agency");
    expect(cell.getAttribute("title")).toMatch(/no runner can take this scope's jobs until a global administrator sets its agency/);
    expect(q.queryByText("general pool")).toBeNull();
    expect(q.queryByText("unrestricted")).toBeNull();
  });

  it("shows the retired-pin notices to a caller who may configure the app, and to nobody else", async () => {
    bindingNotices = [
      { id: 1, jobUid: "u1", jobName: "deploy", jobSource: "git", scope: "prod-web", runnerTag: "vlan-dmz", reason: "partial_pins", recordedAt: "t" },
    ];
    const admin = renderTab([LOCAL, GIT], true);
    await waitFor(() => expect(admin.container.textContent).toMatch(/1 job used to be confined to particular runners/));
    cleanup();

    const viewer = renderTab([LOCAL, GIT], false);
    // Give a fetch the chance to land; there must be none to land.
    await new Promise((r) => setTimeout(r, 20));
    expect(viewer.container.textContent).not.toMatch(/used to be confined/);
  });
});

// GC (v2.2.2, gate closing) — an administrator of ONE agency holds configureApp
// and is still refused by the install-wide routes: moving a scope between
// agencies (PUT /scopes/{id}/agency) and the GitLab re-sync. FX-7: those controls
// stay and are disabled with the reason; they are not hidden, because the caller
// holds the permission and the precondition is one they can read about.
describe("ScopesTab — global-administrator controls (GC)", () => {

  // 2.4.2 (question 53): a resync is of one repository, and an administrator
  // of one agency resyncs their own (until then it was Global's only, a global
  // administrator's, and the button was disabled for them).
  it("offers an administrator of one agency the re-sync of their own repository, and leaves the per-scope writes", async () => {
    repoNames = [
      { id: "global", agencyId: "global", agencyName: "Global", canSync: false },
      { id: "repo-fin", agencyId: "ag-fin", agencyName: "Finance", canSync: true },
    ];
    const { container } = renderTab([LOCAL, GIT], true, false);
    const q = within(container);

    const resync = (await waitFor(() => q.getByRole("button", { name: /Re-sync from Finance's repository/ }))) as HTMLButtonElement;
    expect(resync.disabled).toBe(false);
    repoNames = [{ id: "global", agencyId: "global", agencyName: "Global", canSync: true }];

    // The per-scope writes are NOT global: they are judged against the scope's
    // agency by the server, and this view does not guess at that — they stay.
    expect((q.getByRole("button", { name: "+ Add Scope" }) as HTMLButtonElement).disabled).toBe(false);
    expand(q, "edge-lab");
    await waitFor(() => q.getByRole("button", { name: "Delete" }));
    expect((q.getByRole("button", { name: "Delete" }) as HTMLButtonElement).disabled).toBe(false);
  });

  // 2.4.0 I4 (IN-7; question 48) — changing a scope's agency is a global
  // administrator's repair, with a reason; another agency gets a scope by a
  // clone. Anyone else reads the scope's agency and that it does not change.
  const TAX = { id: "ag-tax", name: "Tax" };
  const FIN = { id: "ag-fin", name: "Finance" };
  const selectFor = async (scope: ScopeRow, global: boolean) => {
    const { container } = renderTab([scope], true, global);
    const q = within(container);
    expand(q, scope.scope);
    openSection(q, PLACEMENT);
    return (await waitFor(() => q.getByLabelText(`Agency for ${scope.scope}`))) as HTMLSelectElement;
  };
  const texts = (el: HTMLSelectElement) => Array.from(el.options).map((o) => o.textContent);

  it("shows an agency's administrator the scope's agency, read-only, and that it does not change", async () => {
    agencies = [{ id: "global", name: "Global" }, TAX, FIN];
    const { container } = renderTab([{ ...LOCAL, agencies: [TAX] }], true, false);
    const q = within(container);
    expand(q, "edge-lab");
    openSection(q, PLACEMENT);
    await waitFor(() => expect(q.getByText(/Its agency does not change: another agency gets one by a copy/)).toBeTruthy());
    expect(q.queryByLabelText("Agency for edge-lab")).toBeNull();
    expect(q.getAllByText("Tax").length).toBeGreaterThan(0);
  });

  it("follows the row's canRepair over the global flag", async () => {
    agencies = [{ id: "global", name: "Global" }, TAX, FIN];
    const select = await selectFor({ ...LOCAL, agencies: [TAX], canRepair: true }, false);
    expect(texts(select)).toEqual(["Tax", "Finance"]);
    cleanup();
    const { container } = renderTab([{ ...LOCAL, agencies: [TAX], canRepair: false }], true, true);
    const q = within(container);
    expand(q, "edge-lab");
    openSection(q, PLACEMENT);
    await waitFor(() => expect(q.getByText(/Its agency does not change/)).toBeTruthy());
  });

  it("sends a global administrator's move as a repair, with the reason, after the dialog", async () => {
    agencies = [{ id: "global", name: "Global" }, TAX, FIN];
    const select = await selectFor({ ...LOCAL, agencies: [TAX] }, true);
    fireEvent.change(select, { target: { value: "ag-fin" } });
    expect(puts.some((p) => p.path === "/scopes/{scopeId}/agency")).toBe(false);
    fireEvent.change(await screen.findByLabelText("Reason"), { target: { value: "made in the wrong agency" } });
    fireEvent.click(screen.getByRole("button", { name: "Move to Finance" }));
    await waitFor(() => expect(puts.some((p) => p.path === "/scopes/{scopeId}/agency")).toBe(true));
    expect(puts.find((p) => p.path === "/scopes/{scopeId}/agency")!.body).toEqual({
      agencyId: "ag-fin",
      repair: true,
      reason: "made in the wrong agency",
    });
  });

  it("keeps a global administrator's select usable when the agency catalog cannot be read", async () => {
    agencies = [];
    const select = await selectFor({ ...LOCAL, agencies: [TAX] }, true);
    expect(select.value).toBe("ag-tax");
    expect(select.disabled).toBe(false);
    expect(texts(select)).toEqual(["Tax"]);
  });

  it("asks a global administrator for the one agency of a scope still in several, and says why", async () => {
    agencies = [{ id: "global", name: "Global" }, TAX, FIN];
    const select = await selectFor({ ...LOCAL, agencies: [TAX, FIN] }, true);
    expect(select.value).toBe("");
    expect(texts(select)).toEqual(["Choose its one agency…", "Tax", "Finance"]);
    expect(screen.getByText(/still in several agencies, from before 2\.3\.0/)).toBeTruthy();
  });

  // 2.5.3 CA-1, CA-17: Central is never a target; a scope it still holds shows
  // it as its agency, and every agency to give the scope to.
  it("offers a global administrator every agency, never Global, and shows a scope Global still holds as Global's", async () => {
    agencies = [{ id: "global", name: "Global" }, TAX, FIN];
    const select = await selectFor({ ...LOCAL, agencies: [{ id: "global", name: "Global" }] }, true);
    expect(select.value).toBe("global");
    expect(texts(select)).toEqual(["Tax", "Finance", "Global"]);
    expect(select.disabled).toBe(false);
  });

  it("leaves both enabled for a global administrator", async () => {
    const { container } = renderTab([LOCAL, GIT], true, true);
    const q = within(container);
    const resync = (await waitFor(() => q.getByRole("button", { name: /Re-sync from Global repository/ }))) as HTMLButtonElement;
    expect(resync.disabled).toBe(false);
    expect(resync.title).toBe("");

    expand(q, "edge-lab");
    const select = (await waitFor(() => q.getByLabelText("Agency for edge-lab"))) as HTMLSelectElement;
    expect(select.disabled).toBe(false);
  });
});

// GC-6, and one agency per scope since v2.3.0 (LR-7) — POST /scopes takes
// `agencyIds` with exactly one id. The dialog asks "whose is this?" with the
// creation picker secrets, variables and SSH keys use, keyed on the GLOBAL flag
// for configureApp rather than on `unrestricted`: an administrator of several
// agencies must choose, and a global administrator defaults to Global.
describe("ScopesTab — Add Scope names its agency (GC-6, LR-7)", () => {
  const openAdd = async (global = false) => {
    const { container } = renderTab([LOCAL], true, global);
    fireEvent.click(within(container).getByRole("button", { name: "+ Add Scope" }));
    const body = within(document.body);
    await waitFor(() => expect(body.getByPlaceholderText("e.g. Edge-Lab")).toBeTruthy());
    return body;
  };
  const picker = (body: ReturnType<typeof within>) => body.getByRole("combobox", { name: "Agency" }) as HTMLSelectElement;

  it("asks a non-global administrator for an agency, blocks until one is chosen, and sends it", async () => {
    caps = { configureAppGlobal: false, unrestricted: false };
    agencies = [{ id: "ag-tax", name: "Tax" }, { id: "ag-fin", name: "Finance" }];
    const body = await openAdd();

    // The picker, and a submit button that says what is missing.
    const blocked = (await waitFor(() => body.getByRole("button", { name: "Choose an agency" }))) as HTMLButtonElement;
    expect(blocked.disabled).toBe(true);
    // Global is never offered to someone who is not a global administrator.
    expect(Array.from(picker(body).options).map((o) => o.textContent)).toEqual(["Choose an agency…", "Tax", "Finance"]);

    fireEvent.change(body.getByPlaceholderText("e.g. Edge-Lab"), { target: { value: "Tax-Lab" } });
    fireEvent.change(picker(body), { target: { value: "ag-tax" } });

    fireEvent.click(await waitFor(() => body.getByRole("button", { name: "Create Scope" })));
    await waitFor(() => expect(posts.some((p) => p.path === "/scopes")).toBe(true));
    const sent = posts.find((p) => p.path === "/scopes")!.body as Record<string, unknown>;
    expect(sent.scope).toBe("Tax-Lab");
    expect(sent.agencyIds).toEqual(["ag-tax"]);
  });

  // 2.4.0 (I2) — a scope's name is unique within its agency: Finance may have
  // an edge-lab when Tax has one, and Tax may not have two.
  it("refuses a name the chosen agency already has, and not one another agency has", async () => {
    caps = { configureAppGlobal: false, unrestricted: false };
    agencies = [{ id: "ag-tax", name: "Tax" }, { id: "ag-fin", name: "Finance" }];
    const { container } = renderTab([{ ...LOCAL, agencies: [{ id: "ag-tax", name: "Tax" }] }], true, false);
    fireEvent.click(within(container).getByRole("button", { name: "+ Add Scope" }));
    const body = within(document.body);
    await waitFor(() => expect(body.getByPlaceholderText("e.g. Edge-Lab")).toBeTruthy());
    fireEvent.change(body.getByPlaceholderText("e.g. Edge-Lab"), { target: { value: "edge-lab" } });
    fireEvent.change(await waitFor(() => picker(body)), { target: { value: "ag-tax" } });
    fireEvent.click(await waitFor(() => body.getByRole("button", { name: "Create Scope" })));
    expect(await body.findByText("A scope named 'edge-lab' already exists in this agency.")).toBeTruthy();
    expect(posts.some((p) => p.path === "/scopes")).toBe(false);

    fireEvent.change(picker(body), { target: { value: "ag-fin" } });
    fireEvent.click(body.getByRole("button", { name: "Create Scope" }));
    await waitFor(() => expect(posts.some((p) => p.path === "/scopes")).toBe(true));
  });

  it("keys on the global flag, not on `unrestricted` — a viewer of everything who administers agencies is asked", async () => {
    // The permission-blind trap: `unrestricted` is true for this caller, and the
    // server still requires an agency because no all-agencies grant carries
    // configureApp.
    caps = { configureAppGlobal: false, unrestricted: true };
    agencies = [{ id: "ag-tax", name: "Tax" }, { id: "ag-fin", name: "Finance" }];
    const body = await openAdd();
    await waitFor(() => expect(body.getByRole("button", { name: "Choose an agency" })).toBeTruthy());
    expect(Array.from(picker(body).options).map((o) => o.textContent)).not.toContain("Global");
  });

  // 2.5.3 CA-1, CA-14: Central owns no scope; a global administrator's scope
  // is an agency's, the one there is preselected.
  it("offers a global administrator the agencies, never Global", async () => {
    caps = { configureAppGlobal: true };
    agencies = [{ id: "global", name: "Global" }, { id: "ag-tax", name: "Tax" }];
    const body = await openAdd(true);
    await waitFor(() => expect(picker(body).value).toBe("ag-tax"));
    expect(Array.from(picker(body).options).map((o) => o.textContent)).toEqual(["Tax"]);

    fireEvent.change(body.getByPlaceholderText("e.g. Edge-Lab"), { target: { value: "Shared" } });
    fireEvent.click(body.getByRole("button", { name: "Create Scope" }));
    await waitFor(() => expect(posts.some((p) => p.path === "/scopes")).toBe(true));
    const sent = posts.find((p) => p.path === "/scopes")!.body as Record<string, unknown>;
    // Said outright: the scope is Tax's.
    expect(sent.agencyIds).toEqual(["ag-tax"]);
  });
});

// ST-O (2026-12-15, the owner's Q5): SSH Targets' "Open scope" links here with
// ?scope=<id>; the tab expands that scope once the list is read and tells the
// parent the link is served.
describe("ScopesTab — a scope a link asks for", () => {
  const renderFocused = (focusId: string, onFocused: () => void, loading = false) =>
    render(
      <MemoryRouter>
        <ScopesTab scopes={[LOCAL, GIT]} loading={loading} error={null} refetch={vi.fn()} canEdit={false} globalAdmin={false} focusId={focusId} onFocused={onFocused} />
      </MemoryRouter>,
    );

  it("expands the scope and says the link is served", async () => {
    const onFocused = vi.fn();
    renderFocused(LOCAL.id as string, onFocused);
    await waitFor(() => expect(screen.getByText("host1.internal")).toBeTruthy());
    expect(onFocused).toHaveBeenCalledTimes(1);
  });

  it("waits for the list, and says when the scope is not in it", async () => {
    const onFocused = vi.fn();
    const { rerender } = renderFocused("not-here", onFocused, true);
    expect(onFocused).not.toHaveBeenCalled();
    rerender(
      <MemoryRouter>
        <ScopesTab scopes={[LOCAL, GIT]} loading={false} error={null} refetch={vi.fn()} canEdit={false} globalAdmin={false} focusId="not-here" onFocused={onFocused} />
      </MemoryRouter>,
    );
    await waitFor(() => expect(screen.getByText("That scope is not in this agency's list.")).toBeTruthy());
    expect(onFocused).toHaveBeenCalledTimes(1);
    expect(screen.queryByText("host1.internal")).toBeNull();
  });
});

// The expanded panel (2026-12-15): a summary of the scope's facts, its hosts
// and inventory, then the settings as sections that open on demand. A section
// with a problem is open when the panel is.
describe("ScopesTab — the expanded panel's layout", () => {
  const FIN = { id: "ag-fin", name: "Finance" };
  const runner = (over: object) => ({ runnerId: "r1", name: "fin-agent-1", registered: true, eligible: true, status: "online", ...over });

  // 2.6.2: a scope of hundreds of hosts showed every one.
  it("shows the first 50 hosts and the rest when asked", async () => {
    const hosts = Array.from({ length: 120 }, (_, i) => `node-${String(i).padStart(3, "0")}.internal`);
    const { container } = renderTab([{ ...LOCAL, hosts, agencies: [FIN], hostCount: 120 }], true);
    const q = within(container);
    expand(q, "edge-lab");
    await waitFor(() => expect(q.getByText("node-049.internal")).toBeTruthy());
    expect(q.queryByText("node-050.internal")).toBeNull();
    fireEvent.click(q.getByRole("button", { name: "Show all 120" }));
    expect(q.getByText("node-119.internal")).toBeTruthy();
    fireEvent.click(q.getByRole("button", { name: "Show the first 50" }));
    expect(q.queryByText("node-050.internal")).toBeNull();
  });

  it("summarizes the scope, shows its hosts, and keeps the settings closed until asked", async () => {
    const { container } = renderTab([{ ...LOCAL, agencies: [FIN], hostCount: 1 }], true);
    const q = within(container);
    expand(q, "edge-lab");
    await waitFor(() => expect(q.getByText("host1.internal")).toBeTruthy());
    // 2.6.2: the inventory is a section that opens on demand, with the settings.
    const inventory = q.getByRole("button", { name: /^Inventory/ });
    expect(inventory.getAttribute("aria-expanded")).toBe("false");
    // It has none, and says so in place of what it would hold.
    expect(inventory.parentElement!.textContent).toMatch(/None/);
    // The summary: the agency, where it runs, how it logs in, and the way to bind runners.
    expect(q.getByText("Any runner of Finance")).toBeTruthy();
    expect(q.queryByText(/can take its jobs/)).toBeNull(); // unbound: the row does not say which are up
    expect(q.getByText("Keys")).toBeTruthy();
    expect(q.getByRole("button", { name: "Bind runners…" })).toBeTruthy();
    expect(q.getByText("host1.internal")).toBeTruthy();
    // The settings are closed, each header saying its state.
    const placement = q.getByRole("button", { name: PLACEMENT });
// What opens comes last, in one order: Inventory, Placement, SSH logins.
    const named = /(Inventory|Placement|SSH logins)/;
    const heads = q.getAllByRole("button").filter((b) => b.hasAttribute("aria-expanded") && named.test(b.textContent ?? ""));
    expect(heads.map((b) => (b.textContent ?? "").match(named)![0])).toEqual(["Inventory", "Placement", "SSH logins"]);
        expect(placement.getAttribute("aria-expanded")).toBe("false");
    expect(placement.parentElement!.textContent).toMatch(/Not bound to named runners/);
    expect(q.getByRole("button", { name: SSH_SECTION }).getAttribute("aria-expanded")).toBe("false");
    expect(q.queryByLabelText("Agency for edge-lab")).toBeNull();
    expect(q.queryByText(/No runner is named for this scope/)).toBeNull();
    // Opened, the explanation and the controls are there.
    fireEvent.click(placement);
    expect(q.getByLabelText("Agency for edge-lab")).toBeTruthy();
    expect(q.getByText(/No runner is named for this scope/)).toBeTruthy();
    // One way to bind: the summary's, not a second button in the section.
    expect(q.getAllByRole("button", { name: "Bind runners…" })).toHaveLength(1);
  });

  // 2.7.2: the page went down when the document arrived (a hook under an early
  // return), and every test above answers with one that never gets that far.
  it("opens the inventory of a scope built in the app, with its actions", async () => {
    inventory = { editable: true, hasInventory: true, raw: "[web]\nhost1.internal", parseStatus: "ok", projection: { groups: [{ name: "web", hosts: ["host1.internal"] }], hosts: [] } };
    try {
      const { container } = renderTab([{ ...LOCAL, agencies: [FIN], hostCount: 1, hasInventory: true }], true);
      const q = within(container);
      expand(q, "edge-lab");
      fireEvent.click(await waitFor(() => q.getByRole("button", { name: /^Inventory/ })));
      expect(await q.findByRole("button", { name: "Upload…" })).toBeTruthy();
      expect(q.getByRole("button", { name: "Import as SSH targets" })).toBeTruthy();
      expect(q.getByLabelText("Inventory file to upload")).toBeTruthy();
    } finally {
      inventory = NO_INVENTORY;
    }
  });

  it("does not fold the inventory over text being edited, and its heading follows what was read", async () => {
    inventory = { editable: true, hasInventory: true, raw: "[web]\nhost1.internal", parseStatus: "ok", projection: { groups: [], hosts: [] } };
    try {
      // The list's row is older than the document: it says there is none.
      const { container } = renderTab([{ ...LOCAL, agencies: [FIN], hostCount: 1, hasInventory: false }], true);
      const q = within(container);
      expand(q, "edge-lab");
      const heading = () => q.getByRole("button", { name: /^Inventory/ });
      await waitFor(heading);
      expect(heading().parentElement!.textContent).toMatch(/None/);
      fireEvent.click(heading());
      await q.findByRole("button", { name: "Upload…" });
      await waitFor(() => expect(heading().parentElement!.textContent).not.toMatch(/None/));

      const bar = q.getByRole("button", { name: "Upload…" }).parentElement!;
      fireEvent.click(within(bar).getByRole("button", { name: "Edit" }));
      const box = q.getByPlaceholderText(/ansible_host=/) as HTMLTextAreaElement;
      fireEvent.change(box, { target: { value: "[web]\nhost2.internal" } });
      fireEvent.click(heading());
      expect((q.getByPlaceholderText(/ansible_host=/) as HTMLTextAreaElement).value).toBe("[web]\nhost2.internal");
      // Cancelled, it folds again.
      fireEvent.click(within(box.parentElement!).getByRole("button", { name: "Cancel" }));
      fireEvent.click(heading());
      expect(heading().getAttribute("aria-expanded")).toBe("false");
    } finally {
      inventory = NO_INVENTORY;
    }
  });

  it("opens Placement by itself when no bound runner can claim work, or the scope is in several agencies", async () => {
    const stuck = { ...LOCAL, agencies: [FIN], boundRunners: [runner({ status: "offline" })] as never };
    const { container } = renderTab([stuck], true);
    const q = within(container);
    expand(q, "edge-lab");
    const placement = await waitFor(() => q.getByRole("button", { name: PLACEMENT }));
    expect(placement.getAttribute("aria-expanded")).toBe("true");
    // The strip says it in the warning colour, naming the runner and its state;
    // the section's folded heading says it too.
    expect(q.getByText("No bound runner can take its jobs")).toBeTruthy();
    expect(q.getByText(/\(offline\)/)).toBeTruthy();
    expect(q.getByText(/No bound runner can claim work right now/)).toBeTruthy();
    expect(q.getByRole("button", { name: "Change…" })).toBeTruthy();
    fireEvent.click(placement);
    expect(placement.parentElement!.textContent).toMatch(/1 bound, none can claim work/);
    cleanup();
    localStorage.clear();
    resetSectionChoicesForTests();

    const healthy = renderTab([{ ...LOCAL, agencies: [FIN], boundRunners: [runner({})] as never }], true);
    const h = within(healthy.container);
    expand(h, "edge-lab");
    const closed = await waitFor(() => h.getByRole("button", { name: PLACEMENT }));
    expect(closed.getAttribute("aria-expanded")).toBe("false");
    expect(closed.parentElement!.textContent).toMatch(/1 bound runner▶$/);
    expect(h.getByText("Its runner is connected")).toBeTruthy();
    cleanup();

    const several = renderTab([{ ...LOCAL, agencies: [FIN, { id: "ag-tax", name: "Tax" }] }], true);
    const m = within(several.container);
    expand(m, "edge-lab");
    await waitFor(() => expect(m.getByText(/still in several agencies, from before 2\.3\.0/)).toBeTruthy());
  });

  it("opens the runner dialog from the summary", async () => {
    const { container } = renderTab([{ ...LOCAL, agencies: [FIN] }], true);
    const q = within(container);
    expand(q, "edge-lab");
    fireEvent.click(await waitFor(() => q.getByRole("button", { name: "Bind runners…" })));
    expect(await screen.findByText("Runners for edge-lab")).toBeTruthy();
  });
});

// 2.7.1 SR: the editor shows the name read-only and tells the server which
// name it was opened on, so a save after someone else renamed the scope is
// refused (409 renamed_since_read) and not a rename back.
describe("ScopesTab — the editor says which name it opened on", () => {
  const openEditor = async () => {
    const { container } = renderTab([LOCAL], true);
    const q = within(container);
    expand(q, "edge-lab");
    fireEvent.click(await q.findByRole("button", { name: "Edit" }));
    return (await screen.findByDisplayValue("edge-lab")) as HTMLInputElement;
  };

  it("shows the name read-only and sends nameAsRead with the edit", async () => {
    const name = await openEditor();
    expect(name.readOnly || name.disabled).toBe(true);
    expect(screen.getByText(/To change the name, use Rename…/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(patches).toHaveLength(1));
    expect(patches[0].path).toBe("/scopes/{scopeId}");
    expect(patches[0].body).toMatchObject({ scope: "edge-lab", nameAsRead: "edge-lab" });
  });

  it("shows the refusal of a save made after someone else's rename", async () => {
    await openEditor();
    patchAnswer = { error: { code: "renamed_since_read", message: 'the scope has been renamed to "edge" since it was opened; open it again' } };
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    expect(await screen.findByText(/has been renamed to "edge" since it was opened; open it again/)).toBeTruthy();
    // The form stays open on what was typed.
    expect(screen.getByRole("button", { name: "Save Changes" })).toBeTruthy();
  });
});
