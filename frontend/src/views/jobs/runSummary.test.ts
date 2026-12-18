import { describe, expect, it } from "vitest";
import { FIXED_SHOWN, SUMMARY_VALUE_CAP, buildRunSummary, truncate, type RunSummaryInput } from "./runSummary";
import type { InputState } from "./RunInputs";

// RS-2 (the run-summary plan) — the summary model.
//
// These test the PURE function, which is the whole reason it is one: the rail it
// feeds lives inside a 3000-line dialog behind a 1200px breakpoint and a review
// gate, and every one of the rules below would otherwise need all three set up to
// assert one string.

const prompt = (over: Partial<InputState> = {}): InputState => ({
  p: { name: "TARGET_ENV" },
  value: "staging",
  from: "you",
  unfilled: false,
  unconfirmed: false,
  ...over,
});

// A stock run: nothing overridden, nothing advanced, nothing deferred.
const base = (over: Partial<RunSummaryInput> = {}): RunSummaryInput => ({
  inputStates: [],
  envRows: [],
  addedRefs: [],
  scope: "Prod",
  jobScope: "Prod",
  hostsPhrase: "all 3 hosts in Prod",
  targetsChanged: false,
  targetNames: [],
  runsOn: "any runner",
  scopeBound: false,
  sshUser: "",
  sshCredential: "",
  jobSshUser: "",
  jobSshCredential: "",
  identityCapable: true,
  whenPhrase: "now",
  deferred: false,
  ansCheck: false,
  ansDiff: false,
  ansTagList: [],
  ansSkipTagList: [],
  ansVerbosity: 0,
  ansBecome: false,
  ansBecomeUser: "",
  ansExtraVarMap: {},
  ...over,
});

const group = (i: RunSummaryInput, key: string) => buildRunSummary(i).find((g) => g.key === key);
const row = (i: RunSummaryInput, gk: string, rk: string) => group(i, gk)?.rows.find((r) => r.key === rk);

describe("buildRunSummary — groups", () => {
  it("always returns the four always-on groups, in that order, titled as the composer's parts", () => {
    const groups = buildRunSummary(base());
    // The keys are the pre-2.7.0 names on purpose (the audit keys follow the same rule).
    expect(groups.map((g) => g.key)).toEqual(["inputs", "targets", "method", "timing"]);
    expect(groups.map((g) => g.title)).toEqual(["What the script receives", "Where it runs", "How it logs in", "When it runs"]);
  });

  it("keeps the Answers header even when the job declares nothing", () => {
    // A group that silently vanishes reads as "didn't load", not "nothing to
    // say" — and "what will this run use" deserves an answer either way.
    const g = group(base(), "inputs")!;
    expect(g.rows).toHaveLength(1);
    expect(g.rows[0].label).toBe("Asks for nothing");
    expect(g.rows[0].value).toBe("and receives nothing declared");
    expect(g.rows[0].accent).toBeUndefined();
  });

  it("omits Advanced entirely when every option is default, and shows only active rows", () => {
    expect(group(base(), "advanced")).toBeUndefined();
    const g = group(base({ ansDiff: true, ansVerbosity: 2 }), "advanced")!;
    expect(g.rows.map((r) => r.key)).toEqual(["diff", "verbosity"]);
    expect(g.rows[1].value).toBe("-vv");
  });
});

describe("buildRunSummary — answers", () => {
  it("accents an answer the operator typed, and notes it as theirs", () => {
    const r = row(base({ inputStates: [prompt()] }), "inputs", "prompt:TARGET_ENV")!;
    expect(r.value).toBe("staging");
    expect(r.accent).toBe("warning");
    expect(r.note).toBe("you");
  });

  it("leaves an untouched default quiet, and says it is a default", () => {
    const r = row(base({ inputStates: [prompt({ from: "default", value: "prod" })] }), "inputs", "prompt:TARGET_ENV")!;
    expect(r.accent).toBeUndefined();
    expect(r.note).toBe("default");
  });

  it("renders an unfilled required answer as an em dash, accented, and says why", () => {
    const r = row(
      base({ inputStates: [prompt({ value: "", from: null, unfilled: true })] }),
      "inputs",
      "prompt:TARGET_ENV",
    )!;
    expect(r.value).toBe("—");
    expect(r.accent).toBe("warning");
    expect(r.note).toBe("required — not filled");
  });

  it("shows an env override's VALUE, not just its name", () => {
    // The deviations list summarized overrides as a list of keys, which said
    // something had been overridden without saying to what. That gap is the
    // reason this band exists.
    const r = row(base({ envRows: [{ key: "API_URL", value: "https://staging.example" }] }), "inputs", "env:API_URL")!;
    expect(r.value).toBe("https://staging.example");
    expect(r.accent).toBe("warning");
    expect(r.note).toBe("override");
  });

  it("ignores a blank override row", () => {
    // The editor always carries one empty row for typing into; it is not an input.
    const g = group(base({ envRows: [{ key: "  ", value: "" }] }), "inputs")!;
    expect(g.rows.map((r) => r.key)).toEqual(["none"]);
  });

  it("lists each added reference by the name the script reads, accented, this run only", () => {
    const g = group(base({ addedRefs: [{ kind: "secret", name: "DB_PASSWORD" }, { kind: "var", name: "API_KEY", as: "KEY" }] }), "inputs")!;
    const added = g.rows.filter((r) => r.key.startsWith("added:"));
    expect(added.map((r) => [r.label, r.value, r.note, r.accent])).toEqual([
      ["DB_PASSWORD", "stored secret", "this run only", "warning"],
      ["KEY", "stored variable", "this run only", "warning"],
    ]);
  });

  // 2.7.0 — the rail lists what the dialog's list shows: the declared
  // references and the job's fixed values, quietly.
  it("lists the declared references and the job's fixed values, never accented", () => {
    const g = group(
      base({ declaredRefs: [{ kind: "key", name: "deploy" }], jobEnv: { REGION: "eu-1", EMPTY: "" } }),
      "inputs",
    )!;
    const rows = g.rows.filter((r) => r.key.startsWith("ref:") || r.key.startsWith("fixed:"));
    expect(rows.map((r) => [r.label, r.value, r.note])).toEqual([
      ["deploy", "SSH key file", "declared"],
      ["REGION", "eu-1", "job's fixed value"],
      ["EMPTY", "—", "job's fixed value"],
    ]);
    expect(rows.every((r) => r.accent === undefined)).toBe(true);
  });

  it("shows a fixed value replaced for this run once, as the value for this run", () => {
    const g = group(base({ jobEnv: { REGION: "eu-1" }, envRows: [{ key: "REGION", value: "us-2" }] }), "inputs")!;
    expect(g.rows.filter((r) => r.label === "REGION").map((r) => [r.value, r.note])).toEqual([["us-2", "override"]]);
  });

  it("caps the fixed values and says how many more", () => {
    const env = Object.fromEntries(Array.from({ length: FIXED_SHOWN + 3 }, (_, n) => [`V${n}`, "x"]));
    const g = group(base({ jobEnv: env }), "inputs")!;
    expect(g.rows.filter((r) => r.key.startsWith("fixed:V"))).toHaveLength(FIXED_SHOWN);
    expect(g.rows.find((r) => r.key === "fixed:more")?.value).toBe("+3 more fixed values");
  });

  it("truncates a long value for display", () => {
    const long = "x".repeat(200);
    const r = row(base({ inputStates: [prompt({ value: long })] }), "inputs", "prompt:TARGET_ENV")!;
    expect(r.value.length).toBe(SUMMARY_VALUE_CAP);
    expect(r.value.endsWith("…")).toBe(true);
    // The caller carries the full string in a title, so nothing is lost — but a
    // 200-char answer must not blow out a 300px rail.
    expect(truncate("short")).toBe("short");
  });
});

describe("buildRunSummary — where it runs", () => {
  it("states scope, targets and runner quietly on a stock run", () => {
    const g = group(base(), "targets")!;
    // 2.7.0: who takes the run is stated with where it goes, as in the dialog.
    expect(g.rows.map((r) => r.key)).toEqual(["scope", "targets", "runsOn"]);
    expect(g.rows.every((r) => r.accent === undefined)).toBe(true);
    expect(g.rows[2].value).toBe("any runner");
    expect(g.rows[2].note).toBeUndefined();
    // How it logs in states the hosts' own login, quietly, when nothing names one.
    const m = group(base(), "method")!;
    expect(m.rows.map((r) => r.key)).toEqual(["defaultLogin"]);
    expect(m.rows[0].value).toBe("each host's own user and key");
    expect(m.rows[0].label).toBe("Logs in as");
    expect(m.rows.every((r) => r.accent === undefined)).toBe(true);
  });

  // The review of 2.7.0: Ansible reads its inventory's login, and a
  // certificate scope hands no key to the run, so none is named.
  it("words the default login per type and on a certificate scope", () => {
    expect(row(base({ ansible: true }), "method", "defaultLogin")!.value).toBe("the inventory's user and key");
    expect(row(base({ certScope: true }), "method", "defaultLogin")!.value).toBe("a certificate made for the run");
    const named = row(base({ certScope: true, jobSshUser: "deploy", jobSshCredential: "login_key" }), "method", "connectAs")!;
    expect(named.value).toBe("user deploy");
  });

  it("accents an overridden scope and names the job's default", () => {
    const r = row(base({ scope: "Staging" }), "targets", "scope")!;
    expect(r.accent).toBe("warning");
    expect(r.note).toBe("job default: Prod");
  });

  it("says (none) when the job has no scope of its own", () => {
    const r = row(base({ scope: "Staging", jobScope: "" }), "targets", "scope")!;
    expect(r.note).toBe("job default: (none)");
  });

  it("accents targets only when they changed", () => {
    expect(row(base(), "targets", "targets")!.accent).toBeUndefined();
    expect(row(base({ targetsChanged: true }), "targets", "targets")!.accent).toBe("warning");
  });

  it("itemizes an explicit target subset — the names, not just the count", () => {
    const r = row(
      base({ hostsPhrase: "2 groups in Prod", targetsChanged: true, targetNames: ["dockerhost_carson", "dockerhost_vegas"] }),
      "targets",
      "targets",
    )!;
    expect(r.value).toBe("2 groups in Prod");
    expect(r.detail).toBe("dockerhost_carson, dockerhost_vegas");
  });

  it("carries no detail line when the run targets the whole scope", () => {
    expect(row(base(), "targets", "targets")!.detail).toBeUndefined();
  });

  it("caps a long target list at the detail cap, not the value cap", () => {
    const names = Array.from({ length: 40 }, (_, n) => `host-${n}`);
    const detail = row(base({ targetNames: names }), "targets", "targets")!.detail!;
    expect(detail.length).toBeLessThanOrEqual(140);
    expect(detail.endsWith("…")).toBe(true);
  });

  it("omits Connect as when neither the run nor the job declares one", () => {
    expect(row(base(), "method", "connectAs")).toBeUndefined();
  });

  it("states the JOB's identity, unaccented, when this run overrode nothing", () => {
    // The gap this replaced: these fields were read from the per-run state
    // alone, which the dialog seeds to "", so a job that declares its own
    // identity ran under it while the rail said nothing at all.
    const r = row(base({ jobSshUser: "deploy", jobSshCredential: "prod_key" }), "method", "connectAs")!;
    expect(r.value).toBe("user deploy · key prod_key");
    expect(r.accent).toBeUndefined();
    expect(r.note).toBe("job default");
  });

  it("accents the row and names the job's default when this run overrode it", () => {
    const r = row(base({ sshUser: "root", jobSshUser: "deploy" }), "method", "connectAs")!;
    expect(r.value).toBe("user root");
    expect(r.accent).toBe("warning");
    expect(r.note).toBe("job default: user deploy");
  });

  it("folds the job's identity beneath the run's PER FIELD (CA-10)", () => {
    // The server's fold is field-wise: a per-run user with no per-run key still
    // connects with the job's key. A row that dropped the inherited half would
    // promise a login the run does not use.
    const r = row(base({ sshUser: "root", jobSshUser: "deploy", jobSshCredential: "prod_key" }), "method", "connectAs")!;
    expect(r.value).toBe("user root · key prod_key");
    expect(r.accent).toBe("warning");
  });

  it("says (none) when this run sets an identity the job never had", () => {
    const r = row(base({ sshCredential: "prod_key" }), "method", "connectAs")!;
    expect(r.value).toBe("key prod_key");
    expect(r.note).toBe("job default: (none)");
  });

  it("omits Connect as entirely on a run type that cannot carry one", () => {
    // terraform: the server drops a stored identity outright, so stating it
    // would describe a field with no effect on the run.
    expect(row(base({ identityCapable: false, jobSshUser: "deploy", sshUser: "root" }), "method", "connectAs")).toBeUndefined();
    // ...and with nothing to say, the group goes, as the dialog's section does.
    expect(group(base({ identityCapable: false }), "method")).toBeUndefined();
  });
});

describe("buildRunSummary — when & advanced", () => {
  it("reads 'now' quietly, and accents a deferred run as info", () => {
    expect(row(base(), "timing", "when")!.accent).toBeUndefined();
    const later = row(base({ whenPhrase: "at Aug 15, 02:00", deferred: true }), "timing", "when")!;
    expect(later.value).toBe("at Aug 15, 02:00");
    // info, not warning: a deferred run is not a deviation from how the job is
    // configured, it is a fact that reinterprets everything above it.
    expect(later.accent).toBe("info");
  });

  it("marks check mode as info, matching the recap's treatment of a rehearsal", () => {
    expect(row(base({ ansCheck: true }), "advanced", "check")!.accent).toBe("info");
  });

  it("renders extra variables as k=v rows rather than a count", () => {
    const g = group(base({ ansExtraVarMap: { region: "eu-west-1", tier: "blue" } }), "advanced")!;
    expect(g.rows.map((r) => [r.label, r.value])).toEqual([
      ["region", "eu-west-1"],
      ["tier", "blue"],
    ]);
  });

  it("carries become, tags and skip tags in the shape the deviations list used", () => {
    const g = group(
      base({ ansBecome: true, ansBecomeUser: "root", ansTagList: ["deploy"], ansSkipTagList: ["slow"] }),
      "advanced",
    )!;
    const byKey = Object.fromEntries(g.rows.map((r) => [r.key, r.value]));
    expect(byKey.tags).toBe("only: deploy");
    expect(byKey.skipTags).toBe("slow");
    expect(byKey.become).toBe("as root");
    expect(row(base({ ansBecome: true }), "advanced", "become")!.value).toBe("root");
  });
});

describe("buildRunSummary — label omission", () => {
  it("leaves the When row unlabelled, because its group heading already says it", () => {
    // Found by the rail integration test, which could not disambiguate the group
    // title from the row label — and neither could a reader: "WHEN / WHEN / now".
    expect(row(base(), "timing", "when")!.label).toBe("");
    // Every other row names itself, since its group holds more than one.
    for (const k of ["targets", "method"]) {
      expect(group(base(), k)!.rows.every((r) => r.label !== "")).toBe(true);
    }
  });
});

describe("buildRunSummary — where a bound scope's run lands (SB)", () => {
  it("names the runners the scope is bound to, without accenting it", () => {
    // A fact about the scope, not a choice made in this dialog: nothing here can
    // change it, so it is stated and never flagged as a deviation.
    const r = row(base({ runsOn: "runner-dmz-01, runner-dmz-02", scopeBound: true }), "targets", "runsOn")!;
    expect(r.value).toBe("runner-dmz-01, runner-dmz-02");
    expect(r.accent).toBeUndefined();
    expect(r.note).toBe("bound to the scope");
  });

  // LR-50 — the row is always there: with no executor to name, who takes the
  // run is the Method group's one standing fact, bound scope or not.
  it("states the rule, never accented, when the scope is not bound", () => {
    const r = row(base({ runsOn: "an agent" }), "targets", "runsOn")!;
    expect(r.value).toBe("an agent");
    expect(r.accent).toBeUndefined();
    expect(r.note).toBeUndefined();
  });
});

// 2.5.7 RK-20 — the Vault password a run is given is the job's, stated by name.
describe("buildRunSummary — the Ansible Vault password", () => {
  it("names the job's password, or each with its vault id, and is absent with none", () => {
    expect(row(base({}), "method", "vaultPassword")).toBeUndefined();
    const one = row(base({ vaultPasswords: [{ secret: "VAULT_PROD" }] }), "method", "vaultPassword")!;
    expect(one.label).toBe("Vault password");
    expect(one.value).toBe("VAULT_PROD");
    expect(one.accent).toBeUndefined();
    const two = row(base({ vaultPasswords: [{ id: "prod", secret: "VP" }, { id: "dev", secret: "VD" }] }), "method", "vaultPassword")!;
    expect(two.label).toBe("Vault passwords");
    expect(two.value).toBe("prod: VP, dev: VD");
  });
});
