import { describe, expect, it } from "vitest";
import { runTrigger, TRIGGER_WORDS } from "./runVocabulary";

describe("runTrigger (2.7.2)", () => {
  it("names how each kind of run was started", () => {
    expect(runTrigger({ kind: "manual", by: "ops@example.com" })).toBe("ops@example.com");
    expect(runTrigger({ kind: "manual" })).toBe("Manual");
    expect(runTrigger({ kind: "scheduled", schedule: "nightly" })).toBe("Schedule nightly");
    expect(runTrigger({ kind: "scheduled" })).toBe("Schedule");
    expect(runTrigger({ kind: "reaction", by: "reactor" })).toBe("Reaction");
    expect(runTrigger({ kind: "workflow", by: "ops@example.com" })).toBe("Workflow step");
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
