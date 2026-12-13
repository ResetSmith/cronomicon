// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";

// Settings → Repositories (2.4.0 R8; question 47). Each agency's repository,
// Global's included: an agency's administrator sees their own, and connects
// one when their agency has none; the Test says whether the repository
// answers (a token that can read is enough since 2.6.0); a save the server refuses
// says why. A global administrator also gets the allowed hosts.

let repos: unknown[] = [];
let problems: unknown[] = [];
let general: Record<string, unknown> = {};
let outside: unknown[] = [];
const outsideAsked: unknown[] = [];
let testAnswer: unknown = {};
let putAnswer: { data?: unknown; error?: unknown; response: { status: number } } = { data: {}, response: { status: 200 } };
const puts: { path: string; body: unknown }[] = [];

const ACCESS = {
  grants: [{ role: "admin", allScopes: false, agencyId: "ag-fin", agencyName: "Finance", scopes: [], permissions: ["configureApp"], groups: [], origin: "group" }],
};

vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string, opts?: unknown) => {
        if (path === "/git-repos") return { data: { items: repos } };
        if (path === "/agencies") return { data: [{ id: "global", name: "Global" }, { id: "ag-fin", name: "Finance" }] };
        if (path === "/git-repos/{repoId}/problems") return { data: { repoId: "x", items: problems } };
        if (path === "/settings/general") return { data: general };
        if (path === "/settings/git-allowed-hosts/outside") {
          outsideAsked.push((opts as { params?: { query?: { host?: string[] } } } | undefined)?.params?.query?.host);
          return { data: { items: outside } };
        }
        return { data: [] };
      }),
      PUT: vi.fn(async (path: string, opts: { body: unknown }) => {
        puts.push({ path, body: opts.body });
        return putAnswer;
      }),
      POST: vi.fn(async (path: string) => {
        if (path === "/agencies/{agencyId}/git-repo/test") return { data: testAnswer };
        return { data: {} };
      }),
    } as unknown as typeof actual.api,
  };
});
vi.mock("../../api/access", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/access")>();
  return { ...actual, fetchMyAccess: vi.fn(async () => ACCESS) };
});

import { RepositoriesSection } from "./Repositories";

beforeEach(() => {
  repos = [];
  problems = [];
  general = { appName: "Cronomicon", gitAllowedHosts: ["gitlab.example.org"], gitAllowedHostsEnforced: true };
  outside = [];
  outsideAsked.length = 0;
  puts.length = 0;
  testAnswer = {};
  putAnswer = { data: {}, response: { status: 200 } };
});
afterEach(cleanup);

const finRepo = {
  id: "repo-fin", agencyId: "ag-fin", agencyName: "Finance", repoUrl: "https://gitlab.example.org/fin/defs.git", writeBranch: "main",
  supplies: { jobs: 2, workflows: 1, scripts: 3, schedules: 0, scopes: 1 },
  tokenExpiryNotifyDays: 30,
};

describe("Settings → Repositories", () => {
  it("shows a file the sync left out because the app holds its name, in the server's words (2.6.0 DS5)", async () => {
    repos = [{ ...finRepo, lastStatus: "success" }];
    // The row as `git_sync_problems` holds it (gitlab/sync.go, heldByApp).
    problems = [{
      path: "jobs/nightly.yaml", kind: "job", severity: "error",
      message: 'the job name "nightly" is held by a job built in the app, so this file was not synced. Change the name in this file, or delete the app\'s job and purge it from the recycle bin (a deleted one holds its name until it is purged, and a job built in the app cannot be renamed)',
      firstSeen: "2026-12-12T08:00:00Z",
    }];
    render(<RepositoriesSection isGlobal={false} />);
    await waitFor(() => expect(screen.getByText(/1 problem at its last sync \(1 error\)/)).toBeTruthy());
    expect(screen.getByText("jobs/nightly.yaml")).toBeTruthy();
    const row = screen.getByText("jobs/nightly.yaml").closest("li")!;
    expect(row.textContent).toMatch(/error \(job\): the job name "nightly" is held by a job built in the app, so this file was not synced\./);
    expect(row.textContent).toMatch(/Change the name in this file, or delete the app's job and purge it from the recycle bin/);
  });

  it("shows an agency administrator their repository, and the Test says whether it answers (nothing of pushing since 2.6.0)", async () => {
    repos = [finRepo];
    testAnswer = { ok: true, branch: "main", branchFound: true, branches: ["main"] };
    render(<RepositoriesSection isGlobal={false} />);
    await waitFor(() => expect(screen.getByText("Finance's repository")).toBeTruthy());
    expect(screen.queryByText("Allowed hosts")).toBeNull();
    // Its own webhook URL, and the test.
    fireEvent.click(screen.getByText("Edit"));
    expect((screen.getByDisplayValue(/\/api\/v1\/webhooks\/gitlab\/repo-fin$/) as HTMLInputElement).readOnly).toBe(true);
    fireEvent.click(screen.getByText("Test"));
    await waitFor(() => expect(screen.getByText(/The repository answered; branch main is there\./)).toBeTruthy());
    expect(screen.queryByText(/may push/)).toBeNull();
    expect(screen.getByText(/Read access is enough/)).toBeTruthy();
    expect(screen.queryByLabelText("Bot Name")).toBeNull();
  });

  it("says why a save is refused", async () => {
    repos = [finRepo];
    putAnswer = { error: { code: "connection_failed", message: "the repository did not answer with this connection: dial tcp: connection refused" }, response: { status: 422 } };
    render(<RepositoriesSection isGlobal={false} />);
    await waitFor(() => expect(screen.getByText("Edit")).toBeTruthy());
    fireEvent.click(screen.getByText("Edit"));
    fireEvent.click(screen.getByText("Save"));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toMatch(/did not answer/));
    // The webhook is sent: a write replaces every field, and one left out is off.
    expect(puts[0].path).toBe("/agencies/{agencyId}/git-repo");
    expect((puts[0].body as { webhookEnabled?: boolean }).webhookEnabled).toBe(true);
    // And the token-expiry warning it has: left out, the server would reset it (R8 review).
    expect((puts[0].body as { tokenExpiryNotifyDays?: number }).tokenExpiryNotifyDays).toBe(30);
  });

  it("offers an agency with no repository its Connect, and a global administrator the allowed hosts", async () => {
    repos = [];
    render(<RepositoriesSection isGlobal={true} />);
    await waitFor(() => expect(screen.getByText("Finance's repository")).toBeTruthy());
    expect(screen.getAllByText(/No repository is connected/).length).toBe(1);
    expect(screen.getAllByText("Connect").length).toBe(1);
    // 2.5.3 CA-6, CA-15: Central has no repository to connect.
    expect(screen.queryByText("Global's repository")).toBeNull();
    await waitFor(() => expect(screen.getByText("Allowed hosts")).toBeTruthy());
    expect((screen.getByLabelText("Allowed hosts") as HTMLTextAreaElement).value).toBe("gitlab.example.org");
  });

  // 2.5.6 ON-4: what is on screen is the last action's answer. The owner saw
  // "no host is allowed" under a green Test after the host had been listed.
  it("shows only the last action's answer: a passing Test clears a refused save, and a save clears the Test", async () => {
    repos = [finRepo];
    putAnswer = { error: { code: "repo_url_not_allowed", message: "no host is allowed for an agency's repository yet" }, response: { status: 422 } };
    testAnswer = { ok: true, branch: "main", branchFound: true, branches: ["main"] };
    render(<RepositoriesSection isGlobal={false} />);
    await waitFor(() => expect(screen.getByText("Edit")).toBeTruthy());
    fireEvent.click(screen.getByText("Edit"));
    fireEvent.click(screen.getByText("Save"));
    await waitFor(() => expect(screen.getByText(/no host is allowed/)).toBeTruthy());

    fireEvent.click(screen.getByText("Test"));
    await waitFor(() => expect(screen.getByText(/The repository answered; branch main is there\./)).toBeTruthy());
    expect(screen.queryByText(/no host is allowed/)).toBeNull();

    putAnswer = { data: {}, response: { status: 200 } };
    fireEvent.click(screen.getByText("Save"));
    await waitFor(() => expect(screen.getByText("Saved.")).toBeTruthy());
    expect(screen.queryByText(/The repository answered/)).toBeNull();
  });

});

// 2.5.6 ON-5, ON-6 and question 221.
describe("Settings → Repositories → the allowed hosts switch", () => {
  it("lets a global administrator switch the list off, says what that gives up, and saves it", async () => {
    render(<RepositoriesSection isGlobal />);
    const box = (await screen.findByLabelText("Allow only the listed hosts")) as HTMLInputElement;
    await waitFor(() => expect(box.disabled).toBe(false));
    expect(box.checked).toBe(true);
    fireEvent.click(box);
    expect(screen.getByText(/any host this server can reach/)).toBeTruthy();
    fireEvent.click(screen.getAllByText("Save").at(-1)!);
    await waitFor(() => expect(puts.some((p) => p.path === "/settings/general")).toBe(true));
    const body = puts.find((p) => p.path === "/settings/general")!.body as { gitAllowedHostsEnforced?: boolean; gitAllowedHosts?: string[] };
    expect(body.gitAllowedHostsEnforced).toBe(false);
    expect(body.gitAllowedHosts).toEqual(["gitlab.example.org"]);
  });

  it("says which repositories a list would stop syncing, asking the server about the list on screen", async () => {
    general = { ...general, gitAllowedHostsEnforced: false };
    outside = [{ repoId: "repo-gto", agencyId: "ag-gto", agencyName: "GTO", repoUrl: "https://siggitlab.state.nv.us/gto.git", host: "siggitlab.state.nv.us" }];
    render(<RepositoriesSection isGlobal />);
    const box = (await screen.findByLabelText("Allow only the listed hosts")) as HTMLInputElement;
    await waitFor(() => expect(box.disabled).toBe(false));
    // Off: nothing is asked, nothing is said about stopping.
    expect(box.checked).toBe(false);
    expect(screen.queryByText(/stops this repository/)).toBeNull();
    // Turned on: the server is asked about the list as it is on screen.
    fireEvent.click(box);
    expect(await screen.findByText(/Saving this stops this repository from syncing until its host is listed: GTO's \(siggitlab\.state\.nv\.us\)/)).toBeTruthy();
    expect(outsideAsked.at(-1)).toEqual(["gitlab.example.org"]);
  });

  it("shows an agency's administrator the allowed hosts beside the repository URL, and 'any host' while the list is off", async () => {
    repos = [finRepo];
    render(<RepositoriesSection isGlobal={false} />);
    await waitFor(() => expect(screen.getByText("Edit")).toBeTruthy());
    fireEvent.click(screen.getByText("Edit"));
    expect(await screen.findByText("Allowed hosts: gitlab.example.org.")).toBeTruthy();
    expect(screen.queryByLabelText("Allow only the listed hosts")).toBeNull();
    cleanup();

    general = { ...general, gitAllowedHostsEnforced: false };
    render(<RepositoriesSection isGlobal={false} />);
    await waitFor(() => expect(screen.getByText("Edit")).toBeTruthy());
    fireEvent.click(screen.getByText("Edit"));
    expect(await screen.findByText(/Any host: the allowed hosts list is off/)).toBeTruthy();
  });
});

// 2.6.1 HO-17 (question 298): a repository records whose it is, GitHub's or
// GitLab's, which decides its webhook's address and how its secret is set.
describe("Settings → Repositories: the repository's host (2.6.1)", () => {
  it("pre-fills the host from the address while connecting, until someone picks it", async () => {
    repos = [];
    render(<RepositoriesSection isGlobal={true} />);
    await waitFor(() => expect(screen.getByText("Connect")).toBeTruthy());
    const host = screen.getByLabelText("Host") as HTMLSelectElement;
    expect(host.value).toBe("gitlab");
    fireEvent.change(screen.getByLabelText("Repository URL"), { target: { value: "https://github.com/fin/defs.git" } });
    expect(host.value).toBe("github");
    fireEvent.change(screen.getByLabelText("Repository URL"), { target: { value: "https://git.example.org/fin/defs.git" } });
    expect(host.value).toBe("gitlab");
    // A GitHub Enterprise host is picked by hand, and the address no longer moves it.
    fireEvent.change(host, { target: { value: "github" } });
    fireEvent.change(screen.getByLabelText("Repository URL"), { target: { value: "https://ghe.example.org/fin/defs.git" } });
    expect(host.value).toBe("github");
    fireEvent.click(screen.getByText("Connect"));
    await waitFor(() => expect(puts.length).toBe(1));
    expect((puts[0].body as { kind?: string }).kind).toBe("github");
  });

  it("shows a GitHub repository its GitHub webhook address, the push event alone, and rotates without asking GitLab", async () => {
    const { api } = await import("../../api/client");
    repos = [{ ...finRepo, repoUrl: "https://github.com/fin/defs.git", kind: "github" }];
    render(<RepositoriesSection isGlobal={false} />);
    await waitFor(() => expect(screen.getByText("Edit")).toBeTruthy());
    fireEvent.click(screen.getByText("Edit"));
    expect((screen.getByLabelText("Webhook URL") as HTMLInputElement).value).toMatch(/\/api\/v1\/webhooks\/github\/repo-fin$/);
    expect(screen.getByText(/add it in GitHub → Settings → Webhooks/)).toBeTruthy();
    expect(screen.getByText("Push")).toBeTruthy();
    expect(screen.queryByText("Merge request")).toBeNull();
    expect(screen.getByText(/type it into the hook's Secret at GitHub/)).toBeTruthy();
    fireEvent.click(screen.getByText("Rotate secret"));
    await waitFor(() =>
      expect(vi.mocked(api.POST)).toHaveBeenCalledWith(
        "/agencies/{agencyId}/git-repo/webhook-secret/rotate",
        expect.objectContaining({ body: { updateGitlab: false } }),
      ),
    );
  });

  it("keeps a GitLab repository's GitLab address, and says the hook moves when the host is changed", async () => {
    repos = [{ ...finRepo, kind: "gitlab" }];
    render(<RepositoriesSection isGlobal={false} />);
    await waitFor(() => expect(screen.getByText("Edit")).toBeTruthy());
    fireEvent.click(screen.getByText("Edit"));
    expect((screen.getByLabelText("Webhook URL") as HTMLInputElement).value).toMatch(/\/api\/v1\/webhooks\/gitlab\/repo-fin$/);
    expect(screen.getByText("Merge request")).toBeTruthy();
    expect(screen.queryByText(/its deliveries come to another address/)).toBeNull();
    fireEvent.change(screen.getByLabelText("Host"), { target: { value: "github" } });
    expect(screen.getByText(/its deliveries come to another address/)).toBeTruthy();
  });
});

// A repository is connected with no webhook secret (2.6.1): its webhook
// refuses every delivery until Rotate secret makes one, and the card says so.
describe("Settings → Repositories: a repository with no webhook secret", () => {
  it("says the webhook refuses every delivery until a secret is made, and stops saying it once one is", async () => {
    repos = [{ ...finRepo, kind: "github", repoUrl: "https://github.com/fin/defs.git", webhookEnabled: true, webhookSecretSet: false }];
    render(<RepositoriesSection isGlobal={false} />);
    await waitFor(() => expect(screen.getByText(/No webhook secret yet: every delivery to its webhook is refused/)).toBeTruthy());
    expect(screen.getByText(/give the secret to the hook at GitHub/)).toBeTruthy();
    fireEvent.click(screen.getByText("Edit"));
    expect(screen.getByText(/None yet: deliveries are refused/)).toBeTruthy();
    const { api } = await import("../../api/client");
    vi.mocked(api.POST).mockResolvedValueOnce({ data: { secret: "s3cret-value" } } as never);
    fireEvent.click(screen.getByText("Rotate secret"));
    await waitFor(() => expect(screen.getByText("s3cret-value")).toBeTruthy());
    expect(screen.queryByText(/No webhook secret yet/)).toBeNull();
  });

  it("says nothing of it when the repository has a secret, or its webhook is off", async () => {
    repos = [
      { ...finRepo, webhookEnabled: true, webhookSecretSet: true },
      { ...finRepo, id: "repo-tax", agencyId: "ag-tax", agencyName: "Tax", webhookEnabled: false, webhookSecretSet: false },
    ];
    render(<RepositoriesSection isGlobal={false} />);
    await waitFor(() => expect(screen.getByText("Finance's repository")).toBeTruthy());
    expect(screen.queryByText(/No webhook secret yet/)).toBeNull();
  });
});

// The review of HO6, finding 1: a GitLab repository connected with a token
// that may only read cannot have its hook updated, and the rotation that asks
// for it fails before any secret is made. The form offers the rotation that
// leaves the hook to be set by hand, and says where to set it.
describe("Settings → Repositories: rotating with a token that may only read", () => {
  it("offers to rotate and set the hook by hand when GitLab's hook cannot be updated", async () => {
    const { api } = await import("../../api/client");
    repos = [{ ...finRepo, kind: "gitlab", webhookEnabled: true, webhookSecretSet: false }];
    render(<RepositoriesSection isGlobal={false} />);
    await waitFor(() => expect(screen.getByText("Edit")).toBeTruthy());
    fireEvent.click(screen.getByText("Edit"));
    vi.mocked(api.POST).mockResolvedValueOnce({ error: { code: "service_unavailable", message: "gitlab unreachable: api returned status 403" } } as never);
    fireEvent.click(screen.getByText("Rotate secret"));
    await waitFor(() => expect(screen.getByText("Rotate, and set it in GitLab by hand")).toBeTruthy());
    expect(screen.getByRole("alert").textContent).toMatch(/status 403/);
    expect(vi.mocked(api.POST)).toHaveBeenLastCalledWith(
      "/agencies/{agencyId}/git-repo/webhook-secret/rotate",
      expect.objectContaining({ body: { updateGitlab: true } }),
    );
    vi.mocked(api.POST).mockResolvedValueOnce({ data: { secret: "by-hand-secret", gitlabUpdated: false } } as never);
    fireEvent.click(screen.getByText("Rotate, and set it in GitLab by hand"));
    await waitFor(() => expect(screen.getByText("by-hand-secret")).toBeTruthy());
    expect(vi.mocked(api.POST)).toHaveBeenLastCalledWith(
      "/agencies/{agencyId}/git-repo/webhook-secret/rotate",
      expect.objectContaining({ body: { updateGitlab: false } }),
    );
    expect(screen.getByText(/put it in the hook's Secret token in GitLab → Settings → Webhooks/)).toBeTruthy();
    expect(screen.queryByText("Rotate, and set it in GitLab by hand")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
