// Every address the app links to is one it mounts. A link to an unmounted path
// opens "There is no page at this address" (nothing at all before 2.7.2): it happened twice with "/history"
// (History is mounted at /runs), in the reaction links and then in a scope's
// certificate section. This reads the routes from App.tsx and every literal
// target of a Link, a NavLink, a Navigate or navigate() from the source.
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

const SRC = join(process.cwd(), "src");

const files = (dir: string): string[] =>
  readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
    const p = join(dir, e.name);
    if (e.isDirectory()) return files(p);
    return /\.tsx?$/.test(e.name) && !/\.test\.tsx?$/.test(e.name) ? [p] : [];
  });

const TARGET = /(?:\bto=\{?\s*|\bto:\s*|\bnavigate\(\s*)["'`](\/[^"'`?#$]*)/g;
const targets = (text: string): string[] => [...text.matchAll(TARGET)].map((m) => m[1]);

describe("in-app addresses", () => {
  const mounted = new Set(
    ["/", ...[...readFileSync(join(SRC, "App.tsx"), "utf8").matchAll(/\bpath="([^"*]+)"/g)].map((m) => `/${m[1].replace(/^\//, "")}`)],
  );

  it("reads the routes and the links", () => {
    expect(mounted.has("/runs")).toBe(true);
    expect(mounted.has("/history")).toBe(false);
    // The catch-all is no link's target, and is not read as one.
    expect(readFileSync(join(SRC, "App.tsx"), "utf8")).toContain('<Route path="*" element={<NotFound />} />');
    expect(mounted.has("/*")).toBe(false);
    expect(targets('<Link to={`/history?trace=${x}`}>')).toEqual(["/history"]);
    expect(targets('navigate("/jobs?job=1")')).toEqual(["/jobs"]);
  });

  it("links only to a mounted route", () => {
    const bad: string[] = [];
    let seen = 0;
    for (const f of files(SRC)) {
      for (const t of targets(readFileSync(f, "utf8"))) {
        seen++;
        if (!mounted.has(t)) bad.push(`${f.slice(SRC.length + 1)}: ${t}`);
      }
    }
    expect(bad).toEqual([]);
    expect(seen).toBeGreaterThan(40);
  });
});
