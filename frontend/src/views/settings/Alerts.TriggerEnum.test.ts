// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { OFFERED_TRIGGERS } from "./Alerts";

// 2.5.9 (question 270): the rule form offered neither of 2.5.3's calendar
// triggers, though the server honoured both: nothing tied the form's list to
// the contract. Every trigger the spec's enum lists is offered, but for the
// run statuses the form deliberately leaves out (`warning`, `killed`: matched
// when stored, see the comment above OFFERED_TRIGGERS) and the alias `any`.
describe("the alert rule form's triggers", () => {
  it("offers every trigger the contract lists", () => {
    const spec = readFileSync(resolve(__dirname, "../../../../openapi.yaml"), "utf8");
    const m = spec.match(/enum: \[(failure, success[^\]]*)\]/);
    expect(m, "the trigger enum in openapi.yaml").toBeTruthy();
    const listed = m![1].split(",").map((s) => s.trim());
    const notOffered = new Set(["warning", "killed", "any"]);
    for (const t of listed) {
      if (notOffered.has(t)) continue;
      expect(OFFERED_TRIGGERS as readonly string[], t).toContain(t);
    }
  });
});
