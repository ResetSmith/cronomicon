import { describe, expect, it } from "vitest";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import ts from "typescript";

// 2.7.2 — a hook under an early return takes the whole page down when the
// return stops being taken ("rendered more hooks"), and neither tsc nor a test
// that never gets past the return says so. A scope's Inventory did exactly
// that while this release was built. There is no linter here, so this is its
// one rule: in a component or a hook, no hook is called after a statement that
// may already have returned.

const ROOT = __dirname;

function files(dir: string): string[] {
  const out: string[] = [];
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) out.push(...files(p));
    else if (/\.tsx?$/.test(name) && !/\.test\.tsx?$/.test(name) && !name.endsWith(".d.ts")) out.push(p);
  }
  return out;
}

const isFn = (n: ts.Node) => ts.isFunctionDeclaration(n) || ts.isArrowFunction(n) || ts.isFunctionExpression(n);

/** Does this statement hold a return of the function it is in? */
function returns(n: ts.Node): boolean {
  if (ts.isReturnStatement(n)) return true;
  if (isFn(n)) return false;
  return ts.forEachChild(n, (k) => returns(k) || undefined) ?? false;
}

/** The hooks a statement calls itself, not in a function it makes. */
function hooks(n: ts.Node, out: ts.CallExpression[] = []): ts.CallExpression[] {
  if (isFn(n)) return out;
  if (ts.isCallExpression(n)) {
    const name = ts.isPropertyAccessExpression(n.expression) ? n.expression.name.text : ts.isIdentifier(n.expression) ? n.expression.text : "";
    if (/^use[A-Z]/.test(name)) out.push(n);
  }
  ts.forEachChild(n, (k) => void hooks(k, out));
  return out;
}

export function lateHooks(name: string, text: string): string[] {
  const sf = ts.createSourceFile(name, text, ts.ScriptTarget.Latest, true, name.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  const out: string[] = [];
  const visit = (n: ts.Node) => {
    if (isFn(n)) {
      const body = (n as ts.FunctionLikeDeclaration).body;
      const own = (n as ts.FunctionDeclaration).name ?? (ts.isVariableDeclaration(n.parent) ? n.parent.name : undefined);
      if (body && ts.isBlock(body) && own && /^([A-Z]|use[A-Z])/.test(own.getText(sf))) {
        let gone = false;
        for (const s of body.statements) {
          if (gone) for (const h of hooks(s)) out.push(`${sf.getLineAndCharacterOfPosition(h.getStart(sf)).line + 1}: ${h.expression.getText(sf)} in ${own.getText(sf)}, after a return`);
          if (returns(s)) gone = true;
        }
      }
    }
    ts.forEachChild(n, visit);
  };
  visit(sf);
  return out;
}

describe("no hook after an early return (2.7.2)", () => {
  it("the rule catches what it is for, and leaves the rest", () => {
    expect(lateHooks("a.tsx", "function A() { if (x) return null; const r = useRef(0); return r; }")).toHaveLength(1);
    expect(lateHooks("a.tsx", "const A = () => { if (x) { return null; } React.useMemo(() => 1, []); return 1; }")).toHaveLength(1);
    expect(lateHooks("a.tsx", "function A() { const r = useRef(0); useEffect(() => { if (x) return; f(); }, []); useState(1); return r; }")).toHaveLength(0);
    expect(lateHooks("a.tsx", "function helper() { if (x) return 1; return useful(); }")).toHaveLength(0);
  });

  it("no component or hook does", () => {
    expect(files(ROOT).flatMap((p) => lateHooks(relative(ROOT, p), readFileSync(p, "utf8")).map((o) => `${relative(ROOT, p)}:${o}`))).toEqual([]);
  });
});
