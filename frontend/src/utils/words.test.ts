import { describe, expect, it } from "vitest";
import { byCount, count, plural } from "./words";

describe("words (2.7.2)", () => {
  it("byCount is one only at exactly 1", () => {
    expect(byCount(0, "a", "b")).toBe("b");
    expect(byCount(1, "a", "b")).toBe("a");
    expect(byCount(2, "a", "b")).toBe("b");
    expect(byCount(undefined, "a", "b")).toBe("b");
  });
  it("plural and count", () => {
    expect(plural(1, "host")).toBe("host");
    expect(plural(2, "host")).toBe("hosts");
    expect(plural(2, "entry", "entries")).toBe("entries");
    expect(count(0, "host")).toBe("0 hosts");
    expect(count(1, "match", "matches")).toBe("1 match");
  });
});
