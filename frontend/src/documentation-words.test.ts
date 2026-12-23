// Reads files only: the default node environment.
import { describe, expect, it } from "vitest";
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { PERMISSIONS } from "./api/permissions";

// 2.7.2 (UN-Q1): a permission is called what the app's role editor calls it
// (api/permissions.ts), in the documents and in what the app says. Before, the
// manuals and the courses had three names for one permission, the role editor
// a fourth, and a refusal a fifth.
//
// A document's text is compared with its entities decoded and its white space
// collapsed, since a phrase is often broken over two lines of the source. The
// API's keys (configureApp, manageRoles) are one word and do not match.
//
// Some of the former names are plain English too ("you trigger jobs that…",
// "how to configure application logging"). So one counts when it is written as
// a name: with its capital, alone in an element or in quotation marks, or
// before the word "permission".
//
// Where a document sets the old names beside the new, for an upgrade, the
// passage stands between <!-- old-words --> and <!-- /old-words -->, and is
// left out here. CHANGELOG.md is history and is not read.

const ROOT = join(dirname(fileURLToPath(import.meta.url)), "..", "..");
const DOCS = join(ROOT, "documentation");

const FORMER = ["trigger jobs", "kill jobs", "manage env vars", "manage roles", "configure app", "configure application"];
const OPEN = "\u0001"; // stands where a tag, or Markdown's emphasis, was

function decode(s: string): string {
  const named: Record<string, string> = { nbsp: " ", amp: "&", ldquo: "“", rdquo: "”", lsquo: "‘", rsquo: "’", quot: '"', shy: "", zwnj: "" };
  return s
    .replace(/&#x([0-9a-f]+);/gi, (_, h: string) => String.fromCodePoint(parseInt(h, 16)))
    .replace(/&#(\d+);/g, (_, d: string) => String.fromCodePoint(Number(d)))
    .replace(/&([a-z]+);/gi, (m, n: string) => named[n.toLowerCase()] ?? m)
    .replace(/\u00ad/g, "");
}

function text(doc: string): string {
  return decode(
    doc
      .replace(/<!-- old-words -->[\s\S]*?<!-- \/old-words -->/g, " ")
      .replace(/<(style|script)[\s\S]*?<\/\1>/g, " ")
      .replace(/<[^>]+>/g, OPEN)
      .replace(/\*+/g, OPEN),
  ).replace(/\s+/g, " ");
}

/** former is every former permission name a document uses as a name. */
function former(doc: string): string[] {
  const marked = text(doc);
  const plain = marked.replaceAll(OPEN, " ").replace(/\s+/g, " ");
  return FORMER.filter((name) => {
    const cap = `${name[0].toUpperCase()}${name.slice(1)}`;
    // "Configure App", "Configure app" and "CONFIGURE APP", not "configure app".
    const capital = new RegExp(`\\b${cap[0]}${name.slice(1).replace(/[a-z]/g, (ch) => `[${ch}${ch.toUpperCase()}]`)}\\b`);
    const before = new RegExp(`\\b${name} permission\\b`, "i");
    const alone = new RegExp(`[${OPEN}"'“‘]\\s*${name}\\s*[${OPEN}"'”’]`, "i");
    return capital.test(plain) || before.test(plain) || alone.test(marked);
  });
}

function filesUnder(dir: string, ext: RegExp): string[] {
  return readdirSync(dir, { withFileTypes: true, recursive: true })
    .filter((e) => e.isFile() && ext.test(e.name))
    .map((e) => join(e.parentPath, e.name));
}

describe("the documents' names for the permissions", () => {
  const files = [
    ...filesUnder(DOCS, /\.html$/),
    ...["README.md", "UPGRADING.md", "backend/README.md", "frontend/README.md"].map((f) => join(ROOT, f)),
    ...filesUnder(join(ROOT, "backend", "deploy"), /\.md$/),
  ];

  it("reads every page", () => {
    expect(files.filter((f) => f.endsWith(".html")).length).toBeGreaterThanOrEqual(11);
    expect(files.length).toBeGreaterThanOrEqual(17);
  });

  for (const f of files) {
    it(`${f.slice(ROOT.length + 1)} uses no former name`, () => {
      expect(former(readFileSync(f, "utf8"))).toEqual([]);
    });
  }

  it("sees a former name however it is written", () => {
    for (const s of [
      "needs <em>Configure\n      app</em> on it",
      "<strong>Manage</strong> env\n vars",
      "<li>Trigger\n jobs</li>",
      "<em>trigger jobs</em>, <em>kill jobs</em>",
      "the trigger jobs permission",
      "Trigger Jobs",
      "&ldquo;trigger jobs&rdquo;",
      "Kill&#160;jobs",
      "Manage env&shy; vars",
      "needs *manage roles* there",
    ])
      expect(former(s), s).not.toEqual([]);
  });

  it("lets the plain verbs, an API key and a marked passage be", () => {
    for (const s of [
      "<code>configureApp</code>, you trigger jobs that exist",
      "Administrators manage roles and grants here.",
      "An operator may kill jobs that hang.",
      "how to configure application logging",
      "<!-- old-words -->Kill jobs<!-- /old-words -->",
    ])
      expect(former(s), s).toEqual([]);
  });

  // The manual a person looks a permission up in names every one of them.
  it("both manuals name every permission as the app does", () => {
    for (const f of ["user-manual.html", "administrator-manual.html"]) {
      const marked = text(readFileSync(join(DOCS, f), "utf8"));
      for (const { label } of Object.values(PERMISSIONS))
        expect(new RegExp(`${OPEN}\\s*${label}\\s*[.:]?\\s*${OPEN}`).test(marked), `${f} names ${label}`).toBe(true);
    }
  });
});

// What the app itself says: a button's reason, a refusal's message, the
// contract's prose. These are code, so only the capitalised names count, and
// "the Compose permission", which the role editor never listed.
describe("the app's own names for the permissions", () => {
  const SAID = /\b(Manage [Ee]nv [Vv]ars|Kill [Jj]obs|Trigger [Jj]obs|Configure [Aa]pp(lication)?|Manage [Rr]oles)\b|\bCompose(<\/strong>)? permission\b|\btakes [Cc]ompose\b/;

  /** Each line that says one, comments left out. */
  function says(files: string[]): string[] {
    return files.flatMap((f) =>
      readFileSync(f, "utf8")
        .split("\n")
        .flatMap((line, i) =>
          SAID.test(line.replace(/(^|\s)\/\/.*$/, "").replace(/^\s*(\{?\/)?\*.*$/, "")) ? [`${f.slice(ROOT.length + 1)}:${i + 1}`] : [],
        ),
    );
  }

  it("no screen uses a former one", () => {
    const files = filesUnder(join(ROOT, "frontend", "src"), /\.tsx?$/).filter((f) => !/\.test\.tsx?$|schema\.d\.ts$/.test(f));
    expect(files.length).toBeGreaterThan(150);
    expect(says(files)).toEqual([]);
  });

  it("no message of the server, and no line of the contract, uses a former one", () => {
    const go = filesUnder(join(ROOT, "backend", "internal"), /\.go$/).filter((f) => !f.endsWith("_test.go"));
    expect(go.length).toBeGreaterThan(200);
    expect(says([...go, join(ROOT, "openapi.yaml")])).toEqual([]);
  });
});
