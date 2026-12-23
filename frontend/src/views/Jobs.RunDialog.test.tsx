// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ComponentProps } from "react";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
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

// Queries are scoped to this render's container: `screen` reads all of document.body,
// which collides when a test renders the dialog more than once.
const renderDialog = (job: Job) => {
  const onRun = vi.fn<OnRun>(async () => ({ ok: true }));
  const { container } = render(
    <RunDialog job={job} scopes={[]} busy={false} onCancel={vi.fn()} onRun={onRun} onDone={vi.fn()} />,
  );
  const q = within(container);
  // The primary action is the LAST button in the modal footer. Selecting it by label
  // would be brittle: it reads "Run now" / "Run without N answers" / "Queuing…" /
  // "N answers still needed" depending on state, which is the point of the tests.
  const runBtn = () => {
    const buttons = q.getAllByRole("button");
    return buttons[buttons.length - 1] as HTMLButtonElement;
  };
  // RD1/RV — the dialog is three sections. Opening "Where it runs" is also what
  // satisfies the review gate for a job with declared inputs, so tests that run
  // such a job call openOptions() first, exactly as an operator must.
  // RD5 — "Where it runs" is now two sections. openOptions opens BOTH (the old
  // fold's whole content), which satisfies the RV gate (Targets) and reaches the
  // runner/identity statements (Method). openInputs reaches References.
  const openTargets = () => fireEvent.click(q.getByRole("button", { name: /Where it runs/ }));
  const openMethod = () => fireEvent.click(q.getByRole("button", { name: /How it logs in/ }));
  const openInputs = () => fireEvent.click(q.getByRole("button", { name: /What the script receives/ }));
  const openOptions = () => {
    openTargets();
    openMethod();
  };
  const openAdvanced = () => fireEvent.click(q.getByRole("button", { name: /Advanced/ }));
  // RU-5 — the per-run env overrides are a subgroup of "Run inputs" (which is
  // itself open by default whenever the job declares prompts).
  // 2.7.0 — a value for this run is added through the section's one Add control.
  const openOverrides = () => fireEvent.change(q.getByLabelText("Add something for this run"), { target: { value: "value" } });
  return { onRun, q, runBtn, openOptions, openTargets, openMethod, openInputs, openAdvanced, openOverrides };
};

describe("RunDialog — run inputs", () => {
  // T1.7/JR-Q4b — an unfilled required input gates the button, and the escape is an
  // explicit act rather than a dead end.
  it("gates the Run button on an unfilled required input, and the escape ungates it", () => {
    const { q, runBtn, openOptions } = renderDialog(makeJob([{ name: "TARGET_ENV", required: true }]));
    openOptions(); // satisfy the RV review gate; this test is about the input gate

    expect(runBtn().disabled).toBe(true);
    expect(runBtn().textContent).toContain("Run without 1 answer");
    expect(q.getByText(/1 answer is still missing/)).toBeTruthy();

    fireEvent.click(q.getByRole("checkbox"));

    expect(runBtn().disabled).toBe(false);
    // Still labelled honestly — ungating doesn't pretend the input is filled.
    expect(runBtn().textContent).toContain("Run without 1 answer");
  });

  it("typing a value clears the gate and marks provenance as 'you'", () => {
    const { q, runBtn, openOptions } = renderDialog(makeJob([{ name: "TARGET_ENV", required: true }]));
    openOptions();

    fireEvent.change(q.getByLabelText("TARGET_ENV"), { target: { value: "prod" } });

    expect(runBtn().disabled).toBe(false);
    expect(runBtn().textContent).toBe("Run now");
    expect(q.getByText("TARGET_ENV=prod")).toBeTruthy();
    expect(q.getByText("you")).toBeTruthy();
  });

  // T1.5/JR-Q7 — a default IS sent, so it never gates; but it stays "unconfirmed" until
  // the operator affirms it. Two distinct states, only one of which blocks.
  it("a required default is sent, shown as 'default', and confirmable without gating", () => {
    const { q, runBtn, openOptions } = renderDialog(makeJob([{ name: "REPLICAS", required: true, default: "3" }]));
    openOptions();

    expect(runBtn().disabled).toBe(false);
    expect(runBtn().textContent).toBe("Run now");
    expect(q.getByText("REPLICAS=3")).toBeTruthy();
    expect(q.getByText("default")).toBeTruthy();
    expect(q.getByText("Using a default")).toBeTruthy();

    fireEvent.click(q.getByRole("button", { name: /Use this/ }));

    expect(q.queryByRole("button", { name: /Use this/ })).toBeNull();
    expect(q.getByText("Ready")).toBeTruthy();
    expect(q.getByText("REPLICAS=3")).toBeTruthy();
  });

  // T1.4 — an override row beats the prompt answer in submit(), so the audit line must
  // say so. RU-5 — and the editor now sits directly under the answers it outranks,
  // which is the whole point of the move: the precedence reads top-to-bottom.
  it("a per-run override row wins the provenance over the prompt answer", () => {
    const { q, openOverrides } = renderDialog(makeJob([{ name: "TARGET_ENV", required: true, default: "dev" }]));
    expect(q.getByText("TARGET_ENV=dev")).toBeTruthy();

    openOverrides();
    fireEvent.change(q.getByLabelText("Name of a value for this run"), { target: { value: "TARGET_ENV" } });
    fireEvent.change(q.getByLabelText("Value of TARGET_ENV"), { target: { value: "prod" } });

    expect(q.getByText("TARGET_ENV=prod")).toBeTruthy();
    expect(q.getByText("override")).toBeTruthy();
    // 2.7.0 — and the row itself says what it outranks.
    expect(q.getByText("outranks the answer to this input")).toBeTruthy();
  });

  // Job-level env is the BASE layer of the server's effective env
  // (envmerge.Merge(jr.Env, body.Env)), so it genuinely satisfies a required input —
  // unlike a scope Env Vars row, which does not (JR-Q1, fixed in Phase 0).
  it("job-level env satisfies a required input and is labelled 'job env'", () => {
    const { q, runBtn, openOptions } = renderDialog(makeJob([{ name: "REGION", required: true }], { REGION: "us-west-2" }));
    openOptions();

    expect(runBtn().disabled).toBe(false);
    expect(q.getByText("REGION=us-west-2")).toBeTruthy();
    expect(q.getByText("job env")).toBeTruthy();
  });

  // RD2 — the headline is the at-a-glance summary, and it counts the two outstanding
  // states together: an operator wants "how much is left", not a taxonomy.
  it("summarises readiness as a count over every declared input", () => {
    const { q } = renderDialog(
      makeJob([
        { name: "TARGET_ENV", required: true },
        { name: "REPLICAS", required: true, default: "3" },
        { name: "NOTE" },
      ]),
    );

    // NOTE is optional and empty — nothing is wanted from it, so it counts as ready.
    expect(q.getByText("1 of 3 ready")).toBeTruthy();
    expect(q.getByText("Needs a value")).toBeTruthy();
    expect(q.getByText("Using a default")).toBeTruthy();
    expect(q.getByText("Optional")).toBeTruthy();
  });

  // 2.7.2 — the folded line said "none declared" beside a rail listing them.
  it("counts what the job hands the run anyway in the folded line", () => {
    const { q } = renderDialog(makeJob([], { MODE: "full", REGION: "eu" }));
    expect(q.getByText("2 declared")).toBeTruthy();
    // A fixed value that answers a question is counted once, with the questions.
    const asks = renderDialog(makeJob([{ name: "REGION", label: "Region" } as JobPrompt], { MODE: "full", REGION: "eu" }));
    expect(asks.q.getByText(/^1 declared · /)).toBeTruthy();
    expect(q.queryByText("none declared")).toBeNull();
  });

  // RU-4/RU-5 — the section itself survives a job with no declared prompts (it
  // carries the per-run overrides), but it holds no answers panel and stays
  // collapsed, and the one-click run (RV-Q2) is untouched.
  it("renders no answers panel, and no gate, when the job declares none", () => {
    const { q, runBtn } = renderDialog(makeJob([]));

    expect(q.getByText("What the script receives")).toBeTruthy();
    expect(q.getByText("none declared")).toBeTruthy();
    expect(q.queryByText(/ready$/)).toBeNull();
    expect(runBtn().disabled).toBe(false);
    expect(runBtn().textContent).toBe("Run now");
  });

  // RD4 — the author's label leads and the raw env var name moves to the tooltip, so a
  // non-technical operator reads "Target environment" rather than TARGET_ENV. The name
  // stays reachable on the audit line, which is why nothing is lost by demoting it.
  it("leads with the author's label and keeps the variable name on the tooltip", () => {
    const { q } = renderDialog(makeJob([{ name: "TARGET_ENV", label: "Target environment", required: true }]));

    const label = q.getByText("Target environment");
    expect(label.getAttribute("title")).toBe("TARGET_ENV");
    expect(q.queryByText("TARGET_ENV")).toBeNull();
  });

  // Regression — `prompts`/`env` are DETAIL-only, and the Jobs list row that opens this
  // dialog carries neither. The dialog must fetch its own detail; when it didn't, the
  // whole run-input surface silently rendered nothing in the real app while unit tests
  // (which hand the component a job prop directly) stayed green.
  it("renders inputs that arrive from the detail fetch, not just from the job prop", async () => {
    detailResponse = makeJob([{ name: "TARGET_ENV", required: true }], { REGION: "eu-1" });

    // The job prop is a LIST row: no prompts, no env — exactly what Jobs.tsx passes.
    const { q, runBtn } = renderDialog({ id: 1, name: "deploy-api", type: "bash", scope: "Prod" } as unknown as Job);

    // RU-4/RU-5 — wait on the INPUT, not the section title: the "Run inputs" fold
    // renders from the first paint now (it carries the overrides editor), so
    // waiting for the title would no longer wait for the fetch at all and this
    // regression test would pass without the detail ever arriving.
    await vi.waitFor(() => expect(q.getByLabelText("TARGET_ENV")).toBeTruthy());
    expect(runBtn().disabled).toBe(true);
    expect(q.getByText(/1 answer is still missing/)).toBeTruthy();
  });

  // UDV2/UDV8 — answers (including an untouched default) ride the per-run env override.
  it("submits prompt answers as per-run env overrides", async () => {
    const { onRun, runBtn, openOptions } = renderDialog(makeJob([{ name: "REPLICAS", required: true, default: "3" }]));
    openOptions();

    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // RC-2 — the last button is now the window's Confirm & run
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());

    expect(onRun.mock.calls[0][1]).toEqual({ REPLICAS: "3" });
  });

  // T3.3/JR-Q10 — a `block` job must HIDE the escape, not offer one the server will
  // reject. Offering a checkbox that only produces a 422 is worse than offering none.
  it("a block-enforcement job gates with no escape", () => {
    detailResponse = {
      ...makeJob([{ name: "TARGET_ENV", required: true }]),
      promptEnforcement: "block",
    };
    const { q, runBtn } = renderDialog({ id: 1, name: "deploy-api", type: "bash", scope: "Prod" } as unknown as Job);

    return vi.waitFor(() => {
      expect(runBtn().disabled).toBe(true);
      expect(q.queryByRole("checkbox")).toBeNull();
      expect(runBtn().textContent).toContain("1 answer still needed");
      expect(q.getByText(/There is no override/)).toBeTruthy();
    });
  });

  // A warn job keeps the escape — enforcement is opt-in and must not leak.
  it("a warn-enforcement job still offers the escape", async () => {
    detailResponse = {
      ...makeJob([{ name: "TARGET_ENV", required: true }]),
      promptEnforcement: "warn",
    };
    const { q, runBtn, openOptions } = renderDialog({ id: 1, name: "deploy-api", type: "bash", scope: "Prod" } as unknown as Job);

    await vi.waitFor(() => expect(q.getByRole("checkbox")).toBeTruthy());
    openOptions();
    fireEvent.click(q.getByRole("checkbox"));
    expect(runBtn().disabled).toBe(false);
  });

  // T2.4 — the audit payload records how the operator arrived here. This is the Phase-2
  // field that makes "was warned and proceeded" distinguishable from "nobody looked".
  it("sends promptAnswers provenance and promptAcknowledged when the escape is used", async () => {
    const { onRun, q, runBtn, openOptions } = renderDialog(
      makeJob([
        { name: "TARGET_ENV", required: true },
        { name: "REPLICAS", required: true, default: "3" },
      ]),
    );

    openOptions();
    fireEvent.click(q.getByRole("checkbox"));
    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // RC-2 — the last button is now the window's Confirm & run
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());

    const audit = onRun.mock.calls[0][5];
    expect(audit?.promptAcknowledged).toBe(true);
    // TARGET_ENV has no value at all, so it contributes no provenance entry.
    expect(audit?.promptAnswers).toEqual({ REPLICAS: "default" });
  });

  it("does not claim an acknowledgment when nothing was unfilled", async () => {
    const { onRun, runBtn, openOptions } = renderDialog(makeJob([{ name: "REPLICAS", required: true, default: "3" }]));
    openOptions();

    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // RC-2 — the last button is now the window's Confirm & run
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());

    expect(onRun.mock.calls[0][5]?.promptAcknowledged).toBe(false);
  });
});

// RD5 — a job may declare many inputs. Pagination keeps the primary action reachable,
// and the filter is what keeps pagination honest: neither may let a required input hide.
describe("RunDialog — many run inputs", () => {
  const manyPrompts = (n: number, required = true): JobPrompt[] =>
    Array.from({ length: n }, (_, i) => ({ name: `VAR_${i + 1}`, required }));

  it("does not paginate a list that fits", () => {
    const { q } = renderDialog(makeJob(manyPrompts(5)));

    expect(q.queryByRole("button", { name: /Next →/ })).toBeNull();
    expect(q.getByLabelText("VAR_5")).toBeTruthy();
  });

  it("paginates a long list and pages through it", () => {
    const { q } = renderDialog(makeJob(manyPrompts(8)));

    expect(q.getByText("1–5 of 8")).toBeTruthy();
    expect(q.getByLabelText("VAR_1")).toBeTruthy();
    expect(q.queryByLabelText("VAR_6")).toBeNull();

    fireEvent.click(q.getByRole("button", { name: /Next →/ }));

    expect(q.getByText("6–8 of 8")).toBeTruthy();
    expect(q.getByLabelText("VAR_6")).toBeTruthy();
    expect(q.queryByLabelText("VAR_1")).toBeNull();
  });

  // The whole safety argument for paginating a form: an input the operator cannot
  // currently see must still be counted, and must still be reachable.
  it("counts and names an outstanding input that is on another page", () => {
    const { q, runBtn } = renderDialog(makeJob(manyPrompts(8)));

    expect(q.getByText("0 of 8 ready")).toBeTruthy();
    expect(runBtn().disabled).toBe(true);
    // VAR_8 is on page 2, and the gate below the list still names it.
    expect(q.getByText(/VAR_8/)).toBeTruthy();
  });

  it("collapses the list to just what is outstanding", () => {
    const prompts: JobPrompt[] = [
      ...manyPrompts(6, false).map((p) => ({ ...p, default: "x" })),
      { name: "NEEDED", required: true },
    ];
    const { q } = renderDialog(makeJob(prompts));

    fireEvent.click(q.getByRole("checkbox", { name: /Show only what needs an answer/ }));

    expect(q.getByLabelText("NEEDED")).toBeTruthy();
    expect(q.queryByLabelText("VAR_1")).toBeNull();
    // One row left, so the pager goes away with it.
    expect(q.queryByRole("button", { name: /Next →/ })).toBeNull();
  });
});

// FX-6 / FX-10 — where the commit zone lives, and what may be in it.
//
// FX-6: "Where it runs" expands into a full targeting form, so it must scroll
// with the answers rather than sit in the pinned bar, which used to paint over
// them. FX-10 then replaced the hand-rolled sticky bar with Modal's `footer`,
// which pins by living OUTSIDE the scrollport rather than by being sticky inside
// it — so the assertion is now "not in the thing that scrolls", which is the
// property that actually makes overlap impossible.
describe("RunDialog — commit bar layout", () => {
  /** The element that scrolls: the nearest ancestor with overflowY auto. */
  const scrollport = (el: Element | null): HTMLElement | null => {
    for (let n = el?.parentElement ?? null; n; n = n.parentElement) {
      if (n.style.overflowY === "auto") return n;
    }
    return null;
  };

  it("keeps the targeting fold in the scrolling body, expanded or not", () => {
    const { q, openOptions } = renderDialog(makeJob([{ name: "TARGET_ENV", required: true }]));

    const fold = q.getByRole("button", { name: /Where it runs/ });
    expect(scrollport(fold)).not.toBeNull();

    openOptions();
    // The expanded targeting form scrolls with the answers rather than growing a
    // pinned bar over them.
    expect(scrollport(q.getByText("Target scope"))).not.toBeNull();
  });

  // RU-2 — what must stay pinned is what the operator has to REACH: the buttons and
  // the escape checkbox that ungates them. The consequence prose moved into the
  // answers panel, beside the rows it names, so it now scrolls with them.
  it("pins the action row and the escape outside the scrollport, prose with the answers", () => {
    const { q, runBtn } = renderDialog(makeJob([{ name: "TARGET_ENV", required: true }]));

    expect(scrollport(runBtn())).toBeNull();
    expect(scrollport(q.getByRole("checkbox"))).toBeNull();
    expect(scrollport(q.getByText(/1 answer is still missing/))).not.toBeNull();
  });

  // RU-1 — and the recap sentence is pinned too: "what will this do" must be
  // answerable without scrolling, at any moment.
  it("pins the recap line outside the scrollport", () => {
    const { q } = renderDialog(makeJob([]));

    expect(scrollport(q.getByText(/all 2 hosts in Prod|its targets in Prod/))).toBeNull();
  });

  // The residual FX-6 exposure this closes: the warning names every unfilled
  // input, so it is unbounded. Inside a sticky bar a long list could regrow the
  // bar over the answers. RU-2 removes the exposure at the source — the unbounded
  // list is no longer in the footer at all, so the footer's height is now fixed by
  // the recap line, the one-line escape and the buttons.
  it("cannot be pushed over the answers by a long list of missing inputs", () => {
    const many = Array.from({ length: 12 }, (_, i) => ({ name: `VERY_LONG_INPUT_NAME_${i + 1}`, required: true }));
    const { q, runBtn } = renderDialog(makeJob(many));

    // The unbounded list scrolls with the answers it names…
    expect(scrollport(q.getByText(/12 answers are still missing/))).not.toBeNull();
    // …while the commit zone stays outside the scrollport, bounded.
    expect(scrollport(runBtn())).toBeNull();
    // The answers panel is still in the scrolling body, not underneath a bar.
    expect(scrollport(q.getByText("What the script receives"))).not.toBeNull();
    // The recap carries only the compact count, never the list.
    expect(q.getByText("12 answers missing")).toBeTruthy();
  });
});

// RU-1 — the recap line. It is built from the same live state submit() reads, so
// these tests are really asserting that it cannot drift from the run.
describe("RunDialog — the recap line", () => {
  const recap = (q: ReturnType<typeof within>) =>
    (q.getByText("deploy-api").parentElement as HTMLElement).textContent ?? "";

  it("states target, runner and timing for a default run", () => {
    const { q } = renderDialog(makeJob([]));

    const line = recap(q);
    expect(line).toContain("deploy-api");
    expect(line).toContain("Prod");
    // LR-50 — nobody picks an executor; the line names who may take the run.
    expect(line).toContain("on any runner");
    expect(line).not.toContain("via ");
    expect(line).toContain("now");
  });

  it("names an agent for a run type only an agent can run", () => {
    const ansible = { id: 2, name: "deploy-api", type: "ansible", scope: "Prod", prompts: [] } as unknown as Job;
    const { q } = renderDialog(ansible);

    expect(recap(q)).toContain("on an agent");
  });

  // 2.5.7 RK-17: the claim counts the run's connect-as key too (a restricted
  // one goes only to its assigned runners), without making the run an agent's.
  it("names the connect-as key a runner must be able to be handed", () => {
    const job = { ...makeJob([]), sshCredential: "deploy" } as unknown as Job;
    const { q } = renderDialog(job);
    expect(recap(q)).toContain("on any runner that may be handed deploy");
  });

  it("carries the missing-answer count", () => {
    const { q } = renderDialog(makeJob([{ name: "TARGET_ENV", required: true }]));

    expect(recap(q)).toContain("1 answer missing");
    fireEvent.change(q.getByLabelText("TARGET_ENV"), { target: { value: "prod" } });
    expect(recap(q)).not.toContain("answer missing");
  });
});

// RU-4..RU-8 — the regrouping. These assert WHERE things are, which is the whole
// deliverable of Phase B: nothing about what a run submits changed.
describe("RunDialog — section structure (RU)", () => {
  // Disclosure bars render as buttons whose text is "▶ <title><summary>", so match
  // the title anywhere and report it in DOM order.
  const NAMES = ["What the script receives", "Where it runs", "How it logs in", "When it runs", "Advanced"];
  const sectionTitles = (q: ReturnType<typeof within>): string[] =>
    q
      .getAllByRole("button")
      .map((b: HTMLElement) => NAMES.find((n: string) => (b.textContent ?? "").includes(n)))
      .filter((n: string | undefined): n is string => Boolean(n));

  // "When to run" is promoted above Advanced: timing is an everyday question and
  // it used to sit below ansible's verbosity selector.
  it("orders the five sections inputs → targets → method → timing → advanced", () => {
    const { q } = renderDialog(makeJob([{ name: "TARGET_ENV", required: true }]));

    expect(sectionTitles(q)).toEqual(["What the script receives", "Where it runs", "How it logs in", "When it runs", "Advanced"]);
  });

  // 2.7.0 — the seam moved: Where it runs says where the run goes AND who
  // takes it (Runs on), as the composer's part of that name does; How it logs
  // in holds the identity alone.
  it("splits where and by whom (Where it runs) from as whom (How it logs in)", () => {
    const { q, openTargets, openMethod } = renderDialog(makeJob([]));
    openTargets();
    expect(q.getByText("Target scope")).toBeTruthy();
    expect(q.getByText("Runs on")).toBeTruthy();
    expect(q.queryByText(/^Connect as/)).toBeNull();
    openMethod();
    expect(q.getByText("Connect as · Log in with key")).toBeTruthy();
    // LR-50 — the executor is not a field any more, here or anywhere.
    expect(q.queryByText("Executor")).toBeNull();
  });

  it("has no How it logs in section on a terraform run, and still says who takes it", () => {
    const tf = { id: 3, name: "infra", type: "terraform", scope: "Prod", executor: "runner", prompts: [] } as unknown as Job;
    const { q, openTargets } = renderDialog(tf);
    expect(q.queryByRole("button", { name: /How it logs in/ })).toBeNull();
    // The collapsed Where it runs line names the runner, which Method's used to.
    expect(q.getByRole("button", { name: /Where it runs.*on an agent/ })).toBeTruthy();
    openTargets();
    expect(q.getByText("Runs on")).toBeTruthy();
  });

  // RU-5, 2.7.0 — a value for this run is added in What the script receives,
  // through its one Add control; there is no nested override editor, and
  // nothing of the kind in Advanced.
  it("adds a value for this run in What the script receives and not in Advanced", () => {
    const { q, openAdvanced } = renderDialog(makeJob([{ name: "TARGET_ENV", required: true }]));

    const add = within(q.getByLabelText("Add something for this run"));
    expect(add.getByRole("option", { name: "Value for this run" })).toBeTruthy();
    expect(q.queryByRole("button", { name: /Add an override/ })).toBeNull();
    openAdvanced();
    expect(q.queryByText("Environment overrides")).toBeNull();
  });

  // RU-8/RU-Q5 — opening "When to run" is now recorded, so History can tell a run
  // whose timing was considered from one where the default was never looked at.
  it("records when-to-run in the audit once the section is opened", async () => {
    const { onRun, q, runBtn } = renderDialog(makeJob([]));

    fireEvent.click(q.getByRole("button", { name: /When it runs/ }));
    fireEvent.click(runBtn());
    fireEvent.click(runBtn());
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());

    expect(onRun.mock.calls[0][5]?.reviewedSections).toContain("when-to-run");
  });

  it("omits when-to-run when the section was never opened", async () => {
    const { onRun, runBtn } = renderDialog(makeJob([]));

    fireEvent.click(runBtn());
    fireEvent.click(runBtn());
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());

    expect(onRun.mock.calls[0][5]?.reviewedSections ?? []).not.toContain("when-to-run");
  });
});

// RU-10/RU-11 — helpers on engagement. The classification is by CONSEQUENCE:
// "what the control does" hides at rest, "what could go wrong or leak" never does.
describe("RunDialog — helper visibility (RU)", () => {
  // The host picker only renders against a scope that HAS hosts.
  const scoped = [{ id: "s1", scope: "Prod", hosts: ["web-1", "web-2"] }] as unknown as ComponentProps<
    typeof RunDialog
  >["scopes"];
  const renderScoped = () => {
    const { container } = render(
      <RunDialog
        job={makeJob([])}
        scopes={scoped}
        busy={false}
        onCancel={vi.fn()}
        onRun={vi.fn<OnRun>(async () => ({ ok: true }))}
        onDone={vi.fn()}
      />,
    );
    const q = within(container);
    fireEvent.click(q.getByRole("button", { name: /Where it runs/ }));
    fireEvent.click(q.getByRole("button", { name: /How it logs in/ }));
    return q;
  };

  it("hides the host-subset semantics until the subset is switched on", () => {
    const q = renderScoped();

    expect(q.queryByText(/Runs on all/)).toBeNull();
    fireEvent.click(q.getByRole("checkbox", { name: /Limit to specific hosts/ }));
    // Switching it on makes the field non-default, so its semantics appear.
    expect(q.getByText(/Select at least one host/)).toBeTruthy();
  });

  // The danger arm is unsuppressible in FormField itself — an empty subset is a
  // verdict, not a description, and it must survive the engaged classification.
  it("keeps the invalid-subset verdict visible without focus", () => {
    const q = renderScoped();

    fireEvent.click(q.getByRole("checkbox", { name: /Limit to specific hosts/ }));
    fireEvent.blur(q.getByRole("checkbox", { name: /Limit to specific hosts/ }));

    expect(q.getByText(/Select at least one host/)).toBeTruthy();
  });

  // Secret hygiene is the other always-on class: the operator who most needs the
  // caveat is precisely the one not engaging with the field.
  it("keeps both plaintext caveats on permanently", () => {
    const { q, openAdvanced } = renderDialog(makeJob([{ name: "TARGET_ENV", required: true }]));

    expect(q.getByText(/never paste a password or key/)).toBeTruthy();
    openAdvanced();
    // The ansible extra-vars process-list warning is a leak warning, not a
    // description, so it is always-on too (this job is bash — assert on the
    // inputs caveat, which covers the override editor as well).
    expect(q.getByText(/never paste a password or key/)).toBeTruthy();
  });
});

// RU-13/RU-14 — the rail. Every other test in this file runs at jsdom's default
// 1024px and lands in the stacked branch, which is exactly the point: the rail
// path gets NO incidental coverage, so everything it needs is asserted here
// behind an explicit viewport.
describe("RunDialog — rail layout (RU)", () => {
  const setViewport = (width: number) => {
    Object.defineProperty(window, "innerWidth", { value: width, configurable: true, writable: true });
    act(() => {
      window.dispatchEvent(new Event("resize"));
    });
  };
  afterEach(() => setViewport(1024));

  const railScopes = [
    { id: "s1", scope: "Prod", hosts: ["web-1", "web-2"], groups: [{ name: "webservers", hostCount: 2 }] },
  ] as unknown as ComponentProps<typeof RunDialog>["scopes"];
  const renderRail = (job: Job) => {
    setViewport(1600);
    const onRun = vi.fn<OnRun>(async () => ({ ok: true }));
    const { container } = render(
      <RunDialog job={job} scopes={railScopes} busy={false} onCancel={vi.fn()} onRun={onRun} onDone={vi.fn()} />,
    );
    const q = within(container);
    const runBtn = () => {
      const buttons = q.getAllByRole("button");
      return buttons[buttons.length - 1] as HTMLButtonElement;
    };
    // RS-3 — several group titles ("Where it runs") deliberately match the
    // dialog's own section headers, so rail assertions must be scoped or they
    // match the left-hand pane instead. The rail is the subtree owning the
    // "This run" eyebrow.
    const rail = () => within(q.getByText("This run").parentElement as HTMLElement);
    return { onRun, q, runBtn, rail };
  };
  const ansible = () =>
    ({ id: 2, name: "site-playbook", type: "ansible", scope: "Prod", executor: "runner", prompts: [] }) as unknown as Job;

  it("renders the rail with the recap, and exactly one commit zone", () => {
    const { q } = renderRail(ansible());

    expect(q.getByText("This run")).toBeTruthy();
    // One recap, one Run button — the footer did not render alongside the rail.
    expect(q.getAllByText("site-playbook")).toHaveLength(1);
    expect(q.getAllByRole("button", { name: /Run now/ })).toHaveLength(1);
  });

  // RU-14's whole point: the deviations list is LIVE. Today-before-this it was
  // visible only inside the confirm window, after the first press of Run.
  it("shows a deviation row the moment a setting changes, before any press of Run", () => {
    const { q } = renderRail(ansible());

    expect(q.queryByText("Check mode")).toBeNull();
    fireEvent.click(q.getByRole("button", { name: /Advanced/ }));
    fireEvent.click(q.getByRole("checkbox", { name: /Check mode/ }));

    // The rail row: LABEL + detail, live.
    expect(q.getByText("Check mode", { selector: "div" })).toBeTruthy();
    expect(q.getByText(/dry run — applies nothing/)).toBeTruthy();
  });

  // RU-Q7 — the confirm window is NOT replaced by the rail. It still fences a
  // deviating run and still writes the `confirmation` audit key.
  it("keeps the deviation confirm window on a deviating run", async () => {
    const { onRun, q, runBtn } = renderRail(ansible());

    fireEvent.click(q.getByRole("button", { name: /Advanced/ }));
    fireEvent.click(q.getByRole("checkbox", { name: /Check mode/ }));
    fireEvent.click(runBtn());

    expect(q.getByText(/Confirm run — site-playbook/)).toBeTruthy();
    expect(onRun).not.toHaveBeenCalled();

    fireEvent.click(q.getByRole("button", { name: /Confirm & run/ }));
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls[0][5]?.reviewedSections).toContain("confirmation");
  });

  // RS-3 — the rail renders the SUMMARY now, not the deviations list. The bug it
  // fixes: a stock job with a filled answer produced an empty rail, because
  // "what did I change" and "what will this use" are different questions and
  // only the first was being answered.
  it("states a stock run in full, with no deviations anywhere", () => {
    const { rail } = renderRail(ansible());
    const r = rail();

    // All three always-on groups, on a run where nothing was touched.
    expect(r.getByText("What the script receives")).toBeTruthy();
    expect(r.getByText("Where it runs")).toBeTruthy();
    expect(r.getByText("How it logs in")).toBeTruthy();
    expect(r.getByText("When it runs")).toBeTruthy();
    // Advanced is the one group that vanishes when unused.
    expect(r.queryByText("Advanced")).toBeNull();
    // ...and it says what it will actually use, not merely that nothing changed.
    // Scoped to the group: the recap sentence above the summary also says "now",
    // which is the point — they answer from one state and agree.
    const whenGroup = within(r.getByText("When it runs").parentElement as HTMLElement);
    expect(whenGroup.getByText("now")).toBeTruthy();
    expect(r.getByText("Prod")).toBeTruthy();
  });

  it("keeps the Answers header for a job that declares no prompts", () => {
    // A silently missing group reads as "didn't load", not "nothing to say".
    const { rail } = renderRail(ansible());
    expect(rail().getByText("Asks for nothing")).toBeTruthy();
    expect(rail().getByText("and receives nothing declared")).toBeTruthy();
  });

  it("shows an answer's VALUE in the rail as it is typed, before any press of Run", () => {
    // The RU-14 "live" property, extended from settings to answers — and the
    // value, not just the name: naming an override without saying what it was
    // set to is the gap this band closed.
    const withPrompt = {
      ...ansible(),
      prompts: [{ name: "TARGET_ENV", required: false }],
    } as unknown as Job;
    const { q, rail } = renderRail(withPrompt);

    expect(rail().queryByText("staging")).toBeNull();
    fireEvent.change(q.getByLabelText(/TARGET_ENV/), { target: { value: "staging" } });
    expect(rail().getByText("staging")).toBeTruthy();
  });

  it("still shows a changed setting, now inside the summary", () => {
    const { q, rail } = renderRail(ansible());

    expect(rail().queryByText("Advanced")).toBeNull();
    fireEvent.click(q.getByRole("button", { name: /Advanced/ }));
    fireEvent.click(q.getByRole("checkbox", { name: /Check mode/ }));
    // The Advanced group appears with it — it was absent a moment ago.
    expect(rail().getByText("Advanced")).toBeTruthy();
    expect(rail().getByText(/dry run — applies nothing/)).toBeTruthy();
  });

  it("falls back to the stacked footer below the breakpoint", () => {
    setViewport(1100);
    const { container } = render(
      <RunDialog
        job={ansible()}
        scopes={railScopes}
        busy={false}
        onCancel={vi.fn()}
        onRun={vi.fn<OnRun>(async () => ({ ok: true }))}
        onDone={vi.fn()}
      />,
    );
    const q = within(container);

    expect(q.queryByText("This run")).toBeNull();
    // The recap still renders — Phase A is the narrow fallback, not a loss.
    expect(q.getByText("site-playbook")).toBeTruthy();
  });
});

// RP-1/RP-2/RP-3/RP-Q4 — run parity: an ansible run gets the same targeting
// controls as a shell run, worded for what it actually does, and the raw
// --limit escape hatch excludes them rather than silently combining.
describe("RunDialog — SSH↔Ansible parity (RP)", () => {
  const scopes = [
    { id: "s1", scope: "Prod", hosts: ["web-1", "web-2"], groups: [{ name: "webservers", hostCount: 2 }] },
  ] as unknown as ComponentProps<typeof RunDialog>["scopes"];

  const renderFor = (job: Job) => {
    const onRun = vi.fn<OnRun>(async () => ({ ok: true }));
    const { container } = render(
      <RunDialog job={job} scopes={scopes} busy={false} onCancel={vi.fn()} onRun={onRun} onDone={vi.fn()} />,
    );
    const q = within(container);
    const runBtn = () => {
      const buttons = q.getAllByRole("button");
      return buttons[buttons.length - 1] as HTMLButtonElement;
    };
    fireEvent.click(q.getByRole("button", { name: /Where it runs/ }));
    // 2.7.0: a terraform run has no login of its own, and no such section.
    const how = q.queryByRole("button", { name: /How it logs in/ });
    if (how) fireEvent.click(how);
    // RU-6 — the raw --limit moved to Advanced (it was labelled "(advanced)" while
    // living in Where it runs); its mutual exclusion with the chips is state-level,
    // so the guard has to keep working ACROSS the two folds. Opening both is what
    // lets these tests still assert that.
    const openAdv = () => fireEvent.click(q.getByRole("button", { name: /Advanced/ }));
    return { onRun, q, runBtn, openAdv };
  };

  const ansibleJob = () =>
    ({ id: 2, name: "site-playbook", type: "ansible", scope: "Prod", executor: "runner", prompts: [] }) as unknown as Job;

  // RP-1 — the whole point: the host picker used to be hidden for ansible and
  // replaced with a static "applies to SSH runs" note.
  it("offers the host subset to an ansible run and says what it does", () => {
    const { q } = renderFor(ansibleJob());

    expect(q.getByText(/Limit to specific hosts in/)).toBeTruthy();
    expect(q.queryByText(/Host selection applies to SSH runs/)).toBeNull();

    fireEvent.click(q.getByRole("checkbox", { name: /Limit to specific hosts/ }));
    fireEvent.click(q.getByRole("checkbox", { name: "web-1" }));

    expect(q.getByText(/Ansible: passes the 1 selected host as --limit/)).toBeTruthy();
  });

  it("submits an ansible host subset as targetHosts", async () => {
    const { onRun, q, runBtn } = renderFor(ansibleJob());

    fireEvent.click(q.getByRole("checkbox", { name: /Limit to specific hosts/ }));
    fireEvent.click(q.getByRole("checkbox", { name: "web-2" }));
    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // RC-2 — the last button is now the window's Confirm & run

    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls[0][2]).toEqual(["web-2"]);
  });

  // 2.7.0 — the job's own target (jobs.target_host) is what the server falls
  // back to when a run names no subset. The dialog read only its own pickers
  // and said "the whole inventory" about a run limited to it.
  describe("a job that names its own target", () => {
    const pinned = (type: string, host = "web-1") =>
      ({ id: 4, name: "site-playbook", type, scope: "Prod", host, executor: "runner", prompts: [] }) as unknown as Job;
    const recap = (q: ReturnType<typeof within>) => q.getAllByText(/the job's own target/).map((n: HTMLElement) => n.textContent ?? "");

    it("says the run targets it, with nothing ticked", () => {
      const { q } = renderFor(pinned("ansible"));

      expect(q.getByText(/Targets web-1 only: the target this job names, passed as --limit/)).toBeTruthy();
      expect(q.queryByText(/Targets the whole Prod inventory/)).toBeNull();
      expect(q.queryByText(/all 2 hosts/)).toBeNull();
      expect(recap(q).some((t: string) => t.includes("web-1 in Prod (the job's own target)"))).toBe(true);
      expect(q.getByText(/web-1 \(the job's target\)/)).toBeTruthy();
    });

    it("words a shell run as running on it", () => {
      const { q } = renderFor(pinned("bash"));

      expect(q.getByText(/Runs on web-1 only: the target this job names/)).toBeTruthy();
      expect(q.queryByText(/Runs on all 2 hosts/)).toBeNull();
    });

    it("gives way to a subset picked for this run, and says what it replaced", () => {
      const { q, runBtn } = renderFor(pinned("ansible"));

      fireEvent.click(q.getByRole("checkbox", { name: /Limit to specific hosts/ }));
      expect(q.getByText(/or untick to run on web-1, the job's own target/)).toBeTruthy();
      fireEvent.click(q.getByRole("checkbox", { name: "web-2" }));

      expect(q.getByText(/Ansible: passes the 1 selected host as --limit/)).toBeTruthy();
      expect(q.queryByText(/Targets web-1 only/)).toBeNull();
      expect(q.getAllByText(/1 selected host in Prod/).length).toBeGreaterThan(0);
      fireEvent.click(runBtn()); // the confirmation window lists what this run changes
      expect(q.getAllByText(/replaces the job's own target, web-1, for this run/).length).toBeGreaterThan(0);
    });

    it("gives way to a raw --limit on an ansible run", () => {
      const { q, openAdv } = renderFor(pinned("ansible"));

      openAdv();
      fireEvent.change(q.getByPlaceholderText(/webservers:&staged/), { target: { value: "web-2" } });

      expect(q.queryByText(/Targets web-1 only/)).toBeNull();
      expect(q.getAllByText(/--limit web-2 in Prod/).length).toBeGreaterThan(0);
    });

    it("says the run is refused when the scope lists no host of that name", () => {
      const { q } = renderFor(pinned("ansible", "webservers"));

      expect(q.getByText(/names webservers as its target, and Prod lists no host of that name: the run is refused/)).toBeTruthy();
    });

    // 2.7.0 — a job may name inventory groups in place of one host.
    const grouped = (type: string, groups: string[]) =>
      ({ id: 5, name: "site-playbook", type, scope: "Prod", targetGroups: groups, executor: "runner", prompts: [] }) as unknown as Job;

    it("says an ansible run is limited to the job's groups", () => {
      const { q } = renderFor(grouped("ansible", ["webservers"]));

      expect(q.getByText(/Targets webservers only: the group this job names, passed as --limit/)).toBeTruthy();
      expect(q.queryByText(/all 2 hosts/)).toBeNull();
      expect(recap(q).some((t: string) => t.includes("webservers in Prod (the job's own target)"))).toBe(true);
    });

    it("says a shell run goes to the groups' hosts", () => {
      const { q } = renderFor(grouped("bash", ["webservers"]));

      expect(q.getByText(/Runs on the hosts of webservers only: the group this job names/)).toBeTruthy();
    });

    it("says the run is refused when the inventory has no such group", () => {
      const { q } = renderFor(grouped("ansible", ["webservers", "retired"]));

      expect(q.getByText(/targets the group retired, and Prod's inventory has no group of that name: the run is refused/)).toBeTruthy();
    });

    it("gives way to groups picked for this run", () => {
      const { q, runBtn } = renderFor(grouped("ansible", ["webservers"]));

      fireEvent.click(q.getByRole("checkbox", { name: /Limit to specific hosts/ }));
      fireEvent.click(q.getByRole("checkbox", { name: "web-2" }));
      expect(q.queryByText(/Targets webservers only/)).toBeNull();
      fireEvent.click(runBtn());
      expect(q.getAllByText(/replaces the job's own target, webservers, for this run/).length).toBeGreaterThan(0);
    });

    it("leaves a terraform run's wording alone", () => {
      const { q } = renderFor(pinned("terraform"));

      expect(q.queryByText(/the job's own target/)).toBeNull();
      expect(q.queryByText(/the job's target/)).toBeNull();
    });

    it("changes nothing for a job that names none", () => {
      const { q } = renderFor(ansibleJob());

      expect(q.queryByText(/the job's own target/)).toBeNull();
      expect(q.getAllByText(/all 2 hosts in Prod/).length).toBeGreaterThan(0);
    });
  });

  // RP-2 — the group helper hardcoded "Ansible:" for every runner run, so a
  // terraform run claimed it was passing groups to a tool that never sees them.
  it("does not tell a terraform run it is passing groups to ansible", () => {
    const tf = { id: 3, name: "infra", type: "terraform", scope: "Prod", executor: "runner", prompts: [] } as unknown as Job;
    const { q } = renderFor(tf);

    fireEvent.click(q.getByRole("checkbox", { name: /Limit to inventory groups/ }));
    fireEvent.click(q.getByRole("checkbox", { name: /webservers/ }));

    expect(q.queryByText(/Ansible: passes/)).toBeNull();
    expect(q.getByText(/terraform does not consume group targeting/)).toBeTruthy();
  });

  // RP-Q4 — mutually exclusive, both directions, and the guard survives into
  // the submitted payload rather than living only in the disabled attribute.
  it("makes the raw --limit and the host/group pickers mutually exclusive", async () => {
    const { onRun, q, runBtn, openAdv } = renderFor(ansibleJob());
    openAdv();

    const rawLimit = q.getByPlaceholderText(/webservers/) as HTMLInputElement;
    fireEvent.change(rawLimit, { target: { value: "webservers:!quarantine" } });

    // Chips are locked out while a raw pattern is set...
    expect((q.getByRole("checkbox", { name: /Limit to specific hosts/ }) as HTMLInputElement).disabled).toBe(true);
    expect((q.getByRole("checkbox", { name: /Limit to inventory groups/ }) as HTMLInputElement).disabled).toBe(true);

    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // RC-2 — the last button is now the window's Confirm & run
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    // ...and only the raw pattern travels.
    expect(onRun.mock.calls[0][2]).toBeUndefined();
    expect(onRun.mock.calls[0][4]).toBe("webservers:!quarantine");
  });

  it("locks out the raw --limit while a host subset is picked", () => {
    const { q, openAdv } = renderFor(ansibleJob());
    openAdv();

    fireEvent.click(q.getByRole("checkbox", { name: /Limit to specific hosts/ }));

    expect((q.getByPlaceholderText(/webservers/) as HTMLInputElement).disabled).toBe(true);
  });

  // RU-6 — the chips' disabled tooltip used to say "below"; the field it points at
  // is now one fold away, and a stale direction is worse than none.
  it("points at Advanced options when the raw pattern locks the chips", () => {
    const { q, openAdv } = renderFor(ansibleJob());
    openAdv();

    fireEvent.change(q.getByPlaceholderText(/webservers/), { target: { value: "webservers:!quarantine" } });

    const hostsLabel = q.getByRole("checkbox", { name: /Limit to specific hosts/ }).closest("label");
    expect(hostsLabel?.getAttribute("title")).toContain("Advanced");
  });

  // RU-6 — and the pattern shows in the collapsed Advanced summary, so a raw
  // --limit can never be active with nothing on screen naming it.
  it("names an active raw --limit in the collapsed Advanced summary", () => {
    const { q, openAdv } = renderFor(ansibleJob());
    openAdv();

    fireEvent.change(q.getByPlaceholderText(/webservers/), { target: { value: "webservers:!quarantine" } });
    openAdv(); // collapse again

    // Exact text: the recap line (RU-1) also names the pattern, but as
    // "--limit … in Prod" — this asserts the summary's own bare fragment.
    expect(q.getByText("--limit webservers:!quarantine")).toBeTruthy();
  });

  // RP-10 — Phase 2 lifted the server's 422 for ansible, so the dialog offers
  // the identity fields there too, with copy that states the precedence: an
  // override is delivered as extra-vars, which BEAT the scope inventory.
  it("offers the connect-as identity fields to an ansible run", () => {
    const { q } = renderFor(ansibleJob());

    expect(q.getByText("Connect as · Log in with key")).toBeTruthy();
    expect(q.getByPlaceholderText("Inventory default user")).toBeTruthy();
    // 2.7.0: the two controls are named as the composer's two fields are.
    expect(q.getByRole("textbox", { name: "Connect as" })).toBeTruthy();
    expect(q.getByRole("combobox", { name: "Log in with key" })).toBeTruthy();

    // RU-11 — the RP-10 precedence copy is "what the control does", so it is
    // engaged rather than always-on: hidden while the field sits at its default,
    // present the moment the operator touches it. The words are unchanged.
    expect(q.queryByText(/beats that inventory for every host/)).toBeNull();
    fireEvent.focus(q.getByPlaceholderText("Inventory default user"));
    expect(q.getByText(/beats that inventory for every host/)).toBeTruthy();
  });

  it("submits an ansible run's connect-as identity", async () => {
    caps = { manageEnvVars: true, configureApp: false };
    knownKeys = ["prod-key"];
    const { onRun, q, runBtn } = renderFor(ansibleJob());

    fireEvent.change(q.getByPlaceholderText("Inventory default user"), { target: { value: "deploy" } });
    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // RC-2 — the last button is now the window's Confirm & run

    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls[0][7]).toEqual({ sshUser: "deploy", sshCredential: undefined });
  });

  // RP-Q2 — terraform keeps the block hidden: its providers authenticate, so
  // the server still 422s the fields and offering them would be a lie.
  it("still hides the connect-as identity fields for a terraform run", () => {
    const tf = { id: 3, name: "infra", type: "terraform", scope: "Prod", executor: "runner", prompts: [] } as unknown as Job;
    const { q } = renderFor(tf);

    expect(q.queryByText(/^Connect as/)).toBeNull();
  });

  // LR-50 — the Method section states the claim rule and offers no choice. A
  // job row that still carries an executor from before 2.3.0 reads the same as
  // one that never had it: the stored value is read by nothing.
  it("states who takes a shell run and offers no executor to pick", () => {
    for (const executor of [undefined, "ssh", "runner"]) {
      const job = { id: 4, name: "deploy", type: "bash", scope: "Prod", executor, prompts: [] } as unknown as Job;
      const { q } = renderFor(job);

      expect(q.getByText("Any runner that serves this scope")).toBeTruthy();
      expect(q.getByText(/an agent, or the local runner \(this server, over SSH\)/)).toBeTruthy();
      expect(q.queryByRole("button", { name: /^SSH/ })).toBeNull();
      expect(q.queryByRole("button", { name: /^Runner/ })).toBeNull();
      expect(q.queryByText(/Auto/)).toBeNull();
      cleanup();
    }
  });

  it("says an agent takes a run type that needs the local toolchain", () => {
    const { q } = renderFor(ansibleJob());

    expect(q.getByText("Any agent that serves this scope")).toBeTruthy();
    expect(q.getByText(/The local runner \(this server\) does not run ansible/)).toBeTruthy();
  });
});

// Phase 3 (RP-19) — advanced ansible options. Ansible-only, collapsed by
// default, and only sent when something was actually set.
describe("RunDialog — advanced ansible options (Phase 3)", () => {
  const scopes = [
    { id: "s1", scope: "Prod", hosts: ["web-1"], groups: [{ name: "webservers", hostCount: 1 }] },
  ] as unknown as ComponentProps<typeof RunDialog>["scopes"];

  const renderFor = (job: Job) => {
    const onRun = vi.fn<OnRun>(async () => ({ ok: true }));
    const { container } = render(
      <RunDialog job={job} scopes={scopes} busy={false} onCancel={vi.fn()} onRun={onRun} onDone={vi.fn()} />,
    );
    const q = within(container);
    const runBtn = () => {
      const buttons = q.getAllByRole("button");
      return buttons[buttons.length - 1] as HTMLButtonElement;
    };
    fireEvent.click(q.getByRole("button", { name: /Where it runs/ }));
    fireEvent.click(q.getByRole("button", { name: /How it logs in/ }));
    return { onRun, q, runBtn };
  };

  const ansibleJob = () =>
    ({ id: 2, name: "site-playbook", type: "ansible", scope: "Prod", executor: "runner", prompts: [] }) as unknown as Job;

  const openAnsible = (q: ReturnType<typeof within>) =>
    fireEvent.click(q.getByRole("button", { name: /Advanced/ }));

  it("offers the ansible set under Advanced for ansible runs only", () => {
    const { q } = renderFor(ansibleJob());
    openAnsible(q);
    expect(q.getByText(/Check mode/)).toBeTruthy();

    cleanup();
    const bash = { id: 1, name: "deploy", type: "bash", scope: "Prod", executor: "ssh", prompts: [] } as unknown as Job;
    const { q: q2 } = renderFor(bash);
    openAnsible(q2);
    // RU-5 — Advanced still exists for every run type, but now that the env
    // overrides moved to Run inputs there is genuinely nothing in it for a bash
    // run, and it says so rather than looking broken.
    expect(q2.getByText(/these options are ansible's/)).toBeTruthy();
    // …and the ansible flags don't leak onto a bash run.
    expect(q2.queryByText(/Check mode/)).toBeNull();
  });

  it("sends nothing when no option is set", async () => {
    const { onRun, runBtn } = renderFor(ansibleJob());

    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // RC-2 — the last button is now the window's Confirm & run
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls[0][8]).toBeUndefined();
  });

  it("submits the options an operator set", async () => {
    const { onRun, q, runBtn } = renderFor(ansibleJob());
    openAnsible(q);

    fireEvent.click(q.getByRole("checkbox", { name: /Check mode/ }));
    fireEvent.change(q.getByPlaceholderText(/only these tags/), { target: { value: "certs, config" } });
    fireEvent.change(q.getByPlaceholderText(/skip these tags/), { target: { value: "reboot" } });
    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // RC-2 — the last button is now the window's Confirm & run

    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    const opts = onRun.mock.calls[0][8];
    expect(opts?.ansibleCheck).toBe(true);
    expect(opts?.ansibleTags).toEqual(["certs", "config"]);
    expect(opts?.ansibleSkipTags).toEqual(["reboot"]);
  });

  // A dry run reads as an ordinary run everywhere else in the app, so the one
  // line that is always visible has to say it.
  it("names check mode in the always-visible collapsed summary", () => {
    const { q } = renderFor(ansibleJob());
    openAnsible(q);
    fireEvent.click(q.getByRole("checkbox", { name: /Check mode/ }));

    expect(q.getByRole("button", { name: /CHECK MODE/ })).toBeTruthy();
  });

  // The two connection vars belong to Connect as; `-e` is the same precedence
  // tier, so letting one through could make the run connect as someone other
  // than what its own record says. The server 422s it; the dialog blocks first.
  it("blocks an extra-var that would forge the run's identity", async () => {
    const { q, runBtn } = renderFor(ansibleJob());
    openAnsible(q);

    fireEvent.click(q.getByRole("button", { name: /Add extra-var/ }));
    fireEvent.change(q.getAllByPlaceholderText("KEY")[0], { target: { value: "ansible_user" } });

    expect(runBtn().disabled).toBe(true);
    expect(q.getByText(/is set by/)).toBeTruthy();
  });
});

// RV — visited-gating: a job with declared inputs cannot be run until "Where it
// runs" has been open at least once; a job without inputs keeps its one-click
// run. The review is recorded in the audit metadata so History can tell a
// reviewed manual run from an API call.
describe("RunDialog — section review gate (RV)", () => {
  it("gates Run behind viewing Where it runs when the job declares inputs", () => {
    const { runBtn, openOptions } = renderDialog(
      makeJob([{ name: "REPLICAS", required: true, default: "3" }]),
    );

    // The input itself is satisfied (default) — only the review gates.
    expect(runBtn().disabled).toBe(true);
    expect(runBtn().textContent).toBe("Review where it runs");

    openOptions();

    expect(runBtn().disabled).toBe(false);
    expect(runBtn().textContent).toBe("Run now");
  });

  it("keeps the gate satisfied after the section is closed again", () => {
    const { runBtn, openOptions } = renderDialog(
      makeJob([{ name: "REPLICAS", required: true, default: "3" }]),
    );

    openOptions(); // open…
    openOptions(); // …and close: visited means has-been-open, not is-open

    expect(runBtn().disabled).toBe(false);
  });

  it("does not gate a job with no declared inputs (RV-Q2: one-click runs)", () => {
    const { runBtn } = renderDialog(makeJob([]));

    expect(runBtn().disabled).toBe(false);
    expect(runBtn().textContent).toBe("Run now");
  });

  it("records the reviewed sections in the audit metadata", async () => {
    const { onRun, runBtn, openOptions, openAdvanced } = renderDialog(
      makeJob([{ name: "REPLICAS", required: true, default: "3" }]),
    );

    openOptions();
    openAdvanced();
    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // RC-2 — the last button is now the window's Confirm & run
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());

    expect(onRun.mock.calls[0][5]?.reviewedSections).toEqual(["variables", "targets", "method", "advanced", "confirmation"]);
  });

  it("records only what was actually visited", async () => {
    const { onRun, runBtn, openOptions } = renderDialog(
      makeJob([{ name: "REPLICAS", required: true, default: "3" }]),
    );

    openOptions();
    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // RC-2 — the last button is now the window's Confirm & run
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());

    expect(onRun.mock.calls[0][5]?.reviewedSections).toEqual(["variables", "targets", "method", "confirmation"]);
  });
});

// RC-2 — one confirmation for every run: a default-settings run opens the
// same confirmation window a deviating run does (the armed press-again path
// is gone), and the window names each deviation against the job's default.
describe("RunDialog — run confirmation (RC)", () => {
  it("a default-settings run opens the confirmation window and submits from it", async () => {
    const { onRun, q, runBtn } = renderDialog(makeJob([]));

    fireEvent.click(runBtn());
    expect(onRun).not.toHaveBeenCalled();
    expect(q.getByText("Confirm run — deploy-api")).toBeTruthy();
    expect(q.getByText(/No settings changed/)).toBeTruthy();

    fireEvent.click(q.getByRole("button", { name: "Confirm & run" }));
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls[0][5]?.reviewedSections).toContain("confirmation");
  });

  it("opens the deviation window instead when settings differ from the job's defaults", async () => {
    caps = { manageEnvVars: true, configureApp: false };
    const scopes = [
      { id: "s1", scope: "Prod", hosts: ["web-1", "web-2"] },
    ] as unknown as ComponentProps<typeof RunDialog>["scopes"];
    const onRun = vi.fn<OnRun>(async () => ({ ok: true }));
    const { container } = render(
      <RunDialog job={makeJob([])} scopes={scopes} busy={false} onCancel={vi.fn()} onRun={onRun} onDone={vi.fn()} />,
    );
    const q = within(container);
    fireEvent.click(q.getByRole("button", { name: /Where it runs/ }));
    fireEvent.click(q.getByRole("button", { name: /How it logs in/ }));
    fireEvent.click(q.getByRole("checkbox", { name: /Limit to specific hosts/ }));
    fireEvent.click(q.getByRole("checkbox", { name: "web-1" }));

    const buttons = () => q.getAllByRole("button");
    fireEvent.click(buttons()[buttons().length - 1]);

    // Not run — the window is up, naming the deviation.
    expect(onRun).not.toHaveBeenCalled();
    expect(q.getByText("Confirm run — deploy-api")).toBeTruthy();
    expect(q.getByText("Host subset")).toBeTruthy();
    expect(q.getByText(/1 of 2: web-1/)).toBeTruthy();

    fireEvent.click(q.getByRole("button", { name: "Confirm & run" }));
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls[0][2]).toEqual(["web-1"]);
    // The confirmation is part of the audit record.
    expect(onRun.mock.calls[0][5]?.reviewedSections).toContain("confirmation");
  });

  // RC-3 — every declared input is restated in the window, defaults included.
  // A default is the value nobody typed in this dialog, which is exactly why it
  // must be on screen before it is sent.
  it("lists every declared input in the confirmation window, even when it is a default", () => {
    const { q, runBtn, openOptions } = renderDialog(
      makeJob([
        { name: "REPLICAS", required: true, default: "3" },
        { name: "REGION", required: false, default: "eu-west" },
      ]),
    );
    openOptions();
    fireEvent.click(runBtn());

    expect(q.getByText("Confirm run — deploy-api")).toBeTruthy();
    const list = q.getByRole("list", { name: "Inputs this run will use" });
    const rows = within(list).getAllByRole("listitem");
    expect(rows).toHaveLength(2);
    expect(rows[0].textContent).toContain("REPLICAS");
    expect(rows[0].textContent).toContain("3");
    expect(rows[0].textContent).toContain("(default)");
    expect(rows[1].textContent).toContain("REGION");
    expect(rows[1].textContent).toContain("eu-west");
    // Nothing changed, and the window still says so beneath the inputs.
    expect(q.getByText(/No settings changed/)).toBeTruthy();
  });

  it("marks an operator-typed input as yours in the confirmation window", () => {
    const { q, runBtn, openOptions } = renderDialog(makeJob([{ name: "TARGET_ENV", required: true }]));
    openOptions();
    fireEvent.change(q.getByLabelText("TARGET_ENV"), { target: { value: "prod" } });
    fireEvent.click(runBtn());

    const list = q.getByRole("list", { name: "Inputs this run will use" });
    expect(list.textContent).toContain("TARGET_ENV");
    expect(list.textContent).toContain("prod");
    expect(list.textContent).toContain("(you)");
  });

  it("shows no inputs list when the job declares no prompts", () => {
    const { q, runBtn } = renderDialog(makeJob([]));
    fireEvent.click(runBtn());
    expect(q.queryByRole("list", { name: "Inputs this run will use" })).toBeNull();
  });

  it("Back returns to the form without running", () => {
    const scopes = [
      { id: "s1", scope: "Prod", hosts: ["web-1"] },
    ] as unknown as ComponentProps<typeof RunDialog>["scopes"];
    const onRun = vi.fn<OnRun>(async () => ({ ok: true }));
    const { container } = render(
      <RunDialog job={makeJob([])} scopes={scopes} busy={false} onCancel={vi.fn()} onRun={onRun} onDone={vi.fn()} />,
    );
    const q = within(container);
    fireEvent.click(q.getByRole("button", { name: /Where it runs/ }));
    fireEvent.click(q.getByRole("button", { name: /How it logs in/ }));
    fireEvent.click(q.getByRole("checkbox", { name: /Limit to specific hosts/ }));
    fireEvent.click(q.getByRole("checkbox", { name: "web-1" }));
    const buttons = () => q.getAllByRole("button");
    fireEvent.click(buttons()[buttons().length - 1]);

    fireEvent.click(q.getByRole("button", { name: "← Back" }));

    expect(onRun).not.toHaveBeenCalled();
    // The form is back, selection intact.
    expect(q.getByRole("checkbox", { name: "web-1" })).toBeTruthy();
    expect((q.getByRole("checkbox", { name: "web-1" }) as HTMLInputElement).checked).toBe(true);
  });

});

describe("RunDialog — reference preflight (T1.7)", () => {
  // The regression this pins: the preflight used to live INSIDE the "Where it
  // runs" disclosure, which unmounts its children while collapsed. The check
  // therefore never ran until the operator opened the fold — and an unresolvable
  // reference opening the fold is the entire point. Caught only by driving the
  // real app; every unit test passed with the check dead.
  it("springs the fold open and names the count while still collapsed", async () => {
    jobBindings = [{ kind: "secret", name: "RH8_BECOME_PASS", reference: "CRONOMICON_SECRET_RH8_BECOME_PASS" }];
    refVerdicts["secret RH8_BECOME_PASS"] = {
      kind: "secret",
      name: "RH8_BECOME_PASS",
      reference: "CRONOMICON_SECRET_RH8_BECOME_PASS",
      ok: false,
      outcome: "out_of_scope",
      reason: 'exists, but only in scope "Prod" — not visible from scope "Staging"',
      resolvedScope: null,
      otherScopes: ["Prod"],
    };
    const { q } = renderDialog(makeJob([]));
    // The count reaches the collapsed summary...
    await waitFor(() =>
      expect(q.getByRole("button", { name: /1 reference unresolved/ })).toBeTruthy(),
    );
    // ...and the fold opened itself, so the reason is on screen without a click.
    await waitFor(() =>
      expect(q.getAllByText(/only in scope "Prod"/).length).toBeGreaterThan(0),
    );
  });

  it("stays quiet when every reference resolves", async () => {
    jobBindings = [{ kind: "var", name: "REGION", reference: "CRONOMICON_VAR_REGION" }];
    refVerdicts["var REGION"] = {
      kind: "var",
      name: "REGION",
      reference: "CRONOMICON_VAR_REGION",
      ok: true,
      outcome: "resolved",
      reason: "resolves to the agency-wide variable",
      resolvedScope: "",
    };
    const { q } = renderDialog(makeJob([]));
    await waitFor(() => expect(q.getByRole("button", { name: /Where it runs/ })).toBeTruthy());
    expect(q.queryByText(/unresolved/)).toBeNull();
  });
});

// V2-11 — per-run stored-reference additions: dropdowns inside "Inputs",
// gated on ManageEnvVars, riding onRun as the trailing references argument.
// 2.7.0 — the kind is chosen in What the script receives' one Add control (it
// waits for the permission to be known, since the stored kinds need it).
async function pickRunKind(q: ReturnType<typeof within>, kind: "secret" | "var" | "key") {
  const add = q.getByLabelText("Add something for this run");
  await vi.waitFor(() => expect((within(add).getByRole("option", { name: /^Stored secret/ }) as HTMLOptionElement).disabled).toBe(false));
  fireEvent.change(add, { target: { value: kind } });
}

describe("RunDialog — what the script receives, as one list (2.7.0)", () => {
  it("the confirmation window names the changes as the list does", async () => {
    caps = { manageEnvVars: true, configureApp: false };
    knownSecrets = ["DB_PASS"];
    detailResponse = makeJob([{ name: "TICKET", required: true, default: "CHG-1" }]);
    const { q, runBtn, openOptions, openOverrides } = renderDialog({ id: 1, name: "deploy-api", type: "bash", scope: "Prod" } as unknown as Job);
    await vi.waitFor(() => expect(q.getByLabelText("TICKET")).toBeTruthy());
    openOptions();
    openOverrides();
    fireEvent.change(q.getByLabelText("Name of a value for this run"), { target: { value: "REGION" } });
    fireEvent.change(q.getByLabelText("Value of REGION"), { target: { value: "us-2" } });
    await pickRunKind(q, "secret");
    fireEvent.change(await q.findByLabelText(/Add a stored secret to this run/), { target: { value: "DB_PASS" } });
    await q.findByText("CRONOMICON_SECRET_DB_PASS");
    fireEvent.change(q.getByPlaceholderText("Per-host default user"), { target: { value: "deploy" } });
    fireEvent.click(runBtn());

    expect(q.getByText("Asked at run time")).toBeTruthy();
    const changed = within(q.getByRole("list", { name: "Settings changed from the job's defaults" }));
    expect(changed.getByText("Values for this run")).toBeTruthy();
    expect(changed.getByText("REGION=us-2 (override)")).toBeTruthy();
    expect(changed.getByText("Added for this run")).toBeTruthy();
    expect(changed.getByText("secret DB_PASS")).toBeTruthy();
    expect(changed.getByText("Logs in as")).toBeTruthy();
    expect(changed.queryByText("Environment overrides")).toBeNull();
  });

  it("shows the job's fixed values, read-only, and says what a value for this run replaces", async () => {
    detailResponse = makeJob([], { REGION: "eu-1", EMPTY: "" });
    const { q, openInputs, openOverrides } = renderDialog({ id: 1, name: "deploy-api", type: "bash", scope: "Prod" } as unknown as Job);
    openInputs();
    const list = within(await q.findByRole("group", { name: "What this run receives" }));
    await vi.waitFor(() => expect(list.getByText("REGION")).toBeTruthy());
    expect(list.getByText("eu-1")).toBeTruthy();
    expect(list.getAllByText("Fixed value")).toHaveLength(2);
    expect(list.getByText("empty")).toBeTruthy();
    // Not editable here: no input holds the job's value.
    expect(q.queryByDisplayValue("eu-1")).toBeNull();

    openOverrides();
    fireEvent.change(q.getByLabelText("Name of a value for this run"), { target: { value: "REGION" } });
    expect(list.getByText("replaced for this run by the value below")).toBeTruthy();
    expect(list.getByText("outranks the job's fixed value")).toBeTruthy();
  });

  it("lists the declared references with their kind, apart from those added for this run", async () => {
    caps = { manageEnvVars: true, configureApp: false };
    knownVars = ["EXTRA"];
    jobBindings = [
      { kind: "secret", name: "DB_PASS", reference: "CRONOMICON_SECRET_DB_PASS" },
      { kind: "key", name: "deploy", reference: "CRONOMICON_KEY_deploy" },
    ];
    const { q, openInputs } = renderDialog(makeJob([]));
    openInputs();
    const list = within(await q.findByRole("group", { name: "What this run receives" }));
    await vi.waitFor(() => expect(list.getByText("CRONOMICON_SECRET_DB_PASS")).toBeTruthy());
    expect(list.getByText("Stored secret")).toBeTruthy();
    expect(list.getByText("SSH key file")).toBeTruthy();
    expect(list.getAllByText("declared")).toHaveLength(2);
    // A declared one cannot be removed for one run (a run can widen the set, never shrink it).
    expect(q.queryByRole("button", { name: "Remove reference DB_PASS" })).toBeNull();

    await pickRunKind(q, "var");
    fireEvent.change(await q.findByLabelText(/Add a stored variable to this run/), { target: { value: "EXTRA" } });
    await vi.waitFor(() => expect(list.getByText("CRONOMICON_VAR_EXTRA")).toBeTruthy());
    expect(list.getByText("this run only")).toBeTruthy();
    expect(q.getByRole("button", { name: "Remove reference EXTRA" })).toBeTruthy();
  });

  it("says so when a run receives nothing", () => {
    const { q, openInputs } = renderDialog(makeJob([]));
    openInputs();
    expect(q.getByText(/Nothing declared: this run receives no stored secrets/)).toBeTruthy();
  });
});

describe("RunDialog — per-run reference additions", () => {
  it("adds a stored variable from the dropdowns and passes it to onRun", async () => {
    caps = { manageEnvVars: true, configureApp: false };
    knownVars = ["REGION"];
    const { onRun, q, runBtn, openInputs, openOptions } = renderDialog(makeJob([]));
    openInputs();
    openOptions();

    await pickRunKind(q, "var");
    const nameSelect = await q.findByLabelText(/Add a stored variable to this run/);
    fireEvent.change(nameSelect, { target: { value: "REGION" } });
    // The addition renders as a removable row, marked as this run's only.
    await q.findByText("CRONOMICON_VAR_REGION");
    expect(q.getByText("this run only")).toBeTruthy();
    expect(q.getByRole("button", { name: "Remove reference REGION" })).toBeTruthy();
    // ...and reaches the collapsed summary's wording via the added count.
    expect(q.getByRole("button", { name: /1 reference added/ })).toBeTruthy();

    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // RC-2 — the last button is now the window's Confirm & run
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls[0][6]).toEqual([{ kind: "var", name: "REGION" }]);
  });

  it("removing an addition drops it from the submitted run", async () => {
    caps = { manageEnvVars: true, configureApp: false };
    knownVars = ["REGION"];
    const { onRun, q, runBtn, openInputs, openOptions } = renderDialog(makeJob([]));
    openInputs();
    openOptions();

    await pickRunKind(q, "var");
    const nameSelect = await q.findByLabelText(/Add a stored variable to this run/);
    fireEvent.change(nameSelect, { target: { value: "REGION" } });
    await q.findByText("CRONOMICON_VAR_REGION");
    fireEvent.click(q.getByRole("button", { name: "Remove reference REGION" }));
    await waitFor(() => expect(q.queryByText("CRONOMICON_VAR_REGION")).toBeNull());

    fireEvent.click(runBtn());
    fireEvent.click(runBtn()); // RC-2 — the last button is now the window's Confirm & run
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls[0][6]).toBeUndefined();
  });

  it("hides the add controls without ManageEnvVars", async () => {
    knownVars = ["REGION"]; // caps stay manageEnvVars: false
    jobBindings = [{ kind: "var", name: "BASE", reference: "CRONOMICON_VAR_BASE" }];
    const { q, openInputs, openOptions } = renderDialog(makeJob([]));
    openInputs();
    openOptions();

    // The read-only preflight still renders the declared binding...
    await q.findByText("CRONOMICON_VAR_BASE");
    // ...but neither dropdown exists for a caller who may not grant references:
    // the stored kinds are offered disabled, with the reason (2.7.0).
    expect(q.queryByLabelText(/Add a stored/)).toBeNull();
    const add = within(q.getByLabelText("Add something for this run"));
    for (const kind of [/^Stored secret/, /^Stored variable/, /^SSH key file/]) {
      const opt = add.getByRole("option", { name: kind }) as HTMLOptionElement;
      expect(opt.disabled).toBe(true);
      expect(opt.textContent).toMatch(/needs the Manage variables & secrets permission/);
    }
    // A value for this run needs no such permission.
    expect((add.getByRole("option", { name: "Value for this run" }) as HTMLOptionElement).disabled).toBe(false);
  });

  it("warns that an added key makes a shell run an agent's only", async () => {
    caps = { manageEnvVars: true, configureApp: false };
    knownKeys = ["deploy"];
    const { q, openInputs, openOptions } = renderDialog(makeJob([])); // a bash job
    openInputs();
    openOptions();

    await pickRunKind(q, "key");
    const nameSelect = await q.findByLabelText(/Add a stored ssh key to this run/i);
    fireEvent.change(nameSelect, { target: { value: "deploy" } });

    await q.findByText("CRONOMICON_KEY_deploy");
    expect(q.getByText(/binds an SSH key, which only an agent can deliver.*refused if there is none/s)).toBeTruthy();
    // ...and "Runs on" follows it. A dialog that went on saying "any runner …
    // or the local runner" beside that notice would contradict itself: the
    // claim never gives a key-bound run to the local runner (LR-47).
    expect(q.getByText("Any agent that serves this scope that may be handed deploy")).toBeTruthy();
    expect(q.queryByText("Any runner that serves this scope")).toBeNull();
    expect(q.getByText(/The local runner \(this\s+server\) does not take a run that binds one/)).toBeTruthy();
    expect((q.getByText("deploy-api").parentElement as HTMLElement).textContent).toContain("on an agent that may be handed deploy");
  });

  // LR-47 — the server refuses a key-bound shell run that no agent can take
  // with 422 key_binding_requires_runner. The dialog shows the message, which
  // names both ways out, and stays open.
  it("shows the key-binding refusal inline and keeps the dialog open", async () => {
    const onDone = vi.fn();
    const onRun = vi.fn<OnRun>(async () => ({
      ok: false,
      code: "key_binding_requires_runner",
      message:
        "this job binds SSH key CRONOMICON_KEY_deploy, which only an agent can deliver as a file, and no agent serves this job's scope — enrol an agent for the scope's agency, or bind the key as a Secret and write the file in the job body",
    }));
    const { container } = render(
      <RunDialog job={makeJob([])} scopes={[]} busy={false} onCancel={vi.fn()} onRun={onRun} onDone={onDone} />,
    );
    const q = within(container);
    const runBtn = () => {
      const buttons = q.getAllByRole("button");
      return buttons[buttons.length - 1] as HTMLButtonElement;
    };
    fireEvent.click(runBtn());
    // RC-2 — a second press confirms when the window opened; harmless otherwise.
    const confirm = q.queryByRole("button", { name: /Confirm/ });
    if (confirm) fireEvent.click(confirm);
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    await q.findByText(/only an agent can deliver/);
    expect(onDone).not.toHaveBeenCalled();
    expect(q.getByText(/bind the key as a Secret/)).toBeTruthy();
  });
});

// RB-29 — the UI half of RB-26, and the reason that rule is shippable at all.
//
// The server now refuses an unscoped job from a restricted caller (403
// scope_required). A rule whose only compliance path is an error message is the
// worst possible shape for a change to a job that worked yesterday, so the dialog
// has to surface the remedy: open the section that holds the picker, say the scope
// is required, and block submission with an explanation rather than let the request
// go and come back refused.
describe("RunDialog — unscoped jobs must bind a scope (RB-29)", () => {
  const unscoped = { id: 1, name: "restart-service", type: "bash" } as unknown as Job;

  it("blocks a restricted caller until a scope is chosen, and says so", async () => {
    caps = { manageEnvVars: false, configureApp: false, unrestricted: false } as typeof caps;
    detailResponse = makeJob([]);
    const { q, runBtn } = renderDialog(unscoped);

    await vi.waitFor(() => expect(runBtn().disabled).toBe(true));
    // Naming the missing thing is the whole point — a greyed-out button with no
    // reason is what sends someone to the API docs.
    expect(runBtn().textContent).toContain("Choose a scope");
    // The picker must be VISIBLE, not folded inside a collapsed section.
    expect(q.getByText(/Target scope \(required\)/)).toBeTruthy();
  });

  it("lets an unrestricted caller run it unbound", async () => {
    caps = { manageEnvVars: false, configureApp: false, unrestricted: true } as typeof caps;
    detailResponse = makeJob([]);
    const { runBtn } = renderDialog(unscoped);

    // The system-global case §2.5 preserves: "back up the Cronomicon DB" stays
    // runnable by an admin with no scope named.
    await vi.waitFor(() => expect(runBtn().disabled).toBe(false));
    expect(runBtn().textContent).not.toContain("Choose a scope");
  });

  it("leaves a scoped job alone", async () => {
    caps = { manageEnvVars: false, configureApp: false, unrestricted: false } as typeof caps;
    detailResponse = makeJob([]);
    const { runBtn } = renderDialog({ id: 1, name: "deploy-api", type: "bash", scope: "Prod" } as unknown as Job);

    // A job that declares its own scope carries its own authority; nothing changes.
    await vi.waitFor(() => expect(runBtn().disabled).toBe(false));
  });
});

// FX-Q1/FX-C — a paused job is runnable from the UI, and the operator is told.
//
// The server deliberately lets a human click override a pause: pause exists to
// stop automation, not the operator standing in front of it. That override is
// only defensible if it is a choice, so a paused job always goes through the
// confirmation window — even with nothing else deviating, where an unpaused job
// would confirm inline with a second button press.
describe("RunDialog — paused job", () => {
  const pausedJob = () => ({ ...makeJob([]), status: "paused" }) as unknown as Job;

  it("names the pause in a confirmation window before running", async () => {
    const { q, runBtn, onRun } = renderDialog(pausedJob());

    fireEvent.click(runBtn());

    // Not the inline two-press path: a real window, naming the pause.
    await waitFor(() => expect(q.getByText(/This job is paused or disabled/)).toBeTruthy());
    expect(q.getByText(/that for this run only/)).toBeTruthy();
    // And nothing has been submitted yet.
    expect(onRun).not.toHaveBeenCalled();

    const confirm = q.getByRole("button", { name: /Confirm & run/ });
    await act(async () => {
      fireEvent.click(confirm);
    });
    expect(onRun).toHaveBeenCalledTimes(1);
  });

  it("does not show the pause notice for a job that is not paused", () => {
    const { q, runBtn, onRun } = renderDialog(makeJob([]));

    fireEvent.click(runBtn());

    // The window still opens (RC-2), but without the notice — this is the
    // control that keeps the test above honest about WHY the notice appeared.
    expect(q.getByText("Confirm run — deploy-api")).toBeTruthy();
    expect(q.queryByText(/This job is paused or disabled/)).toBeNull();
    expect(onRun).not.toHaveBeenCalled();
  });
});

// 2.5.3 CA-32: a job's own calendars gate every automatic start, not a person's
// Run. The dialog says so when today is one they stop (calendarToday, from the
// detail fetch), and the Run stays offered.
describe("RunDialog — the job's own calendars (2.5.3 CA-32)", () => {
  it("says today is forbidden, naming the calendar and the day's label, and still runs", async () => {
    detailResponse = { ...makeJob([]), calendarToday: { day: "2026-12-25", polarity: "skip", calendar: "holidays", label: "Christmas" } };
    const { q, runBtn } = renderDialog(makeJob([]));
    await vi.waitFor(() => expect(q.getByTestId("today-forbidden")).toBeTruthy());
    expect(q.getByTestId("today-forbidden").textContent).toMatch(/^Today is forbidden by holidays \(Christmas\)\. Its schedules and triggers do not start it today; these calendars do not stop a Run from here\./);
    expect(runBtn().disabled).toBe(false);
  });

  it("says today is not in the Allow calendars, naming them all", async () => {
    detailResponse = { ...makeJob([]), allowCalendars: ["weekdays", "month-end"], calendarToday: { day: "2026-10-24", polarity: "only", calendar: "weekdays" } };
    const { q } = renderDialog(makeJob([]));
    await vi.waitFor(() => expect(q.getByTestId("today-forbidden").textContent).toMatch(/^Today is not in weekdays, month-end\./));
  });

  it("says nothing on a day the job's calendars allow", async () => {
    detailResponse = { ...makeJob([]), forbidCalendars: ["holidays"] };
    const { q } = renderDialog(makeJob([]));
    await new Promise((r) => setTimeout(r, 20));
    expect(q.queryByTestId("today-forbidden")).toBeNull();
  });
});

// 2.5.8 SC6d (SC-23; the review of SC3d, finding 9): on a certificate scope
// the dialog offers only the logins a runner's grant covers there, no key, and
// says who takes the run.
describe("RunDialog — a certificate scope", () => {
  const scopes = [
    { id: "s1", scope: "Prod", hosts: ["web-1"], sshAuth: "certificate", certLogins: ["deploy", "ops"] },
    { id: "s2", scope: "Empty", hosts: ["web-2"], sshAuth: "certificate", certLogins: [] },
  ] as unknown as ComponentProps<typeof RunDialog>["scopes"];

  const renderFor = (job: Job) => {
    const onRun = vi.fn<OnRun>(async () => ({ ok: true }));
    const { container } = render(
      <RunDialog job={job} scopes={scopes} busy={false} onCancel={vi.fn()} onRun={onRun} onDone={vi.fn()} />,
    );
    const q = within(container);
    const runBtn = () => {
      const buttons = q.getAllByRole("button");
      return buttons[buttons.length - 1] as HTMLButtonElement;
    };
    fireEvent.click(q.getByRole("button", { name: /Where it runs/ }));
    fireEvent.click(q.getByRole("button", { name: /How it logs in/ }));
    return { onRun, q, runBtn };
  };
  const job = (scope: string) =>
    ({ id: 2, name: "site-playbook", type: "ansible", scope, executor: "runner", prompts: [] }) as unknown as Job;

  it("offers the granted logins and no key, and sends the login alone", async () => {
    caps = { manageEnvVars: true, configureApp: false };
    knownKeys = ["prod-key"];
    const { onRun, q, runBtn } = renderFor(job("Prod"));
    const select = q.getByLabelText("Connect as login") as HTMLSelectElement;
    expect([...select.options].map((o) => o.value)).toEqual(["", "deploy", "ops"]);
    expect(q.queryByText("prod-key")).toBeNull();
    expect(q.getByText(/declares the\s+ssh-certificates feature and holds a certificate grant for it/)).toBeTruthy();
    expect(q.getByText("Any agent with a certificate grant on this scope")).toBeTruthy();
    fireEvent.change(select, { target: { value: "ops" } });
    fireEvent.click(runBtn());
    fireEvent.click(runBtn());
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls[0][7]).toEqual({ sshUser: "ops", sshCredential: undefined });
  });

  // The review of SC6, finding 5: the recap states the certificate rule too,
  // and names no key to be handed.
  it("states the certificate rule in the recap, naming no key", () => {
    const { q } = renderFor(job("Prod"));
    expect(q.getAllByText(/an agent with a certificate grant for the scope/).length).toBeGreaterThan(0);
    expect(q.queryByText(/may be handed/)).toBeNull();
  });

  // Finding 6: a login typed on a key scope is not carried onto a
  // certificate scope whose grants do not cover it.
  it("drops a typed login that no grant covers when the scope becomes a certificate scope", async () => {
    caps = { manageEnvVars: true, configureApp: false };
    const withKeyScope = [
      ...(scopes as unknown as object[]),
      { id: "s3", scope: "Keys", hosts: ["k-1"], sshAuth: "key" },
    ] as unknown as ComponentProps<typeof RunDialog>["scopes"];
    const onRun = vi.fn<OnRun>(async () => ({ ok: true }));
    const { container } = render(
      <RunDialog job={job("Keys")} scopes={withKeyScope} busy={false} onCancel={vi.fn()} onRun={onRun} onDone={vi.fn()} />,
    );
    const q = within(container);
    fireEvent.click(q.getByRole("button", { name: /Where it runs/ }));
    fireEvent.click(q.getByRole("button", { name: /How it logs in/ }));
    fireEvent.change(q.getByPlaceholderText("Inventory default user"), { target: { value: "root" } });
    const scopeSelect = q
      .getAllByRole("combobox")
      .find((el) => [...(el as HTMLSelectElement).options].some((o) => o.value === "Prod")) as HTMLSelectElement;
    fireEvent.change(scopeSelect, { target: { value: "Prod" } });
    const buttons = () => q.getAllByRole("button");
    fireEvent.click(buttons()[buttons().length - 1]);
    fireEvent.click(buttons()[buttons().length - 1]);
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls[0][7]).toBeUndefined();
  });

  it("says a run waits where no runner holds a grant", () => {
    const { q } = renderFor(job("Empty"));
    expect(q.getByText(/No runner holds a certificate grant on scope/)).toBeTruthy();
  });
});

// 2.5.9 FO-9 (questions 264, 271): the freezes in force when the dialog opens,
// from the job's answer, in the server's shape; the override when the reader
// may make it; and the refusal replacing both.
describe("RunDialog — running during a freeze (2.5.9 FO-9)", () => {
  const INST = { kind: "installation" as const, setAt: "2026-12-01T00:00:00Z", reason: "year-end" };

  it("offers the override to someone who may, asks for the reason, and sends it", async () => {
    detailResponse = { ...makeJob([]), freezes: [{ ...INST, overridable: true }] };
    const { q, runBtn, onRun } = renderDialog(makeJob([]));
    const note = await vi.waitFor(() => q.getByTestId("freeze-note"));
    expect(note.textContent).toMatch(/A freeze is in force: the installation freeze \(year-end\)/);
    fireEvent.click(within(note).getByRole("button", { name: "Run during the freeze…" }));
    const confirm = screen.getByRole("button", { name: "Run during the freeze" }) as HTMLButtonElement;
    expect(confirm.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("Why it must start during the freeze"), { target: { value: "incident 42" } });
    fireEvent.click(confirm);
    expect(q.getByTestId("freeze-note").textContent).toMatch(/will start during the freeze.*incident 42/);
    fireEvent.click(runBtn());
    // The confirmation names it.
    expect(q.getAllByText(/During a freeze/).length).toBeGreaterThan(0);
    fireEvent.click(runBtn());
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls[0][5]?.freezeOverride).toEqual({ reason: "incident 42" });
  });

  it("says who may, and offers nothing, to someone who may not", async () => {
    detailResponse = { ...makeJob([]), freezes: [{ ...INST, overridable: false }] };
    const { q } = renderDialog(makeJob([]));
    const note = await vi.waitFor(() => q.getByTestId("freeze-note"));
    expect(note.textContent).toMatch(/Only someone holding Manage freezes, with the run's own permission, on one grant that reaches every agency may start it/);
    expect(within(note).queryByRole("button", { name: "Run during the freeze…" })).toBeNull();
  });

  it("takes the refusal's freezes, and drops a held reason", async () => {
    detailResponse = { ...makeJob([]), freezes: [{ ...INST, overridable: true }] };
    const { q, runBtn, onRun } = renderDialog(makeJob([]));
    const note = await vi.waitFor(() => q.getByTestId("freeze-note"));
    fireEvent.click(within(note).getByRole("button", { name: "Run during the freeze…" }));
    fireEvent.change(screen.getByLabelText("Why it must start during the freeze"), { target: { value: "x" } });
    fireEvent.click(screen.getByRole("button", { name: "Run during the freeze" }));
    onRun.mockResolvedValueOnce({
      ok: false, code: "suppressed_by_calendar", message: "a freeze came into force as the run was started: start it again", overridable: true,
      freezes: [
        { ...INST, overridable: true },
        { kind: "calendar" as const, uid: "u", name: "audit", agencyId: "ag", agency: "FIN", day: "2026-12-10", label: "close", overridable: true },
      ],
    });
    fireEvent.click(runBtn());
    fireEvent.click(runBtn());
    await vi.waitFor(() => expect(q.getByTestId("freeze-note").textContent).toMatch(/Freezes are in force: .*the freeze calendar audit of FIN \(close\)/));
    expect(q.getByTestId("freeze-note").textContent).not.toMatch(/will start during the freeze/);
  });

  it("says nothing of a freeze when none is in force", async () => {
    detailResponse = { ...makeJob([]) };
    const { q } = renderDialog(makeJob([]));
    await new Promise((r) => setTimeout(r, 20));
    expect(q.queryByTestId("freeze-note")).toBeNull();
  });
});

// The review of FO2 (finding 7): the neutral branch, a later instant, and a
// refusal judged on one scope not sticking to another (finding 3).
describe("RunDialog — a freeze across scopes and instants (2.5.9, the review of FO2)", () => {
  const INST = { kind: "installation" as const, setAt: "2026-12-01T00:00:00Z", reason: "year-end" };
  const SCOPES = [{ scope: "Prod" }, { scope: "Dev" }] as unknown as ComponentProps<typeof RunDialog>["scopes"];
  const renderWithScopes = (job: Job) => {
    const onRun = vi.fn<OnRun>(async () => ({ ok: true }));
    const { container } = render(<RunDialog job={job} scopes={SCOPES} busy={false} onCancel={vi.fn()} onRun={onRun} onDone={vi.fn()} />);
    const q = within(container);
    const buttons = () => q.getAllByRole("button");
    return { q, onRun, runBtn: () => buttons()[buttons().length - 1] as HTMLButtonElement };
  };
  const pickScope = (q: ReturnType<typeof within>, value: string) => {
    if (q.queryAllByRole("combobox").length === 0) fireEvent.click(q.getByRole("button", { name: /Where it runs/ }));
    const select = q.getAllByRole("combobox").find((s: HTMLElement) => [...(s as HTMLSelectElement).options].some((o) => o.value === "Dev")) as HTMLSelectElement;
    fireEvent.change(select, { target: { value } });
  };

  it("offers the override in neutral words for a job with no scope", async () => {
    const job = { ...makeJob([]), scope: undefined } as unknown as Job;
    detailResponse = { ...job, freezes: [{ ...INST, overridable: false }] };
    const { q } = renderDialog(job);
    const note = await vi.waitFor(() => q.getByTestId("freeze-note"));
    expect(note.textContent).toMatch(/judged on the scope it runs on/);
    expect(within(note).getByRole("button", { name: "Run during the freeze…" })).toBeTruthy();
  });

  it("speaks neutrally on another scope, and a refusal there does not stick to the job's own", async () => {
    detailResponse = { ...makeJob([]), freezes: [{ ...INST, overridable: true }] };
    const { q, onRun, runBtn } = renderWithScopes(makeJob([]));
    await vi.waitFor(() => expect(q.getByTestId("freeze-note").textContent).toMatch(/You hold Manage freezes here/));
    pickScope(q, "Dev");
    expect(q.getByTestId("freeze-note").textContent).toMatch(/judged on the scope it runs on/);
    onRun.mockResolvedValueOnce({ ok: false, code: "freeze_override_not_allowed", message: "no", overridable: false, freezes: [{ ...INST, overridable: false }] });
    fireEvent.click(runBtn());
    fireEvent.click(runBtn());
    await vi.waitFor(() => expect(q.getByTestId("freeze-note").textContent).toMatch(/Only someone holding Manage freezes/));
    pickScope(q, "Prod");
    expect(q.getByTestId("freeze-note").textContent).toMatch(/You hold Manage freezes here/);
  });

  it("drops a held reason when a later instant is picked", async () => {
    detailResponse = { ...makeJob([]), freezes: [{ ...INST, overridable: true }] };
    const { q, runBtn, onRun } = renderDialog(makeJob([]));
    const note = await vi.waitFor(() => q.getByTestId("freeze-note"));
    fireEvent.click(within(note).getByRole("button", { name: "Run during the freeze…" }));
    fireEvent.change(screen.getByLabelText("Why it must start during the freeze"), { target: { value: "x" } });
    fireEvent.click(screen.getByRole("button", { name: "Run during the freeze" }));
    fireEvent.click(q.getByRole("button", { name: /When it runs/ }));
    fireEvent.click(q.getByRole("radio", { name: "At a specific time" }));
    expect(q.queryByTestId("freeze-note")).toBeNull();
    fireEvent.click(q.getByRole("radio", { name: /Now/ }));
    expect(q.getByTestId("freeze-note").textContent).not.toMatch(/will start during the freeze/);
    fireEvent.click(runBtn());
    fireEvent.click(runBtn());
    await vi.waitFor(() => expect(onRun).toHaveBeenCalled());
    expect(onRun.mock.calls[0][5]?.freezeOverride).toBeUndefined();
  });
});
