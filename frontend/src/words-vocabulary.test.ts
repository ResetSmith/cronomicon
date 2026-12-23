import { describe, expect, it } from "vitest";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import ts from "typescript";

// 2.7.2 (F9, UN-Q6) — a word chosen by a count goes through utils/words
// (byCount, plural, count). 190 hand-written ternaries were rewritten by a
// codemod over the syntax tree; this test is that codemod's own rule, so
// "the codemod finds nothing" is what holds: a conditional whose test is
// `X === 1` or `X !== 1` (either side) and whose two arms are BOTH plain string
// literals, outside utils/words.ts, fails.
//
// What it leaves alone, on purpose: an arm that is a template with values in
// it (a sentence choice such as `Calendar "${list[0]}" …`: byCount evaluates
// both arms, so `list[0]` on an empty list would be read), and the forms that
// differ at zero (`> 1`, `=== 0`), which say something other than a plural.

const ROOT = join(__dirname);

function files(dir: string): string[] {
  const out: string[] = [];
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) out.push(...files(p));
    else if (/\.(ts|tsx)$/.test(name) && !/\.test\.(ts|tsx)$/.test(name) && !name.endsWith(".d.ts")) out.push(p);
  }
  return out;
}

const isText = (n: ts.Node) => ts.isStringLiteral(n) || ts.isNoSubstitutionTemplateLiteral(n);
const isOne = (n: ts.Node) => ts.isNumericLiteral(n) && n.text === "1";

export function countTernaries(text: string, name = "x.tsx"): string[] {
  const sf = ts.createSourceFile(name, text, ts.ScriptTarget.Latest, true, name.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
  const out: string[] = [];
  const visit = (n: ts.Node) => {
    if (ts.isConditionalExpression(n) && isText(n.whenTrue) && isText(n.whenFalse)) {
      let c: ts.Expression = n.condition;
      while (ts.isParenthesizedExpression(c)) c = c.expression;
      if (
        ts.isBinaryExpression(c) &&
        (c.operatorToken.kind === ts.SyntaxKind.EqualsEqualsEqualsToken || c.operatorToken.kind === ts.SyntaxKind.ExclamationEqualsEqualsToken) &&
        (isOne(c.left) || isOne(c.right))
      ) {
        const { line } = sf.getLineAndCharacterOfPosition(n.getStart(sf));
        out.push(`${line + 1}: ${n.getText(sf)}`);
      }
    }
    ts.forEachChild(n, visit);
  };
  visit(sf);
  return out;
}

describe("one way to choose a word by a count (2.7.2)", () => {
  it("the rule catches what it is for, and leaves the rest", () => {
    expect(countTernaries('const a = n === 1 ? "host" : "hosts";')).toHaveLength(1);
    expect(countTernaries('const a = `host${n !== 1 ? "s" : ""}`;')).toHaveLength(1);
    expect(countTernaries("const a = 1 === xs.length ? `it` : `them`;")).toHaveLength(1);
    expect(countTernaries('const a = byCount(n, "host", "hosts");')).toHaveLength(0);
    expect(countTernaries('const a = n === 1 ? `Calendar "${xs[0]}"` : `${n} calendars`;')).toHaveLength(0);
    expect(countTernaries('const a = n > 1 ? "were" : "was";')).toHaveLength(0);
    expect(countTernaries('// n === 1 ? "host" : "hosts" in a comment')).toHaveLength(0);
  });

  it("no production file writes the ternary by hand", () => {
    const found: string[] = [];
    for (const p of files(ROOT)) {
      const rel = relative(ROOT, p).split("\\").join("/");
      if (rel === "utils/words.ts") continue;
      for (const hit of countTernaries(readFileSync(p).toString("utf8"), rel)) found.push(`${rel}:${hit}`);
    }
    expect(found, `use byCount / plural / count from utils/words:\n${found.join("\n")}`).toEqual([]);
  });
});
