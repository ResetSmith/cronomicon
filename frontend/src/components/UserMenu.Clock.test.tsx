// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";

// 2.7.2 (UN-3, UN-Q17) — a person's clock, chosen in the user menu: applied
// at once, saved alone (PUT /me/preferences {clock}), and put back with the
// reason when the save fails.

const puts: { path: string; body: unknown }[] = [];
let PUT_FAILS = false;
vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    fetchCapabilities: vi.fn(async () => ({ configureApp: false, manageRolesGlobal: false })),
    api: {
      GET: vi.fn(async () => ({ data: [] })),
      POST: vi.fn(async () => ({ data: {} })),
      PUT: vi.fn(async (path: string, opts: { body: unknown }) => {
        puts.push({ path, body: opts.body });
        return PUT_FAILS ? { error: { message: "the server is away" } } : { data: {} };
      }),
    } as unknown as typeof actual.api,
  };
});
vi.mock("../api/access", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/access")>();
  return { ...actual, fetchMyAccess: vi.fn(async () => null) };
});

import { UserMenu } from "./UserMenu";
import { TimeProvider } from "../timezone-context";
import { clock, resetTimeForTests } from "../utils/datetime";

beforeEach(() => {
  puts.length = 0;
  PUT_FAILS = false;
});
afterEach(() => {
  cleanup();
  resetTimeForTests();
});

const openMenu = async () => {
  render(
    <TimeProvider>
      <UserMenu email="pat@example.com" collapsed={false} icon={<span />} />
    </TimeProvider>,
  );
  fireEvent.click(await screen.findByRole("button", { name: /pat@example\.com/ }));
  return within(await screen.findByRole("dialog", { name: "Account" }));
};

describe("the clock in the user menu (2.7.2)", () => {
  it("is 24-hour until chosen; choosing 12-hour applies and saves the clock alone", async () => {
    const menu = await openMenu();
    const group = within(menu.getByRole("group", { name: "Clock" }));
    expect(group.getByRole("button", { name: "24-hour" }).getAttribute("aria-pressed")).toBe("true");
    await act(async () => {
      fireEvent.click(group.getByRole("button", { name: "12-hour" }));
    });
    expect(clock()).toBe("12h");
    expect(puts).toEqual([{ path: "/me/preferences", body: { clock: "12h" } }]);
    expect(group.getByRole("button", { name: "12-hour" }).getAttribute("aria-pressed")).toBe("true");
    // Choosing what is already chosen saves nothing.
    await act(async () => {
      fireEvent.click(group.getByRole("button", { name: "12-hour" }));
    });
    expect(puts).toHaveLength(1);
  });

  it("puts the clock back, and says why, when the save fails", async () => {
    PUT_FAILS = true;
    const menu = await openMenu();
    await act(async () => {
      fireEvent.click(within(menu.getByRole("group", { name: "Clock" })).getByRole("button", { name: "12-hour" }));
    });
    await waitFor(() => expect(menu.getByRole("alert").textContent).toMatch(/could not be saved: the server is away/));
    expect(clock()).toBe("24h");
  });
});
