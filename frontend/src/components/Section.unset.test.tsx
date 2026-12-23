// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { useState } from "react";
import { BtnLink, Section } from "./ui";
import { Facts, TagsSection } from "./panelParts";
import { resetSectionChoicesForTests } from "./sectionChoices";

// 2.7.2 — a section of an expanded panel with nothing set, or at its default,
// starts as its heading and the words that say so.
beforeEach(() => {
  localStorage.clear();
  resetSectionChoicesForTests();
});
afterEach(cleanup);

const head = (name: RegExp = /^Tags/) => screen.getByRole("button", { name });
const isOpen = (name?: RegExp) => head(name).getAttribute("aria-expanded") === "true";
const S = (p: Partial<Parameters<typeof Section>[0]>) => (
  <Section title="Tags" collapseId="jobs.tags" {...p}>
    body
  </Section>
);

describe("a section with nothing set", () => {
  it("is compact, says so, and keeps its actions in reach", () => {
    render(S({ unset: "None", actions: <button>Edit</button> }));
    expect(isOpen()).toBe(false);
    expect(screen.getByText("None")).toBeTruthy();
    expect(screen.queryByText("body")).toBeNull();
    expect(screen.getByRole("button", { name: "Edit" })).toBeTruthy();
  });

  it("is open when something is set, and never says None of what is not read", () => {
    const { rerender } = render(S({ unset: undefined }));
    expect(isOpen()).toBe(true);
    expect(screen.queryByText("None")).toBeNull();
    rerender(S({ unset: "None" }));
    expect(isOpen()).toBe(false);
    rerender(S({ unset: false }));
    expect(isOpen()).toBe(true);
  });

  it("opened by hand is open for this visit only: the next empty one is compact, the next set one open", () => {
    const first = render(S({ unset: "None" }));
    fireEvent.click(head());
    expect(isOpen()).toBe(true);
    first.unmount();
    const second = render(S({ unset: "None" }));
    expect(isOpen()).toBe(false);
    second.unmount();
    render(S({ unset: false }));
    expect(isOpen()).toBe(true);
  });

  it("keeps no choice made on its title while its form is open", () => {
    const { rerender } = render(S({ unset: false, editing: true }));
    fireEvent.click(head());
    expect(isOpen()).toBe(true);
    rerender(S({ unset: false, editing: false }));
    expect(isOpen()).toBe(true);
  });

  it("does not fold under the hand that empties it, and folds a set one as chosen before", () => {
    const { rerender, unmount } = render(S({ unset: false }));
    rerender(S({ unset: "None" }));
    expect(isOpen()).toBe(true);
    unmount();
    const set = render(S({ unset: false }));
    fireEvent.click(head());
    set.unmount();
    render(S({ unset: false }));
    expect(isOpen()).toBe(false);
  });

  it("still shows a warning, and opens for its own form", () => {
    const { rerender } = render(S({ unset: "None", mark: "⚠ it can run nothing" }));
    expect(screen.getByText("⚠ it can run nothing")).toBeTruthy();
    rerender(S({ unset: "None", editing: true }));
    expect(isOpen()).toBe(true);
    rerender(S({ unset: "None", editing: false }));
    expect(isOpen()).toBe(false);
  });
});

describe("Facts", () => {
  it("shows what is set, and names the rest on one line", () => {
    render(<Facts items={[{ label: "Owner", value: "ops" }, { label: "Description", value: "" }, { label: "Limit", value: null }, { label: "Retries", value: 0 }]} />);
    expect(screen.getByText("ops")).toBeTruthy();
    // Zero is a value.
    expect(screen.getByText("0")).toBeTruthy();
    expect(screen.getByText("None: Description, Limit")).toBeTruthy();
  });

  it("has no such line when all are set", () => {
    render(<Facts items={[{ label: "Owner", value: "ops" }]} />);
    expect(screen.queryByText(/^None/)).toBeNull();
  });
});

describe("TagsSection", () => {
  it("stays open while the first tag is added and the last removed", () => {
    const Host = () => {
      const [tags, setTags] = useState<string[]>([]);
      return (
        <>
          <TagsSection collapseId="jobs.tags" tags={tags} onChange={setTags} />
          <button onClick={() => setTags(tags.length ? [] : ["nightly"])}>flip</button>
        </>
      );
    };
    render(<Host />);
    expect(isOpen()).toBe(false);
    fireEvent.click(head());
    fireEvent.click(screen.getByRole("button", { name: "flip" }));
    expect(head().textContent).toBe("Tags (1)");
    expect(isOpen()).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "flip" }));
    expect(isOpen()).toBe(true);
  });

  it("says a tag was not saved on its folded heading", () => {
    render(<TagsSection collapseId="jobs.tags" tags={[]} onChange={() => {}} error="refused" />);
    expect(screen.getByText("⚠ not saved")).toBeTruthy();
  });
});

describe("BtnLink", () => {
  it("is a link, in the app or in a new tab", () => {
    render(
      <MemoryRouter>
        <BtnLink to="/jobs?job=u1">Open job</BtnLink>
        <BtnLink to="https://git.example/x" external>
          Edit in GitLab
        </BtnLink>
      </MemoryRouter>,
    );
    expect(screen.getByRole("link", { name: "Open job" }).getAttribute("href")).toBe("/jobs?job=u1");
    const out = screen.getByRole("link", { name: "Edit in GitLab" });
    expect(out.getAttribute("target")).toBe("_blank");
    expect(out.getAttribute("rel")).toBe("noreferrer");
  });
});
