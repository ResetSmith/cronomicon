// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { ZoneDateTimeInput } from "./ZoneDateTimeInput";
import { resetTimeForTests, setAppZone } from "../utils/datetime";

afterEach(() => {
  cleanup();
  resetTimeForTests();
});

function Harness({ initial }: { initial: string | null }) {
  const [v, setV] = useState<string | null>(initial);
  return (
    <>
      <ZoneDateTimeInput value={v} onChange={setV} ariaLabel="When" />
      <span data-testid="iso">{v ?? "none"}</span>
      <button onClick={() => setV("2026-07-01T00:00:00Z")}>set</button>
    </>
  );
}

describe("ZoneDateTimeInput (2.7.2)", () => {
  it("shows and reads the digits in the APP zone, and names it", () => {
    setAppZone("Asia/Tokyo"); // the tests run in UTC: the browser's zone differs
    render(<Harness initial="2026-12-21T05:00:00Z" />);
    const input = screen.getByLabelText("When") as HTMLInputElement;
    expect(input.value).toBe("2026-12-21T14:00"); // Tokyo, not UTC's 05:00
    expect(screen.getByText("Asia/Tokyo")).toBeTruthy();
    fireEvent.change(input, { target: { value: "2026-12-24T09:30" } });
    expect(screen.getByTestId("iso").textContent).toBe("2026-12-24T00:30:00Z");
  });

  it("clears to none, and follows a value set from outside", () => {
    setAppZone("UTC");
    render(<Harness initial={null} />);
    const input = screen.getByLabelText("When") as HTMLInputElement;
    expect(input.value).toBe("");
    fireEvent.change(input, { target: { value: "2026-12-24T09:30" } });
    fireEvent.change(input, { target: { value: "" } });
    expect(screen.getByTestId("iso").textContent).toBe("none");
    fireEvent.click(screen.getByText("set"));
    expect(input.value).toBe("2026-07-01T00:00");
  });
});
