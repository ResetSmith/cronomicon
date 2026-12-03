// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// Keys by runner on the SSH Keys tab (2.5.7 RK6): the Runners cell, assigning
// (with the one-way confirmation), revoking (with what it cannot do), the
// connection test, and the create form's runners.

const RUNNERS = [
  { id: "rn-1", name: "fin-1", kind: "agent", ownerAgency: { id: "ag:FIN", name: "Finance" } },
  { id: "rn-2", name: "fin-2", kind: "agent", ownerAgency: { id: "ag:FIN", name: "Finance" } },
  { id: "rn-t", name: "tax-1", kind: "agent", ownerAgency: { id: "ag:TAX", name: "Tax" } },
];

const { GET, PUT, POST } = vi.hoisted(() => ({
  GET: vi.fn(),
  PUT: vi.fn(async () => ({ data: {} })),
  POST: vi.fn(),
}));

vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return { ...actual, api: { GET, PUT, POST } as unknown as typeof actual.api };
});

import { AssignKeyRunnersDialog, ConnectionTestDialog, KeyRunnersCell, NewKeyRunnersPicker, RevokeKeyDialog } from "./KeyRunners";

const cred = (over: object) => ({ id: "k-1", label: "deploy", ownerAgency: "Finance", ...over }) as never;

beforeEach(() => {
  GET.mockImplementation(async (path: string) => {
    if (path === "/runners") return { data: { items: RUNNERS } };
    return { data: {} };
  });
});
afterEach(() => {
  cleanup();
  GET.mockReset();
  PUT.mockClear();
  POST.mockReset();
});

describe("KeyRunnersCell", () => {
  it("says which runners a key reaches", () => {
    const { rerender } = render(<KeyRunnersCell cred={cred({ runnerRestricted: false, runners: [] })} />);
    expect(screen.getByText("Any runner")).toBeTruthy();
    rerender(<KeyRunnersCell cred={cred({ runnerRestricted: true, runners: [] })} />);
    expect(screen.getByText("No runner")).toBeTruthy();
    rerender(<KeyRunnersCell cred={cred({ runnerRestricted: true, runners: ["fin-1", "fin-2", "fin-3 (gone)"] })} />);
    expect(screen.getByText("fin-1, fin-2 +1")).toBeTruthy();
  });
});

describe("AssignKeyRunnersDialog", () => {
  it("offers the key's agency's runners, and confirms before restricting a key for good", async () => {
    const onSaved = vi.fn();
    render(<AssignKeyRunnersDialog cred={cred({ runnerRestricted: false })} current={[]} onClose={() => {}} onSaved={onSaved} />);
    fireEvent.click(await screen.findByLabelText("Assign fin-1"));
    expect(screen.queryByLabelText("Assign tax-1")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    // Not yet: the confirmation names who loses the key and that it is one-way.
    expect(PUT).not.toHaveBeenCalled();
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toMatch(/restricts deploy for good/);
    expect(alert.textContent).toMatch(/fin-2.*loses it/);
    fireEvent.click(screen.getByRole("button", { name: "Restrict the key" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    const [path, init] = PUT.mock.calls[0] as unknown as [string, { body: { runnerIds: string[] } }];
    expect(path).toBe("/ssh/credentials/{credentialId}/runners");
    expect(init.body.runnerIds).toEqual(["rn-1"]);
  });

  it("keeps a gone runner's assignment unless it is unticked, and sends each runner once", async () => {
    const current = [{ runnerId: "rn-old", runnerName: "fin-old", gone: true }, { runnerId: "rn-1", runnerName: "fin-1" }];
    // Opened to add one runner: the gone runner's row (Restore placement's) survives the save.
    const onSaved = vi.fn();
    render(<AssignKeyRunnersDialog cred={cred({ runnerRestricted: true })} current={current} onClose={() => {}} onSaved={onSaved} />);
    fireEvent.click(await screen.findByLabelText("Assign fin-2"));
    expect((screen.getByLabelText("Keep fin-old, which has gone") as HTMLInputElement).checked).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    let [, init] = PUT.mock.calls[0] as unknown as [string, { body: { runnerIds: string[] } }];
    expect([...init.body.runnerIds].sort()).toEqual(["rn-1", "rn-2", "rn-old"]);
    cleanup();

    // Unticked, it goes.
    const onSaved2 = vi.fn();
    render(<AssignKeyRunnersDialog cred={cred({ runnerRestricted: true })} current={current} onClose={() => {}} onSaved={onSaved2} />);
    fireEvent.click(await screen.findByLabelText("Keep fin-old, which has gone"));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSaved2).toHaveBeenCalled());
    [, init] = PUT.mock.calls[1] as unknown as [string, { body: { runnerIds: string[] } }];
    expect(init.body.runnerIds).toEqual(["rn-1"]);
  });
});

describe("RevokeKeyDialog", () => {
  it("revokes, stops runs only when asked, and says what it could not do", async () => {
    POST.mockResolvedValue({
      data: {
        label: "deploy",
        wasRestricted: true,
        removed: [{ runnerName: "fin-1" }],
        runsInFlight: [{ traceId: "tr-1", jobName: "nightly", runnerName: "fin-1", stopped: true }],
        publicKey: "ssh-ed25519 AAAA deploy",
        usedInScopes: ["fin-hosts"],
        note: "No runner is handed this key any more. A revoke cannot take back a copy …",
      },
    });
    const onRevoked = vi.fn();
    render(
      <MemoryRouter>
        <RevokeKeyDialog cred={cred({})} onClose={() => {}} onRevoked={onRevoked} />
      </MemoryRouter>,
    );
    expect(screen.getByText(/does not remove the public key from any host/)).toBeTruthy();
    fireEvent.click(screen.getByLabelText(/Also stop the runs/));
    fireEvent.click(screen.getByRole("button", { name: "Revoke" }));
    expect(await screen.findByText("deploy revoked")).toBeTruthy();
    const [path, init] = POST.mock.calls[0] as unknown as [string, { body: { stopRuns: boolean } }];
    expect(path).toBe("/ssh/credentials/{credentialId}/revoke");
    expect(init.body.stopRuns).toBe(true);
    expect(screen.getByText(/it was assigned to fin-1/)).toBeTruthy();
    expect(screen.getByText(/— stopped/)).toBeTruthy();
    expect(screen.getByText("ssh-ed25519 AAAA deploy")).toBeTruthy();
    expect(screen.getByText(/Scopes fin-hosts/)).toBeTruthy();
    // The scope list is the key's recorded uses, never every host it is on.
    expect(screen.getByText("This is not every host the key is on.")).toBeTruthy();
    expect(screen.getByText(/Used in \(not a complete list\)/)).toBeTruthy();
  });
});

describe("ConnectionTestDialog", () => {
  it("asks for a test and reads it until it ends", async () => {
    POST.mockResolvedValue({ data: { id: "t-1", status: "queued" } });
    let reads = 0;
    GET.mockImplementation(async (path: string) => {
      if (path === "/runners/{runnerId}/connection-tests/{testId}") {
        reads++;
        return { data: reads < 2 ? { id: "t-1", status: "handed" } : { id: "t-1", status: "auth_refused", detail: "unable to authenticate" } };
      }
      return { data: {} };
    });
    render(<ConnectionTestDialog runner={{ id: "rn-1", name: "fin-1" }} keys={[{ id: "k-1", label: "deploy" }]} onClose={() => {}} pollMs={5} />);
    fireEvent.change(screen.getByLabelText("Host"), { target: { value: "web01" } });
    fireEvent.change(screen.getByLabelText("Scope (optional)"), { target: { value: "fin-hosts" } });
    fireEvent.click(screen.getByRole("button", { name: "Test" }));
    expect(await screen.findByText("auth refused")).toBeTruthy();
    expect(screen.getByText(/not in the account's authorized_keys/)).toBeTruthy();
    expect(screen.getByText("unable to authenticate")).toBeTruthy();
    const [path, init] = POST.mock.calls[0] as unknown as [string, { params: { path: { runnerId: string } }; body: object }];
    expect(path).toBe("/runners/{runnerId}/connection-tests");
    expect(init.params.path.runnerId).toBe("rn-1");
    expect(init.body).toEqual({ credentialId: "k-1", host: "web01", scope: "fin-hosts" });
    expect(screen.getByRole("button", { name: "Test again" })).toBeTruthy();
  });

  it("says what the server refused", async () => {
    POST.mockResolvedValue({ error: { code: "key_not_assigned", message: "the SSH key \"deploy\" is not assigned to runner fin-1" } });
    render(<ConnectionTestDialog runner={{ id: "rn-1", name: "fin-1" }} keys={[{ id: "k-1", label: "deploy" }]} onClose={() => {}} />);
    fireEvent.change(screen.getByLabelText("Host"), { target: { value: "web01" } });
    fireEvent.click(screen.getByRole("button", { name: "Test" }));
    expect(await screen.findByText(/not assigned to runner fin-1/)).toBeTruthy();
  });
});

describe("NewKeyRunnersPicker", () => {
  it("offers the creating agency's runners and says a key with none reaches none", async () => {
    const onChange = vi.fn();
    render(<NewKeyRunnersPicker agencyName="Finance" picked={[]} onChange={onChange} />);
    fireEvent.click(await screen.findByLabelText("Hand it to fin-2"));
    expect(onChange).toHaveBeenCalledWith(["rn-2"]);
    expect(screen.queryByLabelText("Hand it to tax-1")).toBeNull();
    expect(screen.getByText(/with none picked, no runner is handed it/)).toBeTruthy();
  });
});
