// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { WindowEditor } from "./WindowEditor";
import { resetTimeForTests, setAppZone } from "../../utils/datetime";

afterEach(() => {
  cleanup();
  resetTimeForTests();
});

// 2.7.2 (F7): a schedule's window is typed in the application's timezone and
// the field names it; in once mode the start is the fire, and says so.
describe("WindowEditor (2.7.2)", () => {
  it("reads the start in the app zone and names the zone", () => {
    setAppZone("Asia/Tokyo");
    const onChange = vi.fn();
    render(<WindowEditor value={{ startAt: null, endAt: null }} onChange={onChange} />);
    expect(screen.getByLabelText("Starts")).toBeTruthy();
    expect(screen.getAllByText("Asia/Tokyo").length).toBe(2);
    fireEvent.change(screen.getByLabelText("Starts"), { target: { value: "2026-12-24T09:00" } });
    expect(onChange).toHaveBeenCalledWith({ startAt: "2026-12-24T00:00:00Z", endAt: null });
  });

  it("labels the start Fires at in once mode", () => {
    render(<WindowEditor value={{ startAt: null, endAt: null }} onChange={() => {}} startIsFireInstant />);
    expect(screen.getByLabelText("Fires at")).toBeTruthy();
  });
});
