import { describe, expect, it } from "vitest";
import { actorLabel, inWorkflow, runTrigger, TRIGGER_WORDS } from "./runVocabulary";

describe("runTrigger (2.7.2)", () => {
  it("names how each kind of run was started", () => {
    expect(runTrigger({ kind: "manual", by: "ops@example.com" })).toBe("ops@example.com");
    expect(runTrigger({ kind: "manual" })).toBe("Manual");
    expect(runTrigger({ kind: "scheduled", schedule: "nightly" })).toBe("Schedule nightly");
    expect(runTrigger({ kind: "scheduled" })).toBe("Schedule");
    expect(runTrigger({ kind: "reaction", by: "reactor" })).toBe("Reaction");
    expect(runTrigger({ kind: "workflow", by: "ops@example.com" })).toBe("Workflow step");
    expect(runTrigger({ kind: "workflow", by: "ops@example.com", workflow: "nightly-load" })).toBe("Workflow step of nightly-load");
    expect(runTrigger({ kind: "webhook", by: "svc:ci" })).toBe("Token ci");
    expect(runTrigger({ kind: "webhook", by: "watcher:r1" })).toBe("File arrival");
    expect(runTrigger({ kind: "webhook" })).toBe("Token or file");
    expect(runTrigger({ kind: "manual", by: "ops@example.com", setup: "prepare_new" })).toBe("Setup run by ops@example.com");
    expect(runTrigger({ kind: "promotion-adhoc" })).toBe("promotion-adhoc"); // unknown: as it came
    expect(runTrigger({})).toBe("—");
  });

  it("the filter's words are the six, setup included", () => {
    expect(Object.values(TRIGGER_WORDS)).toEqual(["Schedule", "Manual", "Reaction", "Workflow step", "Token or file", "Setup run"]);
  });
});

describe("actorLabel (2.7.2)", () => {
  it("names a service account and a file watch as History does, and leaves anyone else", () => {
    expect(actorLabel("svc:ci")).toBe("Token ci");
    expect(actorLabel("watcher:0198")).toBe("File arrival");
    for (const a of ["ops@example.com", "scheduler", "system"]) expect(actorLabel(a)).toBe(a);
  });
});

describe("inWorkflow (2.7.2)", () => {
  const step = (workflowName?: string) => ({ workflowName, workflowTraceId: "w" });
  it("says which workflow a job's runs belong to, and when only some do", () => {
    expect(inWorkflow([{}])).toBe("");
    expect(inWorkflow([step("nightly-load")])).toBe("in nightly-load");
    expect(inWorkflow([step("nightly-load"), step("nightly-load")])).toBe("in nightly-load");
    expect(inWorkflow([step("nightly-load"), {}])).toBe("some in nightly-load");
    expect(inWorkflow([step("nightly-load"), step("weekly"), step("weekly")])).toBe("in nightly-load and 1 other");
    // Another agency's workflow (before 2.4.2) is not named, and is still one.
    expect(inWorkflow([step()])).toBe("in a workflow");
  });
});
