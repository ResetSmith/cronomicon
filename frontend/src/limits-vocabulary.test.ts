// @vitest-environment jsdom
// 2.7.2 (F16, item 22) — every text limit the screens set is the server's,
// read from the spec, so a change on one side fails here instead of a field
// that accepts what the server refuses. The pattern is runtypes.test.ts's: the
// canonical spec copy, targeted patterns (its root twin is byte-identical).
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";
import { MAX_CONTACT, MAX_NOTES } from "./components/Annotation";
import { REPAIR_REASON_MAX } from "./components/RepairDialog";
import { MAX_FREEZE_REASON } from "./views/freezes/FreezeNote";
import { INSTALLATION_FREEZE_REASON_MAX } from "./views/settings/InstallationFreeze";
import { AGENCY_CONTACT_MAX } from "./views/settings/AgencyContact";
import { TOKEN_LABEL_MAX } from "./views/Runners";
import { RUN_NOTE_MAX } from "./views/history/RunNotes";
import { OUTCOMES, REACTION_NAME_RE } from "./views/scheduling/ReactionsEditor";

const SPEC = readFileSync(resolve(__dirname, "../../backend/openapi.yaml"), "utf8");

// The text from `anchor` to the next schema or path at the same level.
function section(anchor: string): string {
  const i = SPEC.indexOf(anchor);
  if (i < 0) throw new Error(`${anchor} not found in the spec`);
  const rest = SPEC.slice(i + anchor.length);
  const end = rest.search(/\n( {2}\/| {4}[A-Za-z]+:\n)/);
  return end < 0 ? rest : rest.slice(0, end);
}
// The field's OWN maxLength: on its line (flow style), or in the lines below it
// that are indented deeper than it, stopping at the next key at its level. A
// neighbouring field's limit is never read (the review of phase 7: equal
// sibling limits could have passed a removed one silently).
function maxLengthOf(anchor: string, field: string): number {
  const lines = section(anchor).split("\n");
  for (let i = 0; i < lines.length; i++) {
    const m = new RegExp(`^(\\s*)${field}:(.*)$`).exec(lines[i]);
    if (!m) continue;
    const indent = m[1].length;
    const inline = /maxLength:\s*(\d+)/.exec(m[2]);
    if (inline) return Number(inline[1]);
    if (m[2].trim().startsWith("{")) throw new Error(`${field} under ${anchor} states no maxLength`);
    for (let j = i + 1; j < lines.length; j++) {
      const own = /^(\s*)\S/.exec(lines[j]);
      if (!own) continue;
      if (own[1].length <= indent) break;
      const ml = /^\s*maxLength:\s*(\d+)/.exec(lines[j]);
      if (ml) return Number(ml[1]);
    }
    throw new Error(`${field} under ${anchor} states no maxLength`);
  }
  throw new Error(`no ${field} under ${anchor}`);
}

describe("the screens' limits are the server's (2.7.2)", () => {
  it("text limits", () => {
    expect(MAX_CONTACT).toBe(maxLengthOf("    AnnotationWrite:", "contact"));
    expect(MAX_NOTES).toBe(maxLengthOf("    AnnotationWrite:", "notes"));
    expect(MAX_FREEZE_REASON).toBe(maxLengthOf("    FreezeOverrideRequest:", "reason"));
    expect(RUN_NOTE_MAX).toBe(maxLengthOf("    RunNoteInput:", "body"));
    expect(AGENCY_CONTACT_MAX).toBe(maxLengthOf("operationId: setAgencyContact", "contact"));
    expect(TOKEN_LABEL_MAX).toBe(maxLengthOf("operationId: mintRegistrationToken", "label"));
    expect(INSTALLATION_FREEZE_REASON_MAX).toBe(maxLengthOf("operationId: setInstallationFreeze", "reason"));
    // Every repair's reason is the same limit.
    const repairs = [...SPEC.matchAll(/reason: \{ type: string, maxLength: (\d+), description: The repair's reason/g)].map((m) => Number(m[1]));
    expect(repairs.length).toBeGreaterThan(0);
    for (const n of repairs) expect(n).toBe(REPAIR_REASON_MAX);
  });

  it("a reaction's name pattern and outcomes", () => {
    const pattern = /name:\s*\n\s*type: string\s*\n\s*pattern: '([^']+)'/.exec(section("    ReactionInput:"));
    expect(pattern?.[1]).toBe(REACTION_NAME_RE.source);
    const outcomes = /enum: \[([^\]]+)\]/.exec(section("    ReactionOutcome:"));
    expect(outcomes?.[1].split(",").map((s) => s.trim())).toEqual([...OUTCOMES]);
  });
});
