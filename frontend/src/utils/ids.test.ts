import { describe, expect, it } from "vitest";
import { shortFingerprint, shortHash, shortId } from "./ids";

describe("short identifiers (2.7.2)", () => {
  it("shortId keeps two same-minute runs apart", () => {
    expect(shortId("019ec1a6-3c4d-74f7-8bbc-86dfd09d5474")).toBe("3c4d-74f7…d5474");
    expect(shortId("019ec1a6-3c4e-74f7-8bbc-86dfd09d9999")).toBe("3c4e-74f7…d9999");
    expect(shortId("legacy-run-identifier-42")).toBe("legacy…er-42");
    expect(shortId(null)).toBe("—");
  });
  it("shortFingerprint keeps the algorithm and 16 characters", () => {
    expect(shortFingerprint("SHA256:abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG")).toBe("SHA256:abcdefghijklmnop…");
    expect(shortFingerprint("SHA256:short")).toBe("SHA256:short");
    expect(shortFingerprint("")).toBe("—");
  });
  it("shortHash drops sha256: and keeps len digits", () => {
    expect(shortHash("sha256:0123456789abcdef")).toBe("0123456789ab");
    expect(shortHash("0123456789abcdef", 8)).toBe("01234567");
    expect(shortHash(undefined)).toBe("—");
  });
});
