import { describe, expect, it } from "vitest";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";

// 2.7.2 (UN-2) — every moment is drawn through utils/datetime.ts (fmtStamp,
// fmtStampFull, fmtClock, fmtRelative, fmtInAppZone) or <When>. Before 2.7.2
// four private copies of "x ago" and seven absolute wrappers drew it five
// ways, two in the browser's zone. This fails on a new copy outside that
// module:
//   - toLocaleString / toLocaleTimeString / toLocaleDateString on a date: the
//     browser's zone and clock (a number's grouping is allow-listed by line);
//   - hour12 / hourCycle: the clock is the person's, applied in one place;
//   - a relative suffix built in code ("${n}m ago", n + "m ago", "… from now");
//   - fmtInAppZone with no options (the locale's numeric form);
//   - Intl.DateTimeFormat with hours (no zone, no clock);
//   - a datetime-local input outside ZoneDateTimeInput (the browser's clock).
// Production files only; read as bytes, since three files carry NULs and a
// line-oriented tool can skip them.

const ROOT = join(__dirname);
const SKIP_FILES = new Set(["utils/datetime.ts", "api/schema.d.ts"]);
// The one date-and-time input: every other picker goes through it (2.7.2 F7).
const PICKER_FILE = "components/ZoneDateTimeInput.tsx";
// A number's thousands grouping, not a date.
const ALLOWED_LINES = ["{shown.toLocaleString()} of {total.toLocaleString()}"];

function files(dir: string): string[] {
  const out: string[] = [];
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) out.push(...files(p));
    else if (/\.(ts|tsx)$/.test(name) && !/\.test\.(ts|tsx)$/.test(name)) out.push(p);
  }
  return out;
}

const RULES: { name: string; re: RegExp }[] = [
  { name: "toLocale*String on a date", re: /\.toLocale(Time|Date)?String\(/ },
  { name: "hour12 / hourCycle", re: /\b(hour12|hourCycle)\b/ },
  { name: "a relative suffix built in code", re: /\$\{[^}]+\}\s*[a-z]*\s*ago\b|\bfrom now`|\+\s*["'`]\s*[a-z]*\s*ago\b/ },
  // A moment with no options is the locale's numeric form ("12/21/2026,
  // 14:22:09"): use fmtStampFull (the review of phase 4 found 16, and an
  // eighth wrapper).
  { name: "fmtInAppZone with no options", re: /\bfmtInAppZone\((?:[^,()]|\([^()]*\))+\)/ },
  // Hours drawn by Intl directly skip the app zone and the clock. (Reading
  // the browser's zone name, or a date-only key, is fine.)
  { name: "Intl.DateTimeFormat with hours", re: /Intl\.DateTimeFormat\([^)]*\bhour\b/ },
  // A date-and-time picker reads the browser's wall clock unless it is
  // ZoneDateTimeInput, which reads the app zone and names it.
  { name: "a datetime-local input outside ZoneDateTimeInput", re: /type\s*[:=]\s*\{?\s*["']datetime-local["']/ },
];

export function violations(text: string, rel: string): string[] {
  const out: string[] = [];
  text.split("\n").forEach((line, i) => {
    const t = line.trim();
    if (t.startsWith("//") || t.startsWith("*") || t.startsWith("/*")) return; // a comment may name what not to do
    if (ALLOWED_LINES.some((a) => line.includes(a))) return;
    for (const r of RULES) if (r.re.test(line)) out.push(`${rel}:${i + 1} (${r.name}): ${t}`);
  });
  return out;
}

describe("one way to draw a moment (2.7.2)", () => {
  it("the rules catch what they are for", () => {
    const bad = [
      "x = new Date(at).toLocaleString();",
      "x = d.toLocaleTimeString();",
      "fmtInAppZone(iso, { hour: '2-digit', hour12: false })",
      "return `${m}m ago`;",
      "return `${n} days ago`;",
      "return `${n}h from now`;",
      'return n + "m ago";',
      "x = fmtInAppZone(at);",
      "x = fmtInAppZone(new Date(t).toISOString());",
      'new Intl.DateTimeFormat(undefined, { hour: "2-digit" })',
      '<input type="datetime-local" value={v} />',
      'createElement("input", { type: "datetime-local" })',
    ];
    for (const line of bad) expect(violations(line, "x.ts"), line).toHaveLength(1);
    const fine = [
      "<When iso={r.startedAt} />",
      "fmtRelative(iso, now)",
      "// fmtInAppZone drops hour12",
      "Showing the newest {shown.toLocaleString()} of {total.toLocaleString()} runs",
      'title="Runs from now on are signed by the next CA"',
      'x = fmtInAppZone(at, { month: "short" });',
      "const zone = Intl.DateTimeFormat().resolvedOptions().timeZone;",
    ];
    for (const line of fine) expect(violations(line, "x.ts"), line).toHaveLength(0);
  });

  it("no production file draws a moment its own way", () => {
    const found: string[] = [];
    for (const p of files(ROOT)) {
      const rel = relative(ROOT, p).split("\\").join("/");
      if (SKIP_FILES.has(rel)) continue;
      const v = violations(readFileSync(p).toString("utf8"), rel);
      found.push(...(rel === PICKER_FILE ? v.filter((x) => !x.includes("datetime-local input")) : v));
    }
    expect(found, `draw a moment through utils/datetime.ts or <When>:\n${found.join("\n")}`).toEqual([]);
  });
});
