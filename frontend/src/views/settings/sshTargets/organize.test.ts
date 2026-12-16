import { describe, expect, it } from "vitest";
import { NO_FILTERS, NO_KEY, filtersSet, groupByScope, keyName, matchesHost, statusBucket, type HostFilters, type OrganizedHost } from "./organize";

// The SSH Targets registry's filters and grouping (ST-O, 2026-12-15).

const host = (over: Partial<OrganizedHost>): OrganizedHost => ({ hostname: "h", ...over });
const f = (over: Partial<HostFilters>): HostFilters => ({ ...NO_FILTERS, ...over });
const none = { key: "", scopeName: "" };

describe("statusBucket", () => {
  it("puts both failures under errors and a record never tested under unverified", () => {
    expect(statusBucket("verified")).toBe("verified");
    expect(statusBucket("reachable")).toBe("reachable");
    expect(statusBucket("cred_error")).toBe("errors");
    expect(statusBucket("conn_error")).toBe("errors");
    expect(statusBucket("unverified")).toBe("unverified");
    expect(statusBucket(undefined)).toBe("unverified");
    expect(statusBucket(null)).toBe("unverified");
  });
});

describe("keyName", () => {
  const labels = new Map([["k1", "deploy_key"]]);
  const labelOf = (id: string) => labels.get(id);
  it("is the SSH key's label, else the key by name, else empty", () => {
    expect(keyName(host({ authCredentialId: "k1" }), labelOf)).toBe("deploy_key");
    expect(keyName(host({ authKeyEnvVar: "OPS_KEY" }), labelOf)).toBe("OPS_KEY");
    // An id that no longer resolves falls back as the cell does.
    expect(keyName(host({ authCredentialId: "gone", authKeyEnvVar: "OPS_KEY" }), labelOf)).toBe("OPS_KEY");
    expect(keyName(host({}), labelOf)).toBe("");
  });
});

describe("matchesHost", () => {
  it("passes everything with no filter", () => {
    expect(filtersSet(NO_FILTERS)).toBe(false);
    expect(matchesHost(host({}), NO_FILTERS, none)).toBe(true);
  });

  it("filters by status, unless asked to leave it out", () => {
    const failed = host({ status: "conn_error" });
    expect(matchesHost(failed, f({ status: "errors" }), none)).toBe(true);
    expect(matchesHost(failed, f({ status: "verified" }), none)).toBe(false);
    expect(matchesHost(failed, f({ status: "verified" }), none, { ignoreStatus: true })).toBe(true);
  });

  it("filters by OS, key and origin", () => {
    expect(matchesHost(host({ os: "Windows" }), f({ os: "Linux" }), none)).toBe(false);
    expect(matchesHost(host({ os: "Linux" }), f({ os: "Linux" }), none)).toBe(true);
    expect(matchesHost(host({}), f({ key: "deploy_key" }), { key: "deploy_key", scopeName: "" })).toBe(true);
    expect(matchesHost(host({}), f({ key: "deploy_key" }), { key: "other", scopeName: "" })).toBe(false);
    expect(matchesHost(host({}), f({ key: NO_KEY }), none)).toBe(true);
    expect(matchesHost(host({}), f({ key: NO_KEY }), { key: "deploy_key", scopeName: "" })).toBe(false);
    expect(matchesHost(host({ scopeId: "s1" }), f({ origin: "imported" }), none)).toBe(true);
    expect(matchesHost(host({ scopeId: "s1" }), f({ origin: "hand" }), none)).toBe(false);
    expect(matchesHost(host({ scopeId: null }), f({ origin: "hand" }), none)).toBe(true);
  });

  it("searches the hostname, address, user, key and scope name, case ignored", () => {
    const h = host({ hostname: "web-01", address: "10.0.0.5", user: "deploy" });
    const ctx = { key: "OPS_KEY", scopeName: "Prod-Web" };
    for (const q of ["WEB-0", "10.0.0", "Deploy", "ops_key", "prod-web", "  web  "]) expect(matchesHost(h, f({ search: q }), ctx), q).toBe(true);
    expect(matchesHost(h, f({ search: "db" }), ctx)).toBe(false);
    expect(filtersSet(f({ search: "  " }))).toBe(false);
  });
});

describe("groupByScope", () => {
  const names = new Map([
    ["s-b", "beta-hosts"],
    ["s-a", "Alpha-hosts"],
  ]);

  it("sections by scope name, then Other scopes, then Written by hand, keeping each record's order", () => {
    const hosts = [
      host({ id: "1", scopeId: null }),
      host({ id: "2", scopeId: "s-b", status: "cred_error" }),
      host({ id: "3", scopeId: "s-gone" }),
      host({ id: "4", scopeId: "s-a" }),
      host({ id: "5", scopeId: "s-b" }),
    ];
    const groups = groupByScope(hosts, names);
    expect(groups.map((g) => [g.key, g.title, g.hosts.map((h) => h.id), g.errors])).toEqual([
      ["s-a", "Alpha-hosts", ["4"], 0],
      ["s-b", "beta-hosts", ["2", "5"], 1],
      ["other", "Other scopes", ["3"], 0],
      ["hand", "Written by hand", ["1"], 0],
    ]);
    expect(groups[0]).toMatchObject({ kind: "scope", scopeId: "s-a" });
    expect(groups[2].scopeId).toBeUndefined();
  });

  it("returns no empty section", () => {
    expect(groupByScope([host({ scopeId: null })], names).map((g) => g.key)).toEqual(["hand"]);
    expect(groupByScope([], names)).toEqual([]);
  });
});
