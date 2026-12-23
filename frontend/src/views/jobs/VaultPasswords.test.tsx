// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, within } from "@testing-library/react";
import { useState } from "react";
import { VaultPasswordsField, vaultPasswordsToWire, type VaultPassword } from "./VaultPasswords";

// 2.5.6 VP-1 — the composer's Ansible Vault password control. What is worth
// pinning: one password with no vault id is a single select (the one-entry form,
// what most jobs need), several are rows of id and secret, the control is
// disabled with its reason without Manage variables & secrets, and what is sent is the
// trimmed list with blank rows dropped.

afterEach(cleanup);

const SECRETS = ["VAULT_DEV", "VAULT_PROD"];

function Harness({ initial, enabled = true, seen }: { initial: VaultPassword[]; enabled?: boolean; seen: (v: VaultPassword[]) => void }) {
  const [value, setValue] = useState(initial);
  return (
    <VaultPasswordsField
      value={value}
      onChange={(v) => {
        seen(v);
        setValue(v);
      }}
      secretKeys={SECRETS}
      enabled={enabled}
      disabledReason="needs Manage variables & secrets"
    />
  );
}

const renderField = (initial: VaultPassword[], enabled = true) => {
  const seen = vi.fn();
  const { container } = render(<Harness initial={initial} enabled={enabled} seen={seen} />);
  return { q: within(container), seen };
};

describe("VaultPasswordsField", () => {
  it("names one password with no vault id from a single select, and clears it with none", () => {
    const { q, seen } = renderField([]);
    const sel = q.getByLabelText("Ansible Vault password") as HTMLSelectElement;
    fireEvent.change(sel, { target: { value: "VAULT_PROD" } });
    expect(seen).toHaveBeenLastCalledWith([{ id: "", secret: "VAULT_PROD" }]);
    fireEvent.change(sel, { target: { value: "" } });
    expect(seen).toHaveBeenLastCalledWith([]);
  });

  it("keeps a secret that is no longer listed, marked missing, rather than dropping it", () => {
    const { q } = renderField([{ id: "", secret: "GONE" }]);
    const sel = q.getByLabelText("Ansible Vault password") as HTMLSelectElement;
    expect(sel.value).toBe("GONE");
    expect(q.getByText("GONE (missing)")).toBeTruthy();
  });

  it("turns into rows of vault id and secret on request, and adds and removes them", () => {
    const { q, seen } = renderField([{ id: "", secret: "VAULT_DEV" }]);
    fireEvent.click(q.getByRole("button", { name: "Several vault ids…" }));
    // The first row carries the password already named.
    expect((q.getByLabelText("Vault password secret 1") as HTMLSelectElement).value).toBe("VAULT_DEV");
    fireEvent.change(q.getByLabelText("Vault id 1"), { target: { value: "dev" } });
    expect(seen).toHaveBeenLastCalledWith([{ id: "dev", secret: "VAULT_DEV" }]);
    fireEvent.click(q.getByRole("button", { name: "Add a vault id" }));
    fireEvent.change(q.getByLabelText("Vault id 2"), { target: { value: "prod" } });
    fireEvent.change(q.getByLabelText("Vault password secret 2"), { target: { value: "VAULT_PROD" } });
    expect(seen).toHaveBeenLastCalledWith([
      { id: "dev", secret: "VAULT_DEV" },
      { id: "prod", secret: "VAULT_PROD" },
    ]);
    fireEvent.click(q.getByRole("button", { name: "Remove vault id 1" }));
    expect(seen).toHaveBeenLastCalledWith([{ id: "prod", secret: "VAULT_PROD" }]);
  });

  it("opens a job that names vault ids in rows", () => {
    const { q } = renderField([
      { id: "dev", secret: "VAULT_DEV" },
      { id: "prod", secret: "VAULT_PROD" },
    ]);
    expect(q.queryByLabelText("Ansible Vault password")).toBeNull();
    expect((q.getByLabelText("Vault id 2") as HTMLInputElement).value).toBe("prod");
  });

  it("is disabled, with the reason, without Manage variables & secrets", () => {
    const { q } = renderField([{ id: "", secret: "VAULT_DEV" }], false);
    const sel = q.getByLabelText("Ansible Vault password") as HTMLSelectElement;
    expect(sel.disabled).toBe(true);
    expect(sel.title).toBe("needs Manage variables & secrets");
    expect((q.getByRole("button", { name: "Several vault ids…" }) as HTMLButtonElement).disabled).toBe(true);
  });
});

describe("vaultPasswordsToWire", () => {
  it("trims, and drops rows with neither an id nor a secret", () => {
    expect(
      vaultPasswordsToWire([
        { id: " dev ", secret: " VAULT_DEV " },
        { id: "", secret: "" },
        { id: "prod", secret: "" },
      ]),
    ).toEqual([
      { id: "dev", secret: "VAULT_DEV" },
      // Kept, so the server names the row that has no secret.
      { id: "prod", secret: "" },
    ]);
  });
});
