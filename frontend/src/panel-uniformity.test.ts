import { describe, expect, it } from "vitest";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import ts from "typescript";

// 2.7.2 — the expanded (detail) panels say the same thing the same way: one
// button size, two text sizes, one label, one Tags section. Measured on the
// running app before this, they held four button heights and labels in three
// styles. The rules are the comment at the top of components/panelParts.tsx;
// this holds them in the source: everything written inside a <PanelStack>, and
// inside the components named below that a panel is made of.

const ROOT = __dirname;

/** Components a panel draws and that are written outside its <PanelStack>. */
const PARTS: Record<string, string[]> = {
  "components/panelParts.tsx": ["PanelBar", "Facts", "TagsSection", "StatusStrip", "StripCell", "StripState", "StripFact", "StripRow"],
  "components/Annotation.tsx": ["AnnotationSection"],
  "components/ReferenceBindings.tsx": ["DeliverAs", "ReferenceBindingsEditor", "JobKeyField"],
  "views/Jobs.tsx": ["JobDetail", "JobSource", "JobLogin"],
  "views/Runners.tsx": ["RunnerDetail", "RunnerTags"],
  "views/runners/RunnerKeys.tsx": ["RunnerKeysSection"],
  "views/runners/CertGrants.tsx": ["RunnerCertGrantsSection"],
  "views/scopes/AgenciesTab.tsx": ["AgencyDetailPanel", "AgencyElsewhere", "VaultPathsEditor", "GroupsEditor", "ConcurrencyEditor"],
  "views/envvars/KeyRunners.tsx": ["KeyRunnersPanel"],
  "views/envvars/RowUsage.tsx": ["RowUsagePanel"],
  "views/envvars/ui.tsx": ["ReferenceField"],
  "views/history/RunNotes.tsx": ["RunNotesPanel"],
  "views/history/ExecutionsTab.tsx": ["RunDetail", "RunReceived"],
  "views/workflows/WorkflowRunDetail.tsx": ["WorkflowRunDetail", "StepRow"],
  "views/workflows/WorkflowStatusStrip.tsx": ["WorkflowStatusStrip"],
  "views/Workflows.tsx": ["WorkflowManaged", "WorkflowAnnotation"],
  "views/Schedules.tsx": ["ScheduleDetail", "ScheduleManaged"],
  "views/Scripts.tsx": ["ScriptDetail", "ScriptBody", "ScriptFileBody", "CodeBlockWithCopy"],
  "views/jobs/JobReceives.tsx": ["JobReceives"],
  "views/jobs/JobStatusStrip.tsx": ["JobStatusStrip"],
  "views/scopes/ScopesTab.tsx": ["InventoryPanel"],
  "views/scopes/ScopeRunners.tsx": ["ScopeRunnersField", "RunsOn"],
  "views/scopes/ScopeCertificates.tsx": ["ScopeCertificatesField", "CertificatesPanel", "ReadinessTable", "BreakGlassForm"],
  "views/envvars/SshKeysTab.tsx": ["PubKeyDownload"],
  "components/MoveMark.tsx": ["MovePanel", "MoveButton"],
  "components/ManagedInGit.tsx": ["ManagedInGit"],
  "components/RecentRuns.tsx": ["RecentRuns"],
  "views/history/RunLog.tsx": ["RunLog"],
};

function files(dir: string): string[] {
  const out: string[] = [];
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    if (statSync(p).isDirectory()) out.push(...files(p));
    else if (name.endsWith(".tsx") && !name.endsWith(".test.tsx")) out.push(p);
  }
  return out;
}

type Tag = ts.JsxOpeningElement | ts.JsxSelfClosingElement;
const isTag = (n: ts.Node): n is Tag => ts.isJsxOpeningElement(n) || ts.isJsxSelfClosingElement(n);
const has = (t: Tag, name: string) => t.attributes.properties.some((a) => ts.isJsxAttribute(a) && a.name.getText() === name);

/** What breaks the rules in one region of a file. */
export function offences(region: ts.Node, sf: ts.SourceFile): string[] {
  const out: string[] = [];
  const say = (n: ts.Node, why: string) => out.push(`${sf.getLineAndCharacterOfPosition(n.getStart(sf)).line + 1}: ${why}`);
  const visit = (n: ts.Node, inButton: boolean) => {
    // A dialog a panel opens is not the panel: its own sizes hold there.
    if (ts.isJsxElement(n) && /^(Modal|ConfirmDialog)$/.test(n.openingElement.tagName.getText(sf))) return;
    if (isTag(n)) {
      const name = n.tagName.getText(sf);
      if (name === "Btn" && !has(n, "small")) say(n, "a Btn that is not small");
      // The line of what is not set says "None", or that it was never told: not a third wording.
      const none = name === "Facts" && n.attributes.properties.find((a) => ts.isJsxAttribute(a) && a.name.getText(sf) === "none");
      if (none && !/^none="(Not recorded|From the agent's own config)"$/.test(none.getText(sf))) say(n, "a wording of its own for what is not set");
      // Its own but uniform: a chip's ✕, a link that acts on this page, and one drawn on the shared box.
      const bare = name === "button" && (/>\s*[✕×]\s*<\/button>$/.test(n.parent.getText(sf)) || /textDecoration: "underline"|\.\.\.smallBtnBox\(\)/.test(n.getText(sf)));
      if (name === "button" && !bare) say(n, "a <button> of its own: use Btn small, or a shared control");
      if (name === "TagEditor" && sf.fileName !== "components/panelParts.tsx") say(n, "tags outside TagsSection");
      if (name === "CopyButton" && n.attributes.properties.some((a) => ts.isJsxAttribute(a) && a.name.getText(sf) === "variant" && /text/.test(a.getText(sf)))) say(n, "a copy control that is not the button");
    }
    if (ts.isPropertyAccessExpression(n) && n.expression.getText(sf) === "c" && /^font(Body|Title|Display)$/.test(n.name.text)) say(n, `text at c.${n.name.text}`);
    if (ts.isPropertyAssignment(n) && n.name.getText(sf) === "fontSize" && ts.isNumericLiteral(n.initializer)) say(n, "a font size that is not a token");
    if (ts.isPropertyAssignment(n) && n.name.getText(sf) === "textTransform" && /uppercase/.test(n.initializer.getText(sf))) say(n, "a label of its own: use Field, SubLabel or fieldLabelStyle");
    if (inButton && (ts.isJsxText(n) || ts.isStringLiteral(n)) && /^\s*([⚙✎↻]|\+ )|→\s*$/.test(n.text)) say(n, `a glyph in a button's words: ${n.text.trim()}`);
    const button = inButton || (ts.isJsxElement(n) && /^(Btn|BtnLink)$/.test(n.openingElement.tagName.getText(sf)));
    ts.forEachChild(n, (k) => visit(k, button));
  };
  visit(region, false);
  return out;
}

function regions(sf: ts.SourceFile, parts: string[]): { nodes: ts.Node[]; missing: string[] } {
  const nodes: ts.Node[] = [];
  const found = new Set<string>();
  const visit = (n: ts.Node) => {
    if (ts.isFunctionDeclaration(n) && n.name && parts.includes(n.name.text)) {
      found.add(n.name.text);
      nodes.push(n);
      return;
    }
    if (ts.isJsxElement(n) && n.openingElement.tagName.getText(sf) === "PanelStack") {
      nodes.push(n);
      return;
    }
    ts.forEachChild(n, visit);
  };
  visit(sf);
  return { nodes, missing: parts.filter((p) => !found.has(p)) };
}

const parse = (name: string, text: string) => ts.createSourceFile(name, text, ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX);

describe("the detail panels are uniform (2.7.2)", () => {
  it("the rules catch what they are for, and leave the rest", () => {
    const run = (jsx: string) => {
      const sf = parse("x.tsx", `const a = <PanelStack>${jsx}</PanelStack>;`);
      return regions(sf, []).nodes.flatMap((n) => offences(n, sf));
    };
    expect(run("<Btn>Edit</Btn>")).toHaveLength(1);
    expect(run("<Btn small>⚙ Edit</Btn>")).toHaveLength(1);
    expect(run("<Btn small>+ Add</Btn>")).toHaveLength(1);
    expect(run("<button>Edit</button>")).toHaveLength(1);
    expect(run("<TagEditor tags={[]} />")).toHaveLength(1);
    expect(run("<div style={{ fontSize: c.fontBody }} />")).toHaveLength(1);
    expect(run("<div style={{ fontSize: 12 }} />")).toHaveLength(1);
    expect(run('<div style={{ textTransform: "uppercase" }} />')).toHaveLength(1);
    expect(run('<CopyButton variant="text" text="x" />')).toHaveLength(1);
    expect(run("<Modal><Btn>Save</Btn></Modal>")).toHaveLength(0);
    expect(run("<Btn small>Edit</Btn>")).toHaveLength(0);
  });

  it("no panel has a button, a text size or a label of its own", () => {
    const bad: string[] = [];
    let panels = 0;
    for (const p of files(ROOT)) {
      const rel = relative(ROOT, p);
      const sf = parse(rel, readFileSync(p, "utf8"));
      const { nodes, missing } = regions(sf, PARTS[rel] ?? []);
      panels += nodes.length;
      for (const m of missing) bad.push(`${rel}: ${m} is listed here and is not in the file`);
      for (const n of nodes) bad.push(...offences(n, sf).map((o) => `${rel}:${o}`));
    }
    expect(bad).toEqual([]);
    expect(panels).toBeGreaterThan(20);
  });
});
