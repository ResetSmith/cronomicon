// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { AnnotationSection } from "./Annotation";
import { ReferenceRow } from "./ReferenceBindings";
import { resetSectionChoicesForTests } from "./sectionChoices";
import { Section, SectionLook } from "./ui";

// 2.7.2 — the shared pieces the job's panel draws in a form of its own. Every
// other screen keeps the usual form, so each is held both ways.

beforeEach(() => {
  localStorage.clear();
  resetSectionChoicesForTests();
});
afterEach(cleanup);

describe("Section's plain look", () => {
  const draw = (plain: boolean) => {
    const s = <Section title="Schedules" collapseId="t.schedules">body</Section>;
    render(plain ? <SectionLook.Provider value="plain">{s}</SectionLook.Provider> : s);
    return screen.getByRole("button", { name: "Schedules" });
  };
  it.each([true, false])("folds from its heading either way (plain: %s)", (plain) => {
    const b = draw(plain);
    expect(b.getAttribute("aria-expanded")).toBe("true");
    fireEvent.click(b);
    expect(b.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByText("body")).toBeNull();
  });
  it("puts the arrow after the title only when plain", () => {
    expect(draw(true).parentElement!.textContent).toMatch(/^Schedules.*[▼▶]$/);
    cleanup();
    expect(draw(false).parentElement!.textContent).toMatch(/^[▼▶].*Schedules$/);
  });
});

describe("ReferenceRow, quiet", () => {
  const reason = "resolves to the stored secret in scope Production";
  const row = (ok: boolean, quiet: boolean) =>
    render(<ul><ReferenceRow b={{ kind: "secret", name: "DB", reference: "CRONOMICON_SECRET_DB" }} v={{ ok, reason, source: "stored" } as never} quiet={quiet} /></ul>);
  const hidden = (el: HTMLElement) => el.style.position === "absolute";
  it("keeps a healthy reference's sentence for a screen reader and on hover only", () => {
    const { container } = row(true, true);
    expect(hidden(screen.getByText(reason, { exact: false }))).toBe(true);
    expect(container.querySelector(`[title*="${reason}"]`)).toBeTruthy();
  });
  it("shows it on any reference that does not resolve, and everywhere else", () => {
    row(false, true);
    expect(hidden(screen.getByText(reason, { exact: false }))).toBe(false);
    cleanup();
    row(true, false);
    expect(hidden(screen.getByText(reason, { exact: false }))).toBe(false);
  });
});

describe("AnnotationSection as a line", () => {
  const value = { critical: true, contact: "DBA on call", notes: "Rerun before 06:00.", notesBy: "a@example.com", notesAt: "2026-12-10T10:00:00Z" };
  it("has no heading to fold, and opens the same form in place", () => {
    render(<AnnotationSection kind="job" line value={value as never} onSave={vi.fn()} />);
    expect(screen.queryByRole("button", { name: /^Notes/ })).toBeNull();
    for (const t of ["Critical", "DBA on call", "Rerun before 06:00."]) expect(screen.getByText(t)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    expect((screen.getByDisplayValue("DBA on call") as HTMLInputElement).tagName).toBe("INPUT");
    expect(screen.getByRole("button", { name: "Save" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.getByText("Rerun before 06:00.")).toBeTruthy();
  });
  it("offers a note where there is none", () => {
    render(<AnnotationSection kind="job" line value={{ critical: false, contact: "", notes: "" } as never} onSave={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: /Add a note/ }));
    expect(screen.getByRole("button", { name: "Save" })).toBeTruthy();
  });
});
