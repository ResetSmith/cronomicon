// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { act } from "@testing-library/react";
import { ZoneDateTimeInput } from "./ZoneDateTimeInput";
import { TimeProvider, useTime } from "../timezone-context";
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

  it("on leaving the field, shows the instant still held (a parent that ignores a clear)", () => {
    setAppZone("UTC");
    function KeepsIt() {
      const [v, setV] = useState<string | null>("2026-12-21T14:00:00Z");
      return <ZoneDateTimeInput value={v} onChange={(iso) => iso && setV(iso)} ariaLabel="When" />;
    }
    render(<KeepsIt />);
    const input = screen.getByLabelText("When") as HTMLInputElement;
    fireEvent.change(input, { target: { value: "" } });
    expect(input.value).toBe("");
    fireEvent.blur(input);
    expect(input.value).toBe("2026-12-21T14:00");
  });

  it("re-reads the digits when the zone changes, keeping the instant", async () => {
    let setZone: (z: string) => void = () => {};
    function Grab() {
      setZone = useTime().setZone;
      return null;
    }
    render(
      <TimeProvider>
        <Grab />
        <Harness initial="2026-12-21T05:00:00Z" />
      </TimeProvider>,
    );
    const input = screen.getByLabelText("When") as HTMLInputElement;
    await act(async () => setZone("UTC"));
    expect(input.value).toBe("2026-12-21T05:00");
    await act(async () => setZone("Asia/Tokyo"));
    expect(input.value).toBe("2026-12-21T14:00");
    expect(screen.getByTestId("iso").textContent).toBe("2026-12-21T05:00:00Z");
  });
});

