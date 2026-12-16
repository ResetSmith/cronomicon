// organize.ts — the filters and the grouping of Settings → SSH Targets' host
// registry (ST-O, 2026-12-15; `.aidata/20261215-ssh-targets-organize.md`).
//
// Pure and dependency-free so each rule is unit-tested on its own. The view
// reads the one host list it already fetched: nothing here asks the server.

/** The fields of a host record these rules read. */
export interface OrganizedHost {
  id?: string | null;
  hostname: string;
  address?: string | null;
  os?: string | null;
  user?: string | null;
  status?: string | null;
  scopeId?: string | null;
  authCredentialId?: string | null;
  authKeyEnvVar?: string | null;
}

/**
 * The four tiles a status counts under. Errors is both failures; a record
 * never tested has no status and is Unverified, as the counts always were.
 */
export type StatusBucket = "verified" | "reachable" | "errors" | "unverified";

export function statusBucket(status?: string | null): StatusBucket {
  if (status === "verified") return "verified";
  if (status === "reachable") return "reachable";
  if (status === "cred_error" || status === "conn_error") return "errors";
  return "unverified";
}

/** The Key filter's value for a record that names no key. */
export const NO_KEY = "__no_key__";

/**
 * The key a record names, as its Auth Key cell shows it: the SSH key's label
 * when its id resolves, else the key name it gives (a key by name), else "".
 */
export function keyName(h: OrganizedHost, labelOf: (credentialId: string) => string | undefined): string {
  return (h.authCredentialId ? labelOf(h.authCredentialId) : undefined) ?? h.authKeyEnvVar ?? "";
}

export type OriginFilter = "" | "imported" | "hand";

export interface HostFilters {
  search: string;
  status: StatusBucket | null;
  os: string; // "" = any
  key: string; // "" = any, NO_KEY = none, else a keyName
  origin: OriginFilter;
}

export const NO_FILTERS: HostFilters = { search: "", status: null, os: "", key: "", origin: "" };

/** Whether anything narrows the list (the "Clear filters" control shows). */
export function filtersSet(f: HostFilters): boolean {
  return f.search.trim() !== "" || f.status !== null || f.os !== "" || f.key !== "" || f.origin !== "";
}

/**
 * Whether a record passes the filters. The search matches the hostname, the
 * address, the user, the key's name and the scope's name, case ignored.
 * `ignoreStatus` leaves the status out: the tiles count what the OTHER
 * filters keep, so their numbers add up to what a click on one shows.
 */
export function matchesHost(
  h: OrganizedHost,
  f: HostFilters,
  ctx: { key: string; scopeName: string },
  opts?: { ignoreStatus?: boolean },
): boolean {
  if (!opts?.ignoreStatus && f.status && statusBucket(h.status) !== f.status) return false;
  if (f.os && (h.os ?? "") !== f.os) return false;
  if (f.key === NO_KEY ? ctx.key !== "" : f.key !== "" && ctx.key !== f.key) return false;
  if (f.origin === "imported" && !h.scopeId) return false;
  if (f.origin === "hand" && h.scopeId) return false;
  const q = f.search.trim().toLowerCase();
  if (!q) return true;
  return [h.hostname, h.address, h.user, ctx.key, ctx.scopeName].some((v) => (v ?? "").toLowerCase().includes(q));
}

/** One section of the By scope view. */
export interface ScopeGroup<T> {
  /** Stable across renders: the scope's id, or "other" / "hand". */
  key: string;
  kind: "scope" | "other" | "hand";
  /** The scope's id, for a link to it (kind "scope" only). */
  scopeId?: string;
  title: string;
  hosts: T[];
  /** How many of its records failed their last test. */
  errors: number;
}

export const OTHER_SCOPES = "other";
export const WRITTEN_BY_HAND = "hand";

/**
 * groupByScope sorts records into one section per scope they were imported
 * for, titled with the scope's name, sections by name; then **Other scopes**
 * for an id the scopes list does not carry (a scope the caller cannot read, or
 * one gone under the record); then **Written by hand**. Records keep the order
 * they arrive in, so the table's sort orders each section. An empty section is
 * never returned.
 */
export function groupByScope<T extends OrganizedHost>(hosts: T[], scopeNames: Map<string, string>): ScopeGroup<T>[] {
  const scoped = new Map<string, ScopeGroup<T>>();
  const other: ScopeGroup<T> = { key: OTHER_SCOPES, kind: "other", title: "Other scopes", hosts: [], errors: 0 };
  const hand: ScopeGroup<T> = { key: WRITTEN_BY_HAND, kind: "hand", title: "Written by hand", hosts: [], errors: 0 };
  for (const h of hosts) {
    let g: ScopeGroup<T>;
    if (!h.scopeId) g = hand;
    else {
      const name = scopeNames.get(h.scopeId);
      if (name === undefined) g = other;
      else {
        let s = scoped.get(h.scopeId);
        if (!s) {
          s = { key: h.scopeId, kind: "scope", scopeId: h.scopeId, title: name, hosts: [], errors: 0 };
          scoped.set(h.scopeId, s);
        }
        g = s;
      }
    }
    g.hosts.push(h);
    if (statusBucket(h.status) === "errors") g.errors++;
  }
  const byName = [...scoped.values()].sort(
    (a, b) => a.title.localeCompare(b.title, undefined, { sensitivity: "base" }) || a.key.localeCompare(b.key),
  );
  return [...byName, other, hand].filter((g) => g.hosts.length > 0);
}

/** Past this many records shown, the By scope view opens with its sections collapsed (the owner, Q3). */
export const COLLAPSE_SECTIONS_OVER = 25;
