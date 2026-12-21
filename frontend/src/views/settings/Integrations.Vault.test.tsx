// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.2 (B2) — Settings → Installation secret store. The card shows the STORED
// connection and says which one is in force: the environment's (address AND
// AppRole set) leaves the card read-only; an address alone is ignored and the
// card says so. Before 2.7.2 the read overlaid the environment's address, and
// saving the card stored it.

let VAULT: Record<string, unknown> = {};
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/settings/vault") return { data: VAULT };
        return { data: {} };
      }),
      POST: vi.fn(async () => ({ data: {} })),
      PUT: vi.fn(async () => ({ data: VAULT, response: { status: 200 } })),
    } as unknown as typeof actual.api,
  };
});

import { VaultSection } from "./Integrations";

const stored = { addr: "https://stored-vault:8200", authMethod: "approle", roleId: "r", roleIdSet: true, secretIdSet: true, namespace: null, status: "ok" };

beforeEach(() => {
  VAULT = {};
});
afterEach(cleanup);

const show = () =>
  render(
    <MemoryRouter>
      <VaultSection canWrite />
    </MemoryRouter>,
  );

describe("the installation Vault card (2.7.2 B2)", () => {
  it("is read-only, with the reason, while the environment's connection is in force", async () => {
    VAULT = { ...stored, source: "environment", environmentAddr: "https://env-vault:8200" };
    show();
    expect(await screen.findByText(/The connection in force comes from the environment/)).toBeTruthy();
    expect(screen.getByText("https://env-vault:8200")).toBeTruthy();
    // The field shows the STORED address, not the environment's.
    expect((screen.getByPlaceholderText("https://vault.internal:8200") as HTMLInputElement).value).toBe("https://stored-vault:8200");
    const save = screen.getByRole("button", { name: /Save Changes/ }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    expect(save.title).toMatch(/environment's connection is in force/);
    expect((screen.getByPlaceholderText("https://vault.internal:8200").closest("fieldset") as HTMLFieldSetElement).disabled).toBe(true);
  });

  it("says an address set alone is ignored, and stays editable", async () => {
    VAULT = { ...stored, source: "stored", environmentAddr: "https://env-vault:8200" };
    show();
    expect(await screen.findByText(/is set .* without an AppRole, so it is ignored/)).toBeTruthy();
    expect((screen.getByRole("button", { name: /Save Changes/ }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("names the environment's namespace, which is in force whichever connection is", async () => {
    VAULT = { ...stored, namespace: "team-stored", source: "stored", environmentNamespace: "team-env" };
    show();
    expect(await screen.findByText(/In force: team-env, from CRONOMICON_VAULT_NAMESPACE/)).toBeTruthy();
    const ns = screen.getByDisplayValue("team-stored") as HTMLInputElement;
    expect(ns.disabled).toBe(true);
    // The rest of the stored connection stays editable.
    expect((screen.getByRole("button", { name: /Save Changes/ }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("says nothing of the environment when it sets nothing", async () => {
    VAULT = { ...stored, source: "stored" };
    show();
    await screen.findByPlaceholderText("https://vault.internal:8200");
    expect(screen.queryByText(/CRONOMICON_VAULT_ADDR/)).toBeNull();
    expect(screen.queryByText(/comes from the environment/)).toBeNull();
  });
});
