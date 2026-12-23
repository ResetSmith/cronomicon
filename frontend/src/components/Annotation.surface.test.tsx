// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";

import { AnnotationSection } from "./Annotation";

afterEach(cleanup);

// EP-1 kept the notes on an opaque card, since the expanded row behind them was
// a translucent tint. Since 2.7.2 they are a line of the panel's status strip,
// which is the opaque surface: a card of their own would be a box in a box.
const surfaces = (container: HTMLElement) =>
  [...container.querySelectorAll("div")].filter((d) => d.style.background !== "" && d.style.borderRadius !== "");

const show = (value: { critical: boolean; contact: string; notes: string }) =>
  render(<AnnotationSection kind="job" value={value} onSave={vi.fn()} />);

describe("AnnotationSection — no surface of its own (2.7.2)", () => {
  it("reads as one line: the chip, the contact and the notes", () => {
    const { container } = show({ critical: true, contact: "ops@example.com", notes: "check the mount first" });
    const line = screen.getByRole("group", { name: "Notes" });
    expect(line.textContent).toContain("Critical");
    expect(line.textContent).toContain("ops@example.com");
    expect(line.textContent).toContain("check the mount first");
    expect(surfaces(container)).toHaveLength(0);
  });

  it("offers a note where there is none", () => {
    const { container } = show({ critical: false, contact: "", notes: "" });
    expect(screen.getByRole("button", { name: "Add note" })).toBeTruthy();
    expect(surfaces(container)).toHaveLength(0);
  });

  it("edits in place, its inputs carrying their own surfaces", () => {
    const { container } = show({ critical: false, contact: "", notes: "a note" });
    fireEvent.click(screen.getByText("Edit"));
    expect(container.querySelector("textarea")).toBeTruthy();
    expect(surfaces(container)).toHaveLength(0);
  });
});
