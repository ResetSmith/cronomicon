// Reads files only: the default node environment.
import { describe, expect, it } from "vitest";
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { PERMISSIONS } from "./api/permissions";

// 2.7.2 (UN-Q1): the documentation calls each permission what the app calls it
// (api/permissions.ts). Before, the manuals and the courses had three names for
// one permission, and the role editor a fourth. This holds the former names out
// of every page under documentation/.
//
// The text is compared with its white space collapsed and its tags dropped,
// since a phrase is often broken over two lines of the source. The API's keys
// (configureApp, manageRoles) are one word and do not match.
//
// The one place that needs the former names is the table of old beside new in
// the administrator manual's upgrade section: it stands between
// <!-- old-words --> and <!-- /old-words -->, and is left out here.

const DOCS = join(dirname(fileURLToPath(import.meta.url)), "..", "..", "documentation");
const FORMER = ["kill jobs", "manage env vars", "manage roles", "configure app", "configure application"];
// "Trigger jobs" is also plain English ("you trigger jobs that ..."), so only
// the capitalised name, or the phrase quoted or emphasised, is the permission.
const FORMER_NAME = [/\bTrigger jobs\b(?! that)/, /["“]trigger jobs["”]/];

function text(html: string): string {
  return html
    .replace(/<!-- old-words -->[\s\S]*?<!-- \/old-words -->/g, " ")
    .replace(/<(style|script)[\s\S]*?<\/\1>/g, " ")
    .replace(/<[^>]+>/g, " ")
    .replace(/&nbsp;/g, " ")
    .replace(/&amp;/g, "&")
    .replace(/\s+/g, " ");
}

function former(html: string): string[] {
  const t = text(html);
  const lower = t.toLowerCase();
  const found = FORMER.filter((p) => new RegExp(`\\b${p}\\b`).test(lower));
  for (const re of FORMER_NAME) if (re.test(t)) found.push(String(re));
  return found;
}

describe("the documentation's names for the permissions", () => {
  const files = readdirSync(DOCS).filter((f) => f.endsWith(".html"));

  it("reads every page", () => {
    expect(files.length).toBeGreaterThanOrEqual(11);
  });

  for (const f of files) {
    it(`${f} uses no former name`, () => {
      expect(former(readFileSync(join(DOCS, f), "utf8"))).toEqual([]);
    });
  }

  it("sees a former name broken over lines or tags, and not an API key", () => {
    expect(former("needs <em>Configure\n      app</em> on it")).not.toEqual([]);
    expect(former("<strong>Manage</strong> env\n vars")).not.toEqual([]);
    expect(former("<li>Trigger\n jobs</li>")).not.toEqual([]);
    expect(former("<code>configureApp</code>, you trigger jobs that exist")).toEqual([]);
    expect(former("<!-- old-words -->Kill jobs<!-- /old-words -->")).toEqual([]);
  });

  // The manual a person looks a permission up in names every one of them.
  it("both manuals name every permission as the app does", () => {
    for (const f of ["user-manual.html", "administrator-manual.html"]) {
      const t = text(readFileSync(join(DOCS, f), "utf8"));
      for (const p of Object.values(PERMISSIONS)) expect(t.includes(p.label), `${f} names ${p.label}`).toBe(true);
    }
  });
});
