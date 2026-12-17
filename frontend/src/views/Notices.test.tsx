// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// LR-85 — one inbox. What the page owes: every notice the server returned
// (it has already filtered them to the agencies the caller administers), under
// its agency with Global's first; what each is and where its remedy is made;
// and a dismissal that goes to the server and says it does not fix anything.

let NOTICES: unknown[] = [];
const posts: { path: string; body: unknown }[] = [];
let dismissError: unknown = null;

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => (path === "/notices" ? { data: NOTICES } : { data: [] })),
      POST: vi.fn(async (path: string, init?: { body?: unknown }) => {
        posts.push({ path, body: init?.body });
        if (dismissError) return { error: dismissError };
        NOTICES = NOTICES.filter((n) => !(init?.body as { ids: string[] }).ids.includes((n as { id: string }).id));
        return { data: {} };
      }),
    } as unknown as typeof actual.api,
  };
});

import { Notices } from "./Notices";

const notice = (id: string, kind: string, agencyId: string, agencyName: string, detail: string) => ({
  id, kind, agencyId, agencyName, subject: id, detail, firstSeenAt: "2026-10-07T00:00:00Z", lastSeenAt: "2026-10-07T00:00:00Z",
});

beforeEach(() => {
  posts.length = 0;
  dismissError = null;
  NOTICES = [
    notice("n-tax", "target_host_outside_scope", "ag-tax", "Tax", "The job nightly names host db9, which is not in scope tax-hosts."),
    notice("n-legacy", "legacy_placement", "global", "Global", "The runner legacy serves Finance, Tax and is owned by Global."),
    notice("n-new", "a_kind_from_a_later_release", "global", "Global", "Something this client has never heard of."),
  ];
});
afterEach(cleanup);

const open = () =>
  render(
    <MemoryRouter>
      <Notices />
    </MemoryRouter>,
  );

describe("Notices (LR-85)", () => {
  it("groups notices by agency, Global first, and says what each is and where to act", async () => {
    open();
    const sections = await waitFor(() => {
      const s = screen.getAllByRole("region");
      expect(s).toHaveLength(2);
      return s;
    });
    expect(sections.map((s) => s.getAttribute("aria-label"))).toEqual(["Notices for Global", "Notices for Tax"]);

    const global = within(sections[0]);
    expect(global.getByText("A runner that serves agencies it is not owned by")).toBeTruthy();
    expect(global.getByText(/The runner legacy serves Finance, Tax/)).toBeTruthy();
    expect((global.getByRole("link", { name: "Open Runners" }) as HTMLAnchorElement).getAttribute("href")).toBe("/runners");
    // A kind this client does not know is shown by its detail, never dropped.
    expect(global.getByText("Notice")).toBeTruthy();
    expect(global.getByText("Something this client has never heard of.")).toBeTruthy();

    const tax = within(sections[1]);
    expect(tax.getByText("A job's target host is not one of its scope's hosts")).toBeTruthy();
    expect((tax.getByRole("link", { name: "Open Jobs" }) as HTMLAnchorElement).getAttribute("href")).toBe("/jobs");
  });

  it("dismisses through the server, one notice, and says it fixes nothing", async () => {
    open();
    const row = (await screen.findByText(/The job nightly names host db9/)).closest("div")!.parentElement!.parentElement!;
    // Each Dismiss says which notice it is for: three buttons with one name are
    // indistinguishable to a screen reader.
    const btn = within(row).getByRole("button", { name: "Dismiss: A job's target host is not one of its scope's hosts, Tax" }) as HTMLButtonElement;
    expect(btn.title).toMatch(/does not fix the condition, and it comes back if the condition does/);
    fireEvent.click(btn);
    await waitFor(() => expect(posts).toHaveLength(1));
    expect(posts[0]).toEqual({ path: "/notices/dismiss", body: { ids: ["n-tax"] } });
    await waitFor(() => expect(screen.queryByText(/The job nightly names host db9/)).toBeNull());
    // The others are untouched.
    expect(screen.getByText(/The runner legacy serves Finance, Tax/)).toBeTruthy();
  });

  it("shows the server's refusal and keeps the notice", async () => {
    dismissError = { code: "forbidden", message: "you do not administer the agency this notice belongs to" };
    open();
    fireEvent.click((await screen.findAllByRole("button", { name: /^Dismiss: / }))[0]);
    expect(await screen.findByText(/you do not administer the agency this notice belongs to/)).toBeTruthy();
    expect(screen.getAllByRole("button", { name: /^Dismiss: / })).toHaveLength(3);
  });

  // 2.5.0 C6a: a copied identity file, under the runner's owner, with the
  // remedy the server writes and the way to the Runners view.
  it("names a copied identity file and keeps the remedy the server gives", async () => {
    NOTICES = [
      notice("n-copy", "runner_identity_shared", "ag-fin", "Finance",
        "Runner copied (id r1) is being polled by 2 agent processes at once (seen from 10.0.0.4, 10.0.0.5): ... delete its identity file (identity.json in its state directory), and enrol it ..."),
    ];
    open();
    const section = within(await screen.findByRole("region", { name: "Notices for Finance" }));
    expect(section.getByText("Two agent processes share one runner's identity")).toBeTruthy();
    expect(section.getByText(/seen from 10\.0\.0\.4, 10\.0\.0\.5/)).toBeTruthy();
    expect(section.getByText(/delete its identity file/)).toBeTruthy();
    expect((section.getByRole("link", { name: "Open Runners" }) as HTMLAnchorElement).getAttribute("href")).toBe("/runners");
  });

  it("says so when nothing needs attention", async () => {
    NOTICES = [];
    open();
    expect(await screen.findByText(/Nothing needs attention/)).toBeTruthy();
  });

  // 2.5.3: the kinds this release raises have a title, and central_holds_work
  // (one finding per kind Central still holds, CA-17) links to the page where
  // that kind is moved out or deleted.
  it("names 2.5.3's kinds, and sends each of Central's held kinds to its own page", async () => {
    const held = (id: string, kind: string) => ({ ...notice(id, "central_holds_work", "global", "Central", "Central still holds " + kind), subject: "central:" + kind });
    NOTICES = [
      held("h-job", "job"),
      held("h-host", "host"),
      held("h-repo", "repository"),
      notice("lr", "local_runner_unassigned", "global", "Central", "The local runner belongs to no agency."),
      notice("cal", "calendar_update_available", "ag-tax", "Tax", "holidays has an update from Central."),
      notice("old", "global_job_on_agency_scope", "global", "Central", "A notice from before 2.5.3."),
    ];
    open();
    await screen.findByText("Central still holds job");
    // The row: the text block's parent, which also holds the row's buttons.
    const rowOf = (detail: string) => screen.getByText(detail).parentElement!.parentElement as HTMLElement;
    const link = (detail: string) => within(rowOf(detail)).getByRole("link");
    expect(within(rowOf("Central still holds job")).getByText("The administration still holds work that no longer runs")).toBeTruthy();
    expect(link("Central still holds job").getAttribute("href")).toBe("/jobs");
    expect(link("Central still holds host").getAttribute("href")).toBe("/settings?tab=targets");
    expect(link("Central still holds repository").getAttribute("href")).toBe("/settings?tab=repositories");
    expect(within(rowOf("The local runner belongs to no agency.")).getByText("The local runner belongs to no agency and is off")).toBeTruthy();
    expect(link("holidays has an update from Central.").getAttribute("href")).toBe("/schedules?tab=calendars");
    // A retired kind has no title of its own any more.
    expect(within(rowOf("A notice from before 2.5.3.")).getByText("Notice")).toBeTruthy();
  });

  // 2.6.2: several notices of one kind in one agency are said once, counted,
  // and listed behind a disclosure; each keeps its own Dismiss.
  describe("notices of one kind together (2.6.2)", () => {
    const host = (h: string) => notice(`h-${h}`, "global_host_record", "ag-a", "Alpha", `The host ${h} has a host record only Global has.`);
    beforeEach(() => {
      NOTICES = [host("db-01"), notice("n-repo", "agency_no_repository", "ag-a", "Alpha", "Alpha has no repository."), host("lb-01"), host("web-01")];
    });

    it("says the condition once, counts it, and shows the first until opened", async () => {
      open();
      const section = within(await screen.findByRole("region", { name: "Notices for Alpha" }));
      const bundle = within(section.getByTestId("notice-bundle"));
      expect(bundle.getAllByText("3 hosts").length).toBeGreaterThan(0);
      expect(bundle.getByText(/The host db-01 has/)).toBeTruthy();
      expect(bundle.queryByText(/The host lb-01 has/)).toBeNull();
      // The single notice of another kind is as it was, and after the bundle
      // only because its kind came second.
      expect(section.getByText("Alpha has no repository.")).toBeTruthy();
      expect(section.queryAllByTestId("notice-bundle")).toHaveLength(1);

      fireEvent.click(bundle.getByRole("button", { name: /Show all 3/ }));
      expect(bundle.getByText(/The host lb-01 has/)).toBeTruthy();
      expect(bundle.getByText(/The host web-01 has/)).toBeTruthy();
      expect(bundle.getAllByText(/The host db-01 has/)).toHaveLength(1);
      expect(bundle.getAllByRole("button", { name: /^Dismiss: .*of 3$/ })).toHaveLength(3);
    });

    it("dismisses every notice of the bundle in one request", async () => {
      open();
      fireEvent.click(await screen.findByRole("button", { name: /^Dismiss all 3: / }));
      await waitFor(() => expect(posts).toHaveLength(1));
      expect(posts[0]).toEqual({ path: "/notices/dismiss", body: { ids: ["h-db-01", "h-lb-01", "h-web-01"] } });
      await waitFor(() => expect(screen.queryByTestId("notice-bundle")).toBeNull());
      expect(screen.getByText("Alpha has no repository.")).toBeTruthy();
    });

    it("dismisses one of a bundle and leaves the others", async () => {
      open();
      fireEvent.click(await screen.findByRole("button", { name: /Show all 3/ }));
      fireEvent.click(screen.getByRole("button", { name: /^Dismiss: .*2 of 3$/ }));
      await waitFor(() => expect(posts[0]).toEqual({ path: "/notices/dismiss", body: { ids: ["h-lb-01"] } }));
      await waitFor(() => expect(screen.getAllByText("2 hosts").length).toBeGreaterThan(0));
    });

    it("reads an opened bundle 25 at a time", async () => {
      NOTICES = Array.from({ length: 30 }, (_, i) => host(`n-${String(i).padStart(2, "0")}`));
      open();
      fireEvent.click(await screen.findByRole("button", { name: /Show all 30/ }));
      expect(screen.getByText(/The host n-24 has/)).toBeTruthy();
      expect(screen.queryByText(/The host n-25 has/)).toBeNull();
      fireEvent.click(screen.getByRole("button", { name: /Next/ }));
      expect(screen.getByText(/The host n-25 has/)).toBeTruthy();
      // The count in a Dismiss names its place in the whole bundle, not the page.
      expect(screen.getByRole("button", { name: /^Dismiss: .*26 of 30$/ })).toBeTruthy();
    });

    it("keeps one agency's notices apart from another's of the same kind", async () => {
      NOTICES = [host("db-01"), { ...host("x-01"), id: "h-other", agencyId: "ag-b", agencyName: "Beta" }];
      open();
      await screen.findByRole("region", { name: "Notices for Alpha" });
      expect(screen.queryByTestId("notice-bundle")).toBeNull();
    });

    it("never bundles what the administration still holds: each has its own page", async () => {
      const held = (kind: string) => ({ ...notice(`c-${kind}`, "central_holds_work", "global", "Central", "Central still holds " + kind), subject: "central:" + kind });
      NOTICES = [held("job"), held("host")];
      open();
      await screen.findByText("Central still holds job");
      expect(screen.queryByTestId("notice-bundle")).toBeNull();
      expect(screen.getAllByRole("link").map((a) => a.getAttribute("href"))).toEqual(["/jobs", "/settings?tab=targets"]);
    });
  });
});
