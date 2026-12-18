// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ComponentProps } from "react";
import { cleanup, fireEvent, render, within } from "@testing-library/react";
import type { components } from "../api/schema";

// The dialog fetches its own job detail (prompts/env are detail-only). `detailResponse`
// lets a test choose what that fetch returns; undefined ⇒ the dialog falls back to the
// job prop it was handed.
let detailResponse: unknown = undefined;
// T1.7 — the job's declared reference bindings and the verdicts the validator
// returns for them. Empty by default so the existing run-input tests are unaffected.
let jobBindings: { kind: string; name: string; reference: string }[] = [];
let refVerdicts: Record<string, unknown> = {};
// V2-11 — the stored Env Vars rows the add-for-this-run dropdowns list, and the
// caller's capability set (additions render only with manageEnvVars).
let knownVars: string[] = [];
let knownSecrets: string[] = [];
let knownKeys: string[] = [];
let caps = { manageEnvVars: false, configureApp: false };

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/job-reference-bindings/{jobId}") return { data: { bindings: jobBindings } };
        if (path === "/script-reference-bindings/{name}") return { data: { bindings: [] } };
        if (path === "/env-vars") return { data: knownVars.map((k) => ({ id: k, key: k })) };
        if (path === "/env-secrets") return { data: knownSecrets.map((k) => ({ id: k, key: k })) };
        if (path === "/ssh/credentials") return { data: knownKeys.map((l) => ({ id: l, label: l })) };
        return { data: detailResponse };
      }),
      POST: vi.fn(async (path: string, opts: { body?: unknown }) => {
        if (path !== "/references/validate") return { data: {} };
        const body = opts.body as { references?: { kind: string; name: string }[] };
        // The real endpoint answers one verdict per submitted reference; a test that
        // configures no verdict for a reference gets none back (never `undefined`).
        return { data: { results: (body.references ?? []).map((r) => refVerdicts[`${r.kind} ${r.name}`]).filter(Boolean) } };
      }),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => caps),
  };
});

import { RunDialog } from "./Jobs";

type Job = components["schemas"]["Job"];
type JobPrompt = components["schemas"]["JobPrompt"];
type OnRun = ComponentProps<typeof RunDialog>["onRun"];

afterEach(() => {
  cleanup();
  detailResponse = undefined;
  jobBindings = [];
  refVerdicts = {};
  knownVars = [];
  knownSecrets = [];
  knownKeys = [];
  caps = { manageEnvVars: false, configureApp: false };
});

const makeJob = (prompts: JobPrompt[], env?: Record<string, string>): Job =>
  ({ id: 1, name: "deploy-api", type: "bash", scope: "Prod", executor: "ssh", prompts, env }) as unknown as Job;

// 2.7.0 — the Run dialog's sections are renamed and its first section becomes
// one list of what the script receives (.aidata/20261216-2.7.0-run-dialog-
// alignment.md). That is a different drawing of the same dialog: what a run
// SENDS must not move. This test was written against the dialog as it was
// before that work, and its snapshot is the proof.
//
// The steps that touch controls the work replaces (the override editor, the
// reference add form) are the helpers below, so the work changes HOW a value
// is added there and never what the snapshot holds.

type Q = ReturnType<typeof within>;

// A one-off value for this run, NAME=value. (Until the alignment: the nested
// "Add an override" editor. Since: the list's one Add control.)
async function addRunValue(q: Q, name: string, value: string) {
  fireEvent.change(q.getByLabelText("Add something for this run"), { target: { value: "value" } });
  const keys = q.getAllByLabelText("Name of a value for this run");
  fireEvent.change(keys[keys.length - 1], { target: { value: name } });
  fireEvent.change(q.getByLabelText(`Value of ${name}`), { target: { value: value } });
}

// A stored reference added for this run only. (Until the alignment: the
// panel's own kind select. Since: the list's one Add control picks the kind.)
async function addRunReference(q: Q, kind: "secret" | "var" | "key", name: string) {
  const add = q.getByLabelText("Add something for this run");
  await vi.waitFor(() => expect((within(add).getByRole("option", { name: /^Stored secret/ }) as HTMLOptionElement).disabled).toBe(false));
  fireEvent.change(add, { target: { value: kind } });
  const word = kind === "secret" ? "secret" : kind === "var" ? "variable" : "ssh key";
  const nameSelect = await q.findByLabelText(new RegExp(`Add a stored ${word} to this run`, "i"));
  fireEvent.change(nameSelect, { target: { value: name } });
}

describe("RunDialog — what a run sends does not move (2.7.0)", () => {
  it("an answer, a value for this run, one added reference of each kind, a login and a host", async () => {
    caps = { manageEnvVars: true, configureApp: false };
    knownVars = ["EXTRA_VAR"];
    knownSecrets = ["EXTRA_SECRET"];
    knownKeys = ["deploy", "login_key"];
    jobBindings = [{ kind: "secret", name: "DB_PASS", reference: "CRONOMICON_SECRET_DB_PASS" }];
    detailResponse = makeJob(
      [
        { name: "TICKET", required: true },
        { name: "MODE", default: "dry", options: ["dry", "live"] },
      ],
      { REGION: "eu-1" },
    );
    const scopes = [{ id: "s1", scope: "Prod", hosts: ["web-1", "web-2"] }] as unknown as ComponentProps<typeof RunDialog>["scopes"];
    const onRun = vi.fn<OnRun>(async () => ({ ok: true }));
    const { container } = render(
      <RunDialog
        job={{ id: 1, name: "deploy-api", type: "bash", scope: "Prod", executor: "runner" } as unknown as Job}
        scopes={scopes}
        busy={false}
        onCancel={vi.fn()}
        onRun={onRun}
        onDone={vi.fn()}
      />,
    );
    const q = within(container);
    const runBtn = () => {
      const buttons = q.getAllByRole("button");
      return buttons[buttons.length - 1] as HTMLButtonElement;
    };

    // The answer.
    await vi.waitFor(() => expect(q.getByLabelText("TICKET")).toBeTruthy());
    fireEvent.change(q.getByLabelText("TICKET"), { target: { value: "CHG-42" } });
    // A value for this run, and one that outranks the job's fixed REGION.
    await addRunValue(q, "EXTRA", "1");
    await addRunValue(q, "REGION", "us-2");
    // One added reference of each kind.
    await addRunReference(q, "var", "EXTRA_VAR");
    await q.findByText("CRONOMICON_VAR_EXTRA_VAR");
    await addRunReference(q, "secret", "EXTRA_SECRET");
    await q.findByText("CRONOMICON_SECRET_EXTRA_SECRET");
    await addRunReference(q, "key", "deploy");
    await q.findByText("CRONOMICON_KEY_deploy");
    // Where and as whom: one host, a login.
    fireEvent.click(q.getByRole("button", { name: /Where it runs/ }));
    fireEvent.click(q.getByRole("checkbox", { name: /Limit to specific hosts/ }));
    fireEvent.click(q.getByRole("checkbox", { name: "web-2" }));
    fireEvent.click(q.getByRole("button", { name: /How it logs in/ }));
    fireEvent.change(q.getByPlaceholderText("Per-host default user"), { target: { value: "deploy" } });

    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // the confirmation window's Confirm & run
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls).toHaveLength(1);
    expect(onRun.mock.calls[0]).toMatchSnapshot();
  });

  // The 2.7.0 review's item 9: a value for this run left blank, named as an
  // input the job asks for, was sent as "" and replaced the answer at run time
  // while the dialog showed the input answered. It is not sent, and the row
  // says so; a blank row of any other name is still sent.
  it("a blank value for this run named as an input does not replace the answer", async () => {
    detailResponse = makeJob([{ name: "TICKET", required: true }], { REGION: "eu-1" });
    const onRun = vi.fn<OnRun>(async () => ({ ok: true }));
    const { container } = render(
      <RunDialog
        job={{ id: 1, name: "deploy-api", type: "bash", scope: "Prod", executor: "runner" } as unknown as Job}
        scopes={[{ id: "s1", scope: "Prod", hosts: ["web-1"] }] as unknown as ComponentProps<typeof RunDialog>["scopes"]}
        busy={false}
        onCancel={vi.fn()}
        onRun={onRun}
        onDone={vi.fn()}
      />,
    );
    const q = within(container);
    const runBtn = () => {
      const buttons = q.getAllByRole("button");
      return buttons[buttons.length - 1] as HTMLButtonElement;
    };
    await vi.waitFor(() => expect(q.getByLabelText("TICKET")).toBeTruthy());
    fireEvent.change(q.getByLabelText("TICKET"), { target: { value: "CHG-42" } });
    await addRunValue(q, "TICKET", "");
    await addRunValue(q, "REGION", "");
    expect(q.getByText(/left blank: not sent, the answer above is used/)).toBeTruthy();
    // The review gate: each section looked at, as a person must.
    fireEvent.click(q.getByRole("button", { name: /Where it runs/ }));
    fireEvent.click(q.getByRole("button", { name: /How it logs in/ }));

    fireEvent.click(runBtn());
    fireEvent.click(runBtn());
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    const env = onRun.mock.calls[0][1] as Record<string, string>;
    expect(env.TICKET).toBe("CHG-42");
    expect(env.REGION).toBe("");
  });
});
