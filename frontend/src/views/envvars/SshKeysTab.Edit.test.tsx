// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";

// 2.7.1 SR: the SSH key editor shows the label read-only on an edit and tells
// the server which label it was opened on (labelAsRead), so a save after
// someone else renamed the key is refused (409 renamed_since_read) and not a
// rename back. A new key sends no labelAsRead.
const puts: { path: string; body: Record<string, unknown> }[] = [];
const posts: { path: string; body: Record<string, unknown> }[] = [];
let putAnswer: { data?: unknown; error?: { code: string; message: string } } = { data: {} };

vi.mock("../../api/access", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/access")>();
  return { ...actual, fetchMyAccess: vi.fn(async () => null), useMyAccess: () => null };
});

vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    fetchCapabilities: vi.fn(async () => ({ configureApp: true, configureAppGlobal: true, unrestricted: true })),
    api: {
      GET: vi.fn(async () => ({ data: [] })),
      PUT: vi.fn(async (path: string, opts: { body: Record<string, unknown> }) => {
        puts.push({ path, body: opts.body });
        return putAnswer;
      }),
      POST: vi.fn(async (path: string, opts: { body: Record<string, unknown> }) => {
        posts.push({ path, body: opts.body });
        return { data: { id: "k-new", label: opts.body.label } };
      }),
    } as unknown as typeof actual.api,
  };
});

import { SshKeyFormModal } from "./SshKeysTab";

const KEY = { id: "k1", label: "deploy_prod", description: "the deploy key", source: "stored" } as unknown as Parameters<typeof SshKeyFormModal>[0]["initial"];

afterEach(() => {
  cleanup();
  puts.length = 0;
  posts.length = 0;
  putAnswer = { data: {} };
});

describe("the SSH key editor on an edit", () => {
  it("shows the label read-only and sends labelAsRead", async () => {
    const onSaved = vi.fn();
    render(<SshKeyFormModal initial={KEY} onClose={() => {}} onSaved={onSaved} />);
    const label = screen.getByDisplayValue("deploy_prod") as HTMLInputElement;
    expect(label.readOnly || label.disabled).toBe(true);
    expect(screen.getByText(/Rename…/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: /^Save/ }));
    await waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0].path).toBe("/ssh/credentials/{credentialId}");
    expect(puts[0].body).toMatchObject({ label: "deploy_prod", labelAsRead: "deploy_prod", source: "stored" });
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
  });

  it("shows the refusal of a save made after someone else's rename, and stays open", async () => {
    const onSaved = vi.fn();
    putAnswer = { error: { code: "renamed_since_read", message: 'the key has been renamed to "deploy_v2" since it was opened; open it again' } };
    render(<SshKeyFormModal initial={KEY} onClose={() => {}} onSaved={onSaved} />);
    fireEvent.click(screen.getByRole("button", { name: /^Save/ }));
    expect(await screen.findByText(/has been renamed to "deploy_v2" since it was opened; open it again/)).toBeTruthy();
    expect(onSaved).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: /^Save/ })).toBeTruthy();
  });
});
