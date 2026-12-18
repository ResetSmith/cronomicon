import { describe, expect, it } from "vitest";
import { buildJobSummary, jobRunsOn, type JobSummaryInput } from "./jobSummary";

const base: JobSummaryInput = {
  name: "nightly",
  scriptRef: "backup.sh",
  runType: "bash",
  enabled: true,
  scope: "prod",
  scopeHosts: 3,
  targetHost: "",
  targetGroups: [],
  runsOn: jobRunsOn("bash", false, false),
  login: { user: "", key: "", become: false, vaultPasswords: 0, ansible: false },
  receives: { stored: 0, keyFiles: 0, fixed: [], asked: 0, fromSchedules: 0, fromRunner: 0 },
  schedules: [],
  forbidCalendars: [],
  allowCalendars: [],
  reactions: 0,
  fileWatches: 0,
  triggerable: false,
  marks: [],
};
const rowsOf = (g: ReturnType<typeof buildJobSummary>, key: string) => g.find((x) => x.key === key)?.rows ?? [];

describe("buildJobSummary", () => {
  it("groups a job by the composer's parts and says a job with no schedule runs only by hand", () => {
    const g = buildJobSummary(base);
    expect(g.map((x) => x.title)).toEqual(["What runs", "Where it runs", "How it logs in", "What the script receives", "When it runs"]);
    expect(rowsOf(g, "where").map((r) => r.value)).toEqual(["prod", "Every host of the scope", "Any runner that serves the scope"]);
    expect(rowsOf(g, "receives")[0].value).toBe("Nothing");
    expect(rowsOf(g, "when")[0].value).toBe("Only when someone runs it");
  });

  it("names target groups, counts what the script receives and lists fixed names up to the cap", () => {
    const fixed = Array.from({ length: 10 }, (_, n) => `V${n}`);
    const g = buildJobSummary({
      ...base,
      targetGroups: ["web", "db"],
      receives: { stored: 2, keyFiles: 1, fixed, asked: 1, fromSchedules: 0, fromRunner: 0 },
      schedules: ["nightly-2am"],
    });
    const target = rowsOf(g, "where")[1];
    expect(target.value).toBe("2 groups");
    expect(target.detail).toBe("web, db");
    expect(rowsOf(g, "receives")[0].value).toBe("2 stored · 1 key file · 10 fixed · 1 asked at run time");
    expect(rowsOf(g, "receives")[1].detail).toBe("V0, V1, V2, V3, V4, V5, V6, V7, +2 more");
    expect(rowsOf(g, "when")[0].detail).toBe("nightly-2am");
  });

  it("leaves out the login part for a run type that has none, and lists every part's marks", () => {
    const g = buildJobSummary({
      ...base,
      login: null,
      marks: [
        { part: "Where it runs", items: ["1 group not in the scope"] },
        { part: "What the script receives", items: ["2 will not resolve", "1 empty fixed value"] },
      ],
    });
    expect(g.some((x) => x.key === "login")).toBe(false);
    const look = rowsOf(g, "look");
    expect(look.map((r) => `${r.label}: ${r.value}`)).toEqual([
      "Where it runs: 1 group not in the scope",
      "What the script receives: 2 will not resolve",
      "What the script receives: 1 empty fixed value",
    ]);
    expect(look.every((r) => r.accent === "warning")).toBe(true);
  });

  it("states where runs go by the same rule as the Runs on field", () => {
    expect(jobRunsOn(undefined, false, false)).toBeNull();
    expect(jobRunsOn("ansible", true, false)?.kind).toBe("toolchain");
    expect(jobRunsOn("bash", false, true)?.kind).toBe("key");
    expect(jobRunsOn("bash", false, false)?.kind).toBe("any");
  });
});
