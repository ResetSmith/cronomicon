// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter, Outlet } from "react-router-dom";

// 2.7.2: an address the app does not mount drew nothing. The real App's routes,
// with the shell and what it asks for stood in for.
vi.mock("./auth", () => ({ useAuth: () => ({ me: { email: "op@ex.com" }, loading: false }) }));
vi.mock("./agency", async (orig) => ({ ...(await orig<object>()), AgencyProvider: ({ children }: { children: unknown }) => children }));
vi.mock("./components/Shell", () => ({ Shell: () => <Outlet /> }));
vi.mock("./views/History", () => ({ History: () => <div>the history page</div> }));

import { App } from "./App";

afterEach(cleanup);
const at = (path: string) => render(<MemoryRouter initialEntries={[path]}><App /></MemoryRouter>);

describe("an address the app does not have", () => {
  it("says so, names it and leads to the Dashboard", async () => {
    at("/history?trace=1");
    expect(await screen.findByText("There is no page at this address.")).toBeTruthy();
    expect(screen.getByText("/history")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Dashboard" }).getAttribute("href")).toBe("/");
  });
  it("leaves the pages it has", async () => {
    at("/runs");
    expect(await screen.findByText("the history page")).toBeTruthy();
    expect(screen.queryByText("There is no page at this address.")).toBeNull();
  });
});
