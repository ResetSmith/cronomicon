import { describe, expect, it } from "vitest";
import { PERMISSIONS, PERMISSION_ORDER, permissionLabel } from "./permissions";

describe("the permission words (2.7.2)", () => {
  it("lists every permission once, in the wire order", () => {
    expect([...PERMISSION_ORDER].sort()).toEqual(Object.keys(PERMISSIONS).sort());
    expect(new Set(PERMISSION_ORDER).size).toBe(PERMISSION_ORDER.length);
  });
  it("uses the plain words (UN-Q1)", () => {
    expect(permissionLabel("triggerJobs")).toBe("Run jobs");
    expect(permissionLabel("killJobs")).toBe("Stop and pause");
    expect(permissionLabel("configureApp")).toBe("Configure");
    expect(permissionLabel("manageRoles")).toBe("Manage access");
    expect(permissionLabel("someFuturePermission")).toBe("someFuturePermission");
  });
});
