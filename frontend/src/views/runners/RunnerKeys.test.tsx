// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";

// A runner's SSH keys (2.5.7 RK6): storage, assigned keys, the unrestricted
// keys of its agency, the keys it keeps with the stored key each matches, the
// switch's state and its limit, and the test it opens.

const { GET } = vi.hoisted(() => ({ GET: vi.fn() }));
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return { ...actual, api: { GET } as unknown as typeof actual.api };
});

import { RunnerKeysSection } from "./RunnerKeys";

const RUNNER = {
  id: "rn-1",
  name: "fin-1",
  kind: "agent",
  secretStorage: "disk",
  registeredAt: "2026-12-01T10:00:00Z",
  features: ["test-connection"],
  ownerAgency: { id: "ag:FIN", name: "Finance" },
  toolchains: { localKeys: [{ name: "deploy", source: "key-dir", fingerprint: "SHA256:match" }, { name: "old", source: "env", fingerprint: "unreadable" }] },
  managedSettings: {},
};

GET.mockImplementation(async (path: string) => {
  if (path === "/runners/{id}/keys") return { data: { keys: [{ credentialId: "k-a", label: "assigned_key" }] } };
  if (path === "/ssh/credentials")
    return {
      data: [
        { id: "k-a", label: "assigned_key", ownerAgency: "Finance", runnerRestricted: true },
        { id: "k-o", label: "open_key", ownerAgency: "Finance", runnerRestricted: false, fingerprint: "SHA256:match" },
        { id: "k-t", label: "tax_key", ownerAgency: "Tax", runnerRestricted: false },
      ],
    };
  return { data: {} };
});

afterEach(cleanup);

describe("RunnerKeysSection", () => {
  it("says what the runner may be handed and what it keeps", async () => {
    const onTest = vi.fn();
    render(<RunnerKeysSection runner={RUNNER} canConfig onTestConnection={onTest} />);
    expect(await screen.findByText(/Disk: delivered keys and secret files are written to disk/)).toBeTruthy();
    expect(await screen.findByText("assigned_key")).toBeTruthy();
    expect(screen.getByText(/One key of Finance can also be handed to it/)).toBeTruthy();
    expect(screen.queryByText(/tax_key/)).toBeNull();
    expect(screen.getByText(/— the stored key open_key/)).toBeTruthy();
    expect(screen.getByText(/fingerprint unreadable/)).toBeTruthy();
    expect(screen.getByText(/Allow keys kept on this runner: on/)).toBeTruthy();
    // The switch's one limit is said beside it (RK-18 as amended).
    expect(screen.getByText(/default keys in ~\/\.ssh/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Test a connection…" }));
    expect(onTest).toHaveBeenCalledWith({ id: "rn-1", name: "fin-1" }, [
      { id: "k-a", label: "assigned_key" },
      { id: "k-o", label: "open_key" },
    ]);
  });

  it("offers no test to an agent without the feature, or to someone who does not manage it", async () => {
    const { rerender } = render(<RunnerKeysSection runner={{ ...RUNNER, features: [] }} canConfig onTestConnection={() => {}} />);
    await screen.findByText(/Kept on this runner/);
    expect(screen.queryByRole("button", { name: "Test a connection…" })).toBeNull();
    rerender(<RunnerKeysSection runner={RUNNER} canConfig={false} onTestConnection={() => {}} />);
    expect(screen.queryByRole("button", { name: "Test a connection…" })).toBeNull();
  });

  it("calls an unreported storage disk", async () => {
    render(<RunnerKeysSection runner={{ ...RUNNER, secretStorage: null }} canConfig onTestConnection={() => {}} />);
    expect(await screen.findByText("Not reported, so counted as disk.")).toBeTruthy();
  });
});

describe("RunnerKeysSection — folded (2.7.0)", () => {
  it("keeps its warnings in the folded heading", async () => {
    const { resetSectionChoicesForTests } = await import("../../components/sectionChoices");
    localStorage.clear();
    resetSectionChoicesForTests();
    render(<RunnerKeysSection runner={RUNNER} canConfig onTestConnection={() => {}} />);
    await screen.findAllByText(/open_key/);
    fireEvent.click(screen.getByRole("button", { name: "SSH keys" }));
    expect(screen.getByText("⚠ written to disk · 1 unrestricted · keeps keys of its own")).toBeTruthy();
    localStorage.clear();
    resetSectionChoicesForTests();
  });

  it("has no mark when nothing needs attention", async () => {
    const { resetSectionChoicesForTests } = await import("../../components/sectionChoices");
    localStorage.clear();
    resetSectionChoicesForTests();
    GET.mockImplementationOnce(async () => ({ data: { keys: [] } })).mockImplementationOnce(async () => ({ data: [] }));
    render(
      <RunnerKeysSection
        runner={{ ...RUNNER, secretStorage: "memory", toolchains: { localKeys: [] } }}
        canConfig
        onTestConnection={() => {}}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "SSH keys" }));
    expect(screen.queryByText(/^⚠/)).toBeNull();
    localStorage.clear();
    resetSectionChoicesForTests();
  });
});
