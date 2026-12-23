// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { clearChoice, readChoice, readJSONChoice, writeChoice, writeJSONChoice } from "./utils/storage";

// 2.7.2 (F15) — a choice kept in this browser goes through utils/storage.ts.
// Eleven places read and wrote localStorage, each with its own try/catch.
// Allowed: utils/storage.ts, and components/sectionChoices.ts, which must know
// whether its write landed (it falls back to memory). Production files only.

const ROOT = join(__dirname);
const ALLOWED = new Set(["utils/storage.ts", "components/sectionChoices.ts"]);

function files(dir: string): string[] {
  const out: string[] = [];
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) out.push(...files(p));
    else if (/\.(ts|tsx)$/.test(name) && !/\.test\.(ts|tsx)$/.test(name) && !name.endsWith(".d.ts")) out.push(p);
  }
  return out;
}

describe("browser-kept choices (2.7.2)", () => {
  it("read and write through utils/storage, shape-checked", () => {
    localStorage.clear();
    expect(readChoice("am_x")).toBeNull();
    writeChoice("am_x", "1");
    expect(readChoice("am_x")).toBe("1");
    clearChoice("am_x");
    expect(readChoice("am_x")).toBeNull();
    writeJSONChoice("am_j", { a: 1 });
    const isObj = (v: unknown) => (v && typeof v === "object" && !Array.isArray(v) ? (v as { a: number }) : undefined);
    expect(readJSONChoice("am_j", isObj, { a: 0 })).toEqual({ a: 1 });
    writeChoice("am_j", "[1,2]"); // the wrong shape
    expect(readJSONChoice("am_j", isObj, { a: 0 })).toEqual({ a: 0 });
    writeChoice("am_j", "{not json");
    expect(readJSONChoice("am_j", isObj, { a: 0 })).toEqual({ a: 0 });
    localStorage.clear();
  });

  it("no other production file touches localStorage or sessionStorage", () => {
    const found: string[] = [];
    for (const p of files(ROOT)) {
      const rel = relative(ROOT, p).split("\\").join("/");
      if (ALLOWED.has(rel)) continue;
      readFileSync(p).toString("utf8").split("\n").forEach((line, i) => {
        const t = line.trim();
        if (t.startsWith("//") || t.startsWith("*")) return;
        if (/\b(localStorage|sessionStorage)\s*\./.test(line)) found.push(`${rel}:${i + 1}: ${t}`);
      });
    }
    expect(found, `use utils/storage:\n${found.join("\n")}`).toEqual([]);
  });
});
