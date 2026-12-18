import { FIXED_SHOWN, truncate, type SummaryRow } from "./runSummary";
import type { SummaryGroupView } from "./SummaryRail";

// ── buildJobSummary (2.7.0 deferred item 4) ─────────────────────────
//
// The job composer's summary beside the form: what this job will save as, in
// the composer's six parts' order, and what still needs a look. A PURE
// FUNCTION over a plain description of the composer's state (the composer
// builds the input; nothing here reads React state), returning data only:
// the rail draws it (SummaryRail), so no theme token is read here.
//
// It states; it decides nothing. The one sentence it carries that is a rule,
// where a job's runs go, comes from jobRunsOn, which the composer's own Runs
// on field reads too, so the two cannot disagree.

/** Where a job's runs go, by the rule the claim applies (LR-50, LR-47). */
export type RunsOnKind = "toolchain" | "key" | "any";

export function jobRunsOn(runType: string | undefined, runnerOnly: boolean, bindsKey: boolean): { kind: RunsOnKind; short: string } | null {
  if (!runType) return null;
  if (runnerOnly) return { kind: "toolchain", short: "An agent that serves the scope (the toolchain runs on it)" };
  if (bindsKey) return { kind: "key", short: "An agent that serves the scope (it binds an SSH key)" };
  return { kind: "any", short: "Any runner that serves the scope" };
}

export type JobSummaryInput = {
  name: string;
  scriptRef: string;
  runType?: string;
  enabled: boolean;
  scope: string | null;
  /** The scope's host count, when the scope lists hosts. */
  scopeHosts?: number;
  targetHost: string;
  targetGroups: string[];
  runsOn: { kind: RunsOnKind; short: string } | null;
  /** null when the job's run type has no login part (Terraform). */
  login: { user: string; key: string; become: boolean; vaultPasswords: number; ansible: boolean } | null;
  receives: {
    stored: number;
    keyFiles: number;
    /** The fixed values' names, in the form's order. */
    fixed: string[];
    asked: number;
    fromSchedules: number;
    fromRunner: number;
  };
  schedules: string[];
  forbidCalendars: string[];
  allowCalendars: string[];
  reactions: number;
  fileWatches: number;
  triggerable: boolean;
  /** Each part's marks (what its folded head would show), by part title. */
  marks: { part: string; items: string[] }[];
};

const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

export function buildJobSummary(i: JobSummaryInput): SummaryGroupView[] {
  const groups: SummaryGroupView[] = [];
  const row = (key: string, label: string, value: string, more: Partial<SummaryRow> = {}): SummaryRow => ({
    key,
    label,
    value: truncate(value),
    ...more,
  });

  const what: SummaryRow[] = [row("script", "Script", i.scriptRef || "—", i.runType ? { note: i.runType } : {})];
  if (i.name.trim()) what.push(row("name", "Name", i.name.trim()));
  if (!i.enabled) what.push(row("enabled", "", "Disabled: nothing starts it until it is enabled", { accent: "warning" }));
  groups.push({ key: "what", title: "What runs", rows: what });

  const where: SummaryRow[] = [];
  if (i.scope == null || i.scope === "") {
    where.push(row("scope", "Scope", "—"));
  } else {
    where.push(row("scope", "Scope", i.scope, i.scopeHosts != null ? { note: plural(i.scopeHosts, "host") } : {}));
    where.push(
      i.targetGroups.length
        ? row("target", "Target", plural(i.targetGroups.length, "group"), { detail: truncate(i.targetGroups.join(", ")) })
        : row("target", "Target", i.targetHost || "Every host of the scope"),
    );
  }
  if (i.runsOn) where.push(row("runs-on", "Runs on", i.runsOn.short));
  groups.push({ key: "where", title: "Where it runs", rows: where });

  if (i.login) {
    const login: SummaryRow[] = [
      row(
        "as",
        "Connect as",
        i.login.user || i.login.key
          ? `${i.login.user || "each host's own user"}${i.login.key ? ` · key ${i.login.key}` : ""}`
          : i.login.ansible
            ? "The inventory's user and key"
            : "Each host's own user and key",
      ),
    ];
    if (i.login.become) login.push(row("become", "Become password", "Set"));
    if (i.login.vaultPasswords) login.push(row("vault", "Ansible Vault", plural(i.login.vaultPasswords, "password")));
    groups.push({ key: "login", title: "How it logs in", rows: login });
  }

  const r = i.receives;
  const kinds = [
    r.stored ? `${r.stored} stored` : "",
    r.keyFiles ? plural(r.keyFiles, "key file") : "",
    r.fixed.length ? `${r.fixed.length} fixed` : "",
    r.asked ? `${r.asked} asked at run time` : "",
    r.fromSchedules ? `${r.fromSchedules} from schedules` : "",
    r.fromRunner ? `${r.fromRunner} from the runner` : "",
  ].filter(Boolean);
  const receives: SummaryRow[] = [row("kinds", "", kinds.length ? kinds.join(" · ") : "Nothing")];
  if (r.fixed.length) {
    const shown = r.fixed.slice(0, FIXED_SHOWN).join(", ");
    receives.push(
      row("fixed", "Fixed values", plural(r.fixed.length, "name"), {
        detail: truncate(r.fixed.length > FIXED_SHOWN ? `${shown}, +${r.fixed.length - FIXED_SHOWN} more` : shown),
      }),
    );
  }
  groups.push({ key: "receives", title: "What the script receives", rows: receives });

  const when: SummaryRow[] = [];
  if (i.schedules.length) {
    when.push(row("schedules", "Schedules", plural(i.schedules.length, "schedule"), { detail: truncate(i.schedules.join(", ")) }));
  }
  if (i.forbidCalendars.length) when.push(row("forbid", "Forbid calendars", truncate(i.forbidCalendars.join(", "))));
  if (i.allowCalendars.length) when.push(row("allow", "Allow calendars", truncate(i.allowCalendars.join(", "))));
  if (i.reactions) when.push(row("reactions", "Reactions", plural(i.reactions, "reaction")));
  if (i.fileWatches) when.push(row("files", "File arrivals", plural(i.fileWatches, "path")));
  if (i.triggerable) when.push(row("token", "Tokens", "Service-account tokens may start it"));
  if (when.length === 0) when.push(row("manual", "", "Only when someone runs it"));
  groups.push({ key: "when", title: "When it runs", rows: when });

  const look = i.marks.flatMap((m) =>
    m.items.map((item, n) => row(`${m.part}-${n}`, m.part, item, { accent: "warning" })),
  );
  if (look.length) groups.push({ key: "look", title: "Needs a look", rows: look });

  return groups;
}
