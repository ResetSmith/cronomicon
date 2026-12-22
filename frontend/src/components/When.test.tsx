// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, render } from "@testing-library/react";
import { When } from "./When";
import { resetTimeForTests, setAppZone, setClock } from "../utils/datetime";

afterEach(() => {
  cleanup();
  resetTimeForTests();
  vi.useRealTimers();
});

describe("When (2.7.2)", () => {
  it("draws the stamp, with the relative words in the title", () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-21T15:22:00Z"));
    setAppZone("UTC");
    const { container } = render(<When iso="2026-12-21T14:22:00Z" />);
    const t = container.querySelector("time")!;
    expect(t.textContent).toBe("Dec 21, 14:22");
    expect(t.getAttribute("title")).toBe("1h ago");
    expect(t.getAttribute("dateTime")).toBe("2026-12-21T14:22:00Z");
  });

  it("follows the clock, and `full` adds the year and seconds", () => {
    setAppZone("UTC");
    setClock("12h");
    const { container } = render(<When iso="2026-12-21T14:22:05Z" full />);
    expect(container.querySelector("time")!.textContent).toBe("Dec 21, 2026, 2:22:05 PM");
  });

  it("relative: the words, the full stamp in the title, and it ticks", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-21T14:22:40Z"));
    setAppZone("UTC");
    const { container } = render(<When iso="2026-12-21T14:22:00Z" relative />);
    const t = container.querySelector("time")!;
    expect(t.textContent).toBe("40s ago");
    expect(t.getAttribute("title")).toBe("Dec 21, 2026, 14:22:00");
    act(() => {
      vi.advanceTimersByTime(30_000);
    });
    expect(container.querySelector("time")!.textContent).toBe("1m ago");
  });

  it("an empty value draws `empty`; an unreadable one draws as it came", () => {
    const { container, rerender } = render(<When iso={null} empty="never" />);
    expect(container.textContent).toBe("never");
    rerender(<When iso="" />);
    expect(container.textContent).toBe("—");
    rerender(<When iso="not-a-date" />);
    expect(container.textContent).toBe("not-a-date");
    expect(container.querySelector("time")).toBeNull();
  });
});
