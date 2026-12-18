// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useEffect, useState } from "react";
import { Section } from "./ui";
import { resetSectionChoicesForTests, sectionChoice } from "./sectionChoices";

// 2.7.0 — a Section folds only when its caller gives it a stable id, and the
// choice is kept in this browser per page and section. What is pinned: no id
// is exactly the old markup; the toggle is a real button; the choice is
// stored and read back; two panels showing the same section fold together; a
// folded body is not rendered (so it loads nothing) unless it holds a draft;
// a folded section shows its mark; and a browser that refuses storage still
// folds for the visit.

beforeEach(() => {
  localStorage.clear();
  resetSectionChoicesForTests();
});
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("Section — folding (2.7.0)", () => {
  it("renders exactly as before when it has no id", () => {
    const { container } = render(
      <Section title="Analytics" actions={<button type="button">Act</button>}>
        <p>body</p>
      </Section>,
    );
    expect(screen.queryByRole("button", { name: /Analytics/ })).toBeNull();
    expect(container.innerHTML).toMatchInlineSnapshot(
      `"<div><div style="display: flex; align-items: center; gap: 8px; padding-bottom: 6px; border-bottom: 1px solid ${getComputedBorder(container)}; margin-bottom: 10px;"><span style="font-size: 13px; font-weight: 600; color: ${getComputedTitle(container)};">Analytics</span><span style="margin-left: auto; display: inline-flex; gap: 6px;"><button type="button">Act</button></span></div><p>body</p></div>"`,
    );
  });

  it("folds and unfolds from its title, and remembers the choice", () => {
    const { unmount } = render(
      <Section title="Analytics" collapseId="jobs.analytics" actions={<button type="button">Act</button>}>
        <p>body</p>
      </Section>,
    );
    const toggle = screen.getByRole("button", { name: "Analytics" });
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByText("body")).toBeNull();
    expect(screen.queryByRole("button", { name: "Act" })).toBeNull();
    expect(sectionChoice("jobs.analytics")).toBe(false);
    unmount();

    render(
      <Section title="Analytics" collapseId="jobs.analytics">
        <p>body</p>
      </Section>,
    );
    expect(screen.queryByText("body")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Analytics" }));
    expect(screen.getByText("body")).toBeTruthy();
  });

  it("folds every panel showing the same section together", () => {
    render(
      <>
        <Section title="One" collapseId="jobs.schedules">
          <p>first</p>
        </Section>
        <Section title="Two" collapseId="jobs.schedules">
          <p>second</p>
        </Section>
      </>,
    );
    fireEvent.click(screen.getByRole("button", { name: "One" }));
    expect(screen.queryByText("first")).toBeNull();
    expect(screen.queryByText("second")).toBeNull();
  });

  it("starts folded when its default says so, until someone chooses", () => {
    render(
      <Section title="Inventory" collapseId="scopes.inventory" defaultOpen={false}>
        <p>hosts</p>
      </Section>,
    );
    expect(screen.queryByText("hosts")).toBeNull();
    expect(sectionChoice("scopes.inventory")).toBeUndefined();
  });

  it("does not render a folded body, so a child's request is not made", () => {
    const loads = vi.fn();
    function Loader() {
      useEffect(() => loads(), []);
      return <p>loaded</p>;
    }
    localStorage.setItem("am_sections", JSON.stringify({ "jobs.analytics": false }));
    render(
      <Section title="Analytics" collapseId="jobs.analytics">
        <Loader />
      </Section>,
    );
    expect(loads).not.toHaveBeenCalled();
  });

  it("keeps a draft through a fold when the body is kept mounted", () => {
    function Draft() {
      const [v, setV] = useState("");
      return <input aria-label="draft" value={v} onChange={(e) => setV(e.target.value)} />;
    }
    render(
      <Section title="Settings" collapseId="runners.settings" keepMounted>
        <Draft />
      </Section>,
    );
    fireEvent.change(screen.getByLabelText("draft"), { target: { value: "typed" } });
    fireEvent.click(screen.getByRole("button", { name: "Settings" }));
    const hidden = screen.getByLabelText("draft") as HTMLInputElement;
    expect((hidden.parentElement as HTMLElement).style.display).toBe("none");
    fireEvent.click(screen.getByRole("button", { name: "Settings" }));
    expect((screen.getByLabelText("draft") as HTMLInputElement).value).toBe("typed");
  });

  it("shows a folded section's mark, and not an open one's", () => {
    render(
      <Section title="Lint (2)" collapseId="scripts.lint" mark="⚠ 2 findings">
        <p>findings</p>
      </Section>,
    );
    expect(screen.queryByText("⚠ 2 findings")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Lint (2)" }));
    expect(screen.getByText("⚠ 2 findings")).toBeTruthy();
  });

  it("still folds for the visit when the browser refuses storage", () => {
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("QuotaExceeded");
    });
    render(
      <Section title="Analytics" collapseId="jobs.analytics">
        <p>body</p>
      </Section>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Analytics" }));
    expect(screen.queryByText("body")).toBeNull();
    expect(sectionChoice("jobs.analytics")).toBe(false);
  });
});

// The theme's tokens are whatever the test's theme module set: read them back
// from the rendered node so the snapshot pins the markup, not a palette.
function getComputedBorder(container: HTMLElement) {
  return ((container.firstChild as HTMLElement).firstChild as HTMLElement).style.borderBottom.replace(/^1px solid /, "");
}
function getComputedTitle(container: HTMLElement) {
  return (((container.firstChild as HTMLElement).firstChild as HTMLElement).firstChild as HTMLElement).style.color;
}
