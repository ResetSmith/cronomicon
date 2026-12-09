import { api, csrfHeader, errMsg } from "./client";

/**
 * setAgencyAdminGroup makes an AD group an existing agency's administrators
 * (2.5.6 ON-1): the server lists the group on the agency and grants it the
 * admin role there, in one write. Until 2.5.6 the first-agency card made the
 * grant alone through POST /access-grants, which listed nothing, so the grant
 * raised grant_group_unlisted at once. A new agency is given its group on the
 * create itself (POST /agencies, adminGroup). The refusal's message, or null.
 */
export async function setAgencyAdminGroup(agencyId: string, adminGroup: string): Promise<string | null> {
  const { error } = await api.POST("/agencies/{agencyId}/admin-group", {
    params: { path: { agencyId }, header: csrfHeader },
    body: { adminGroup: adminGroup.trim() },
  });
  return error ? errMsg(error) : null;
}
