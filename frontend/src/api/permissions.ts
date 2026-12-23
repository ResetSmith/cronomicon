import type { components } from "./schema";

// 2.7.2 (F1, UN-Q1) — the one table of what each permission is called. The
// user menu said "Run jobs" where the role editor said "Trigger jobs", for one
// permission, and the manuals said a third thing ("Configure app"). The API's
// keys, the capability flags and the YAML do not change; only the words.
//
// Typed on RolePermissions, so a permission added to the contract fails the
// build here until it has words.

export type PermissionKey = keyof components["schemas"]["RolePermissions"];

export const PERMISSIONS: Record<PermissionKey, { label: string; hint: string }> = {
  triggerJobs: { label: "Run jobs", hint: "Run jobs and workflows, within the scopes this role is granted." },
  killJobs: { label: "Stop and pause", hint: "Stop, pause and resume runs, within the scopes this role is granted." },
  manageEnvVars: { label: "Manage variables & secrets", hint: "Create, edit and reveal variables and secrets." },
  configureApp: { label: "Configure", hint: "Settings, integrations, scopes, runners and SSH configuration." },
  manageRoles: { label: "Manage access", hint: "This screen: roles and access grants." },
  // AF-2. The hint states BOTH halves of the rule: it is agency-bound, and
  // Global's definitions are a global administrator's. Since 2.4.x reusable
  // schedules and calendars, and since 2.5.0 (SO-2) the recycle bin and a
  // definition's revisions, are compose on their own agency, not admin-only.
  compose: {
    label: "Create jobs & workflows",
    hint:
      "Author jobs, workflows, reusable schedules and calendars within the agencies this role is granted, " +
      "and restore their deleted definitions from the Recycle Bin.",
  },
  // 2.5.9 FO-2, FO-10. The permission that sets a freeze is the one that
  // walks through it.
  manageFreezes: {
    label: "Manage freezes",
    hint:
      "Set, schedule and lift freezes (an agency's freeze calendars; on every agency, the installation freeze and the " +
      "catalogue's), and start one run during a freeze, with a reason, recorded and announced.",
  },
};

// The wire order, which the role editor lists them in.
export const PERMISSION_ORDER: PermissionKey[] = [
  "triggerJobs",
  "killJobs",
  "manageEnvVars",
  "configureApp",
  "manageRoles",
  "compose",
  "manageFreezes",
];

/** permissionLabel is a permission's words; a key this table does not know is shown as it came. */
export function permissionLabel(key: string): string {
  return (PERMISSIONS as Record<string, { label: string }>)[key]?.label ?? key;
}
