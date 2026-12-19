package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Every write route, and the gate that guards it (GC-18, v2.2.2).
//
// The cross-agency holes closed in v2.2.2 had one cause: a route was registered
// behind "holds this permission somewhere" and nobody recorded whether that was
// enough for what the route changes. This table records it for every route that
// is not a GET. TestEveryWriteRouteIsClassified fails when a route is
// registered that the table does not name — so a new route cannot ship until
// someone has decided, in writing, who may call it — and the two probe tests
// then hold the table to its word.
//
// The classes are the only vocabulary. There is deliberately no catch-all:
// clsAnywhere is "the permission held anywhere is enough", and every use of it
// must say why that is acceptable and what replaces it.
type gateClass string

const (
	// clsGlobal — a global administrator: an unrestricted grant that itself
	// carries the permission (requireGlobal, requireFleetWide, or the same
	// predicate in the handler).
	clsGlobal gateClass = "global"
	// clsComposeAdmin — compose AND configureApp on one unrestricted grant
	// (requireComposeAdmin, removed in 2.5.0 C3): the shared authoring surfaces
	// with no owner. None is left: each has an owner since §0a and SO-2.
	clsComposeAdmin gateClass = "composeAdmin"
	// clsObject — a permission checked against the object's own agency or
	// scope. The note names the check.
	clsObject gateClass = "object"
	// clsVerb — a run verb (triggerJobs / killJobs) checked in the handler
	// against every scope the run touches.
	clsVerb gateClass = "verb"
	// clsCompose — the compose permission checked against the definition's
	// scope(s), on both sides of an edit.
	clsCompose gateClass = "compose"
	// clsVisible — any signed-in user, but only on a row that user can read.
	clsVisible gateClass = "visible"
	// clsOpen — any signed-in user, by design. The note says why.
	clsOpen gateClass = "open"
	// clsSelf — acts only on the caller's own session.
	clsSelf gateClass = "self"
	// clsAgent / clsToken / clsWebhook — not a session at all: a runner's
	// bearer token, a service-account token, a shared webhook secret.
	clsAgent   gateClass = "agent"
	clsToken   gateClass = "token"
	clsWebhook gateClass = "webhook"
	// clsAnywhere — the permission held on ANY agency. A known gap, never a
	// default: the note must say what closes it.
	clsAnywhere gateClass = "anywhere"
)

type routeGate struct {
	class gateClass
	note  string
}

var writeRouteGates = map[string]routeGate{
	"POST /api/v1/access-grants":                                          {clsObject, "requireGrantWritable — own agency, never all-scopes, no amplification (AF-3)"},
	"PUT /api/v1/access-grants/{grantId}":                                 {clsObject, "requireGrantWritable on the existing row and the incoming one"},
	"DELETE /api/v1/access-grants/{grantId}":                              {clsObject, "requireGrantWritable on the existing row"},
	"POST /api/v1/roles":                                                  {clsGlobal, "requireRoleTemplateAdmin — role templates are shared by every agency"},
	"PUT /api/v1/roles/{roleName}":                                        {clsGlobal, "requireRoleTemplateAdmin"},
	"DELETE /api/v1/roles/{roleName}":                                     {clsGlobal, "requireRoleTemplateAdmin"},
	"POST /api/v1/agencies":                                               {clsGlobal, "the agency catalog is the installation's"},
	"PUT /api/v1/agencies/{agencyId}":                                     {clsGlobal, "the agency catalog is the installation's"},
	"DELETE /api/v1/agencies/{agencyId}":                                  {clsGlobal, "the agency catalog is the installation's"},
	"POST /api/v1/scopes/{scopeId}/clone":                                 {clsObject, "requireBothSides: configureApp on the scope's agency and on the agency the clone is for; not the rule for a move"},
	"PUT /api/v1/scopes/{scopeId}/agency":                                 {clsObject, "requireMove: a scope is moved to another agency by a global administrator only (2.4.0; LR-7's two sides until then); naming where it is already takes configureApp on that agency"},
	"PUT /api/v1/agencies/{agencyId}/vault-prefixes":                      {clsObject, "a global administrator (LR-80), or configureApp on an agency with a Vault of its own (2.5.1 SG-26)"},
	"PUT /api/v1/agencies/{agencyId}/vault":                               {clsObject, "configureApp on the agency (requireRepoAgency, 2.5.1 SG3)"},
	"POST /api/v1/agencies/{agencyId}/ssh-ca/builtin":                     {clsObject, "configureApp on the agency (requireRepoAgency, 2.5.8 SC3); SC-18's switch for a first issuer"},
	"POST /api/v1/agencies/{agencyId}/ssh-ca/store/test":                  {clsObject, "configureApp on the agency (requireRepoAgency, 2.5.8 SC3); signs throwaway certificates, records nothing"},
	"PUT /api/v1/agencies/{agencyId}/ssh-ca/store":                        {clsObject, "configureApp on the agency (requireRepoAgency, 2.5.8 SC3); SC-18's switch for a first issuer"},
	"PUT /api/v1/agencies/{agencyId}/ssh-ca/max-validity":                 {clsObject, "configureApp on the agency (requireRepoAgency, 2.5.8 SC3)"},
	"POST /api/v1/agencies/{agencyId}/ssh-ca/switch":                      {clsObject, "configureApp on the agency (requireRepoAgency, 2.5.8 SC5, SC-16)"},
	"DELETE /api/v1/agencies/{agencyId}/ssh-ca/next":                      {clsObject, "configureApp on the agency (requireRepoAgency, 2.5.8 SC5, SC-16)"},
	"POST /api/v1/agencies/{agencyId}/ssh-ca/cas/{caId}/return":           {clsObject, "configureApp on the agency (requireRepoAgency, 2.5.8 SC5, SC-3)"},
	"POST /api/v1/agencies/{agencyId}/ssh-ca/cas/{caId}/emergency-retire": {clsObject, "configureApp on the agency (requireRepoAgency, 2.5.8 SC5, SC-3); asks for a confirmation"},
	"DELETE /api/v1/agencies/{agencyId}/vault":                            {clsObject, "configureApp on the agency (requireRepoAgency, 2.5.1 SG3)"},
	"POST /api/v1/agencies/{agencyId}/vault/test":                         {clsObject, "configureApp on the agency (requireRepoAgency, 2.5.1 SG3)"},
	"POST /api/v1/agencies/{agencyId}/vault/preview":                      {clsObject, "configureApp on the agency (requireRepoAgency, 2.5.1 SG3)"},
	"POST /api/v1/agencies/{agencyId}/vault/validate-ref":                 {clsObject, "manageEnvVars or configureApp on the agency (2.5.5 SM-10); writes nothing, a POST for its body"},
	"POST /api/v1/settings/vault/test":                                    {clsGlobal, "the installation's Vault (2.5.1 SG3)"},
	"PUT /api/v1/agencies/{agencyId}/groups":                              {clsGlobal, "which directory groups an agency's delegates may grant to (GA-1)"},
	"POST /api/v1/agencies/{agencyId}/admin-group":                        {clsGlobal, "lists a group on an agency and grants it admin there (2.5.6 ON-1)"},
	"PUT /api/v1/agencies/{agencyId}/concurrency":                         {clsGlobal, "an agency's own concurrency cap (QT-1)"},
	"PUT /api/v1/agencies/{agencyId}/contact":                             {clsObject, "configureApp on the agency, or a global administrator (2.5.2 OP-28)"},
	"PUT /api/v1/agencies/{agencyId}/runner-storage":                      {clsObject, "configureApp on the agency, or a global administrator (2.5.7 RK-10)"},
	"PUT /api/v1/agencies/{agencyId}/members":                             {clsObject, "per member: requireMove on both sides for an add, the permission on this agency for a removal; a SCOPE is added by a global administrator only (2.4.0); a runner by its OWNER either way (requireRunnerOwner)"},
	"PUT /api/v1/runner-agencies":                                         {clsObject, "per runner: requireRunnerOwner, and each agency named; the writer's invariant decides what may be written (MA-11)"},
	"PUT /api/v1/":                                                        {clsObject, "the four {kind}-agencies setters: requireMove, the kind's permission on the row's agency and on the one named (one agency per row, LR-7/LR-54); a scope named into another agency by a global administrator only (2.4.0)"},
	"POST /api/v1/auth/logout":                                            {clsSelf, "ends the caller's own session"},
	"PUT /api/v1/me/preferences":                                          {clsSelf, "the caller's own default agency, one they may read (2.4.4)"},
	"POST /api/v1/auth/sessions/revoke":                                   {clsGlobal, "signs out every agency's users (LR-79); requireGlobal(manageRoles)"},
	"PUT /api/v1/job-reference-bindings/{jobId}":                          {clsObject, "manageEnvVars on the job's scope, from ONE grant (unbound: every scope)"},
	"PUT /api/v1/script-reference-bindings/{name...}":                     {clsGlobal, "a script is shared across scopes: an unrestricted manageEnvVars grant"},
	"POST /api/v1/references/validate":                                    {clsOpen, "validates reference names for the caller; writes nothing"},
	"POST /api/v1/calendars":                                              {clsObject, "the kind's permission on the calendar's owner: compose for an ordinary calendar, manageFreezes for a freeze (ownerAgency; §0a; 2.5.9 FO-11)"},
	"PUT /api/v1/settings/freeze":                                         {clsGlobal, "the installation-wide freeze is an installation setting (§0a, open point 2): manageFreezes on every agency since 2.5.9 (FO-11)"},
	"PUT /api/v1/settings/alert-link-address":                             {clsGlobal, "the address alerts link to, an installation setting (2.5.2 OP2.1)"},
	"POST /api/v1/settings/alert-link-address/detect":                     {clsGlobal, "records the address alerts link to (2.5.2 OP2.1)"},
	"PUT /api/v1/settings/backup":                                         {clsGlobal, "the backup keys are the installation's (2.5.1 SG1)"},
	"PUT /api/v1/calendars/{name}":                                        {clsObject, "the kind's permission before and after on the calendar's owner (§0a; 2.5.9 FO-11)"},
	"DELETE /api/v1/calendars/{name}":                                     {clsObject, "the kind's permission on the calendar's owner (§0a; 2.5.9 FO-11)"},
	"PUT /api/v1/calendars/{name}/days":                                   {clsObject, "the kind's permission on the calendar's owner (§0a; 2.5.9 FO-11)"},
	"POST /api/v1/calendars/from-central":                                 {clsObject, "the catalogue calendar's kind's permission on each agency the copy is made in: the request's, or agencyIds for a global administrator (2.5.3 CA-26; 2.5.9 FO-11)"},
	"POST /api/v1/calendars/{name}/update":                                {clsObject, "the kind's permission before and after on the copy's owner (2.5.3 CA-28; 2.5.9 FO-11)"},
	"PUT /api/v1/calendars/{name}/update-mode":                            {clsObject, "the kind's permission on the copy's owner, and the update's when auto applies it (2.5.3 CA-28; 2.5.9 FO-11)"},
	"POST /api/v1/calendars/{name}/detach":                                {clsObject, "the kind's permission on the copy's owner (2.5.3 CA-27; 2.5.9 FO-11)"},
	"POST /api/v1/calendars/catalogue/{uid}/push":                         {clsGlobal, "a global administrator of every kind the push writes updates agencies' copies, acting in each (2.5.3 CA-28; 2.5.9 FO-11)"},
	"POST /api/v1/jobs/{jobId}/run":                                       {clsVerb, "requireCan(triggerJobs) on the effective scope; unbound is unrestricted-only; a targetHost override must be in the scope"},
	"POST /api/v1/jobs/{jobId}/pause":                                     {clsVerb, "the job's agency and scope (404, C11), then requirePauseAuthority: the job's scope, or unbound for a job with none"},
	"POST /api/v1/jobs/{jobId}/resume":                                    {clsVerb, "the job's agency and scope (404, C11), then requirePauseAuthority: the job's scope, or unbound for a job with none"},
	"POST /api/v1/jobs/{jobId}/kill":                                      {clsVerb, "the job's agency or the run's own scope (404, C11), then requireCan(killJobs) on the run's scope"},
	"PUT /api/v1/job-tags/{jobId}":                                        {clsVisible, "any signed-in user, on a job they can read: its agency (CF-1, C11) and scope (GC-12)"},
	"PUT /api/v1/job-annotation/{jobId}":                                  {clsVisible, "any signed-in user, on a job they can read: its agency (CF-1, C11) and scope (GC-12)"},
	"PATCH /api/v1/workflows/{workflowId}":                                {clsVerb, "workflowReadable (404, C11), then workflowScopesPermit over every job, sub-workflows included"},
	"POST /api/v1/workflows/{workflowId}/trigger":                         {clsVerb, "workflowReadable (404, C11), then workflowScopesPermit over every job, sub-workflows included"},
	"PUT /api/v1/workflow-tags/{workflowId}":                              {clsVisible, "any signed-in user, on a workflow they can read: its agency (CF-1, C11) and its jobs' scopes (GC-12)"},
	"PUT /api/v1/workflow-annotation/{workflowId}":                        {clsVisible, "any signed-in user, on a workflow they can read: its agency (CF-1, C11) and its jobs' scopes (GC-12)"},
	"POST /api/v1/workflows/runs/{traceId}/cancel":                        {clsVerb, "the run's agency (404, C11), then killJobs on every scope the run tree touches (GC-10)"},
	"POST /api/v1/runs/{traceId}/notes":                                   {clsVisible, "any signed-in user who can read the run, by its own read check (2.5.2 OP-13)"},
	"POST /api/v1/workflow-runs/{traceId}/notes":                          {clsVisible, "any signed-in user who can read the workflow run, by its own read check (2.5.2 OP-13)"},
	"POST /api/v1/webhooks/gitlab":                                        {clsWebhook, "X-Gitlab-Token shared secret; triggers a sync, takes no input"},
	"POST /api/v1/webhooks/gitlab/{repoId}":                               {clsWebhook, "the named repository's X-Gitlab-Token secret; triggers that repository's sync, takes no input (GR-20)"},
	"POST /api/v1/webhooks/github/{repoId}":                               {clsWebhook, "the named repository's X-Hub-Signature-256 over the raw body; triggers that repository's sync, reads no input (2.6.1 HO-12)"},
	"POST /api/v1/git/sync":                                               {clsObject, "configurableRepo — configureApp on the agency of the repository ?repo= names; Global's without it, a global administrator's (GR-9)"},
	"POST /api/v1/scopes/resync":                                          {clsObject, "configurableRepo, as POST /git/sync (question 53)"},
	"PUT /api/v1/agencies/{agencyId}/git-repo":                            {clsObject, "requireRepoAgency — configureApp on the repository's agency; Global's is a global administrator's (GR-9)"},
	"DELETE /api/v1/agencies/{agencyId}/git-repo":                         {clsObject, "requireRepoAgency, then refused 422 for an agency's (changed, never disconnected: IN-2); the built-in agency's leftover connection is a global administrator's repair (requireRepair, 2.5.3 CA-6)"},
	"POST /api/v1/agencies/{agencyId}/git-repo/test":                      {clsObject, "requireRepoAgency; stores nothing, and the URL is held to GR-10 before anything is reached"},
	"POST /api/v1/agencies/{agencyId}/git-repo/webhook-secret/rotate":     {clsObject, "requireRepoAgency (GR-9, GR-20)"},
	"POST /api/v1/jobs":                                                   {clsCompose, "requireComposeScope on the job's scope"},
	"PUT /api/v1/jobs/{jobId}":                                            {clsCompose, "requireComposeScope on the existing scope and the new one"},
	"DELETE /api/v1/jobs/{jobId}":                                         {clsCompose, "requireComposeScope on the job's scope"},
	"POST /api/v1/jobs/{jobId}/rename":                                    {clsCompose, "requireComposeJobLeaving on the job as it is (an edit's gate)"},
	"POST /api/v1/workflows/{workflowId}/rename":                          {clsCompose, "requireComposeStepScopes and requireJoblessWorkflowOwner on the stored graph (an edit's gate)"},
	"PUT /api/v1/moves/{kind}/{uid}":                                      {clsCompose, "2.6.1 HO-2: the definition's own delete gate (question 291)"},
	"DELETE /api/v1/moves/{kind}/{uid}":                                   {clsCompose, "2.6.1 HO-2: the definition's own delete gate (question 291)"},
	"DELETE /api/v1/pending-runs/{id}":                                    {clsVerb, "the owner's agency and scope (404, C11), then a run verb on every scope the pending run would touch (GC-11)"},
	"PUT /api/v1/reactions/{ownerKind}/{ownerName}":                       {clsObject, "compose on the owner definition's agency (question 61; its upstream is its own agency's)"},
	"DELETE /api/v1/reactions/{ownerKind}/{ownerName}/{name}":             {clsObject, "compose on the owner definition's agency (question 61)"},
	"POST /api/v1/definitions/{kind}/{name}/revisions/{no}/restore":       {clsObject, "compose on the definition's agency; the name among the caller's (SO-2, 2.5.0 C3)"},
	"POST /api/v1/recycle-bin/{kind}/{name}/restore":                      {clsObject, "compose on the binned definition's agency; the name among the caller's (SO-2, 2.5.0 C3)"},
	"DELETE /api/v1/recycle-bin/{kind}/{name}":                            {clsObject, "compose on the binned definition's agency, purged by its uid (SO-2, 2.5.0 C3)"},
	"PUT /api/v1/runner-tags/{runnerId}":                                  {clsObject, "requireRunnerAgency"},
	"POST /api/v1/runners/register":                                       {clsAgent, "a single-use registration token"},
	"POST /api/v1/runners/registration-tokens":                            {clsObject, "configureApp on the agency the token enrols an agent for (LR-61); Global's is a global administrator's"},
	"DELETE /api/v1/runners/registration-tokens/{id}":                     {clsObject, "requireRegistrationTokenAgency — the token's agency (LR-36)"},
	"PUT /api/v1/local-runner":                                            {clsGlobal, "the local runner makes this server hold SSH keys and run jobs: install-wide (LR-43)"},
	"POST /api/v1/runners/{id}/owner":                                     {clsObject, "requireRunnerAgency, and the agency it is handed to (MA-12)"},
	"POST /api/v1/runners/{id}/drain":                                     {clsObject, "requireRunnerAgency"},
	"POST /api/v1/runners/{id}/resync":                                    {clsObject, "requireRunnerAgency"},
	"PATCH /api/v1/runners/{id}/settings":                                 {clsObject, "requireRunnerAgency"},
	"PUT /api/v1/runners/{id}/secret-injection":                           {clsObject, "requireRunnerAgency"},
	"PUT /api/v1/runners/{id}/cert-grants":                                {clsObject, "requireRunnerAgency (2.5.8 SC-9); each scope the runner's owner's, checked by the writer"},
	"PUT /api/v1/runners/{id}/cert-source-addresses":                      {clsObject, "requireRunnerAgency (2.5.8 SC-25)"},
	"POST /api/v1/runners/{id}/keyscan":                                   {clsObject, "requireRunnerOwnerOrHostKeyGuest — the owner, or LR-63 for a scope of the caller's own agency"},
	"POST /api/v1/runners/host-keys/{keyId}/resolve":                      {clsObject, "requireHostKeyRunnerAgency"},
	"POST /api/v1/runners/{id}/host-keys/resolve-batch":                   {clsObject, "requireRunnerOwnerOrHostKeyGuest — the owner, or LR-63 for keys scanned for the caller's own scopes"},
	"POST /api/v1/runners/{id}/host-keys/provide":                         {clsObject, "requireRunnerAgency"},
	"POST /api/v1/runners/{id}/host-keys/{ledgerId}/remove":               {clsObject, "requireRunnerAgency"},
	"POST /api/v1/runners/{id}/host-keys/{ledgerId}/resend":               {clsObject, "requireRunnerAgency"},
	"POST /api/v1/runners/{id}/known-hosts/refresh":                       {clsObject, "requireRunnerAgency"},
	"POST /api/v1/runners/{id}/host-keys/carry":                           {clsObject, "requireRunnerAgency"},
	"POST /api/v1/runners/{id}/file-sightings":                            {clsAgent, "the runner's own bearer token"},
	"POST /api/v1/runners/{id}/hostkeys":                                  {clsAgent, "the runner's own bearer token"},
	"POST /api/v1/runners/{id}/known-hosts":                               {clsAgent, "the runner's own bearer token"},
	"POST /api/v1/runners/{id}/connection-tests":                          {clsObject, "requireRunnerAgency, agents only (2.5.7 RK-8)"},
	"POST /api/v1/runners/{id}/connection-tests/{testId}/result":          {clsAgent, "the runner's own bearer token (2.5.7 RK-8)"},
	"POST /api/v1/runners/{id}/connection-tests/{testId}/ssh-certificate": {clsAgent, "the runner's own bearer token; its test and its grants (2.5.8 SC-14)"},
	"POST /api/v1/runners/{id}/redeclare":                                 {clsAgent, "the runner's own bearer token"},
	"POST /api/v1/runners/{id}/placement":                                 {clsObject, "requireRunnerOwner — a restore reaches only the owner agency's scope bindings (MA-32)"},
	"POST /api/v1/runners/{id}/placement/dismiss":                         {clsObject, "the same gate as accepting the placement"},
	"DELETE /api/v1/runners/{id}":                                         {clsObject, "requireRunnerAgency"},
	"POST /api/v1/runners/{id}/test":                                      {clsObject, "requireRunnerAgency"},
	"POST /api/v1/runs/{traceId}/log":                                     {clsAgent, "the runner's own bearer token"},
	"POST /api/v1/runs/{traceId}/ssh-certificate":                         {clsAgent, "the runner's own bearer token; its run and its grants (2.5.8 SC-10)"},
	"POST /api/v1/schedule-defs":                                          {clsObject, "compose on the schedule's owner (ownerAgency; §0a, question 32)"},
	"PUT /api/v1/schedule-defs/{name}":                                    {clsObject, "compose on the schedule's owner (§0a, question 32)"},
	"DELETE /api/v1/schedule-defs/{name}":                                 {clsObject, "compose on the schedule's owner (§0a, question 32)"},
	"PUT /api/v1/schedule-tags/{name}":                                    {clsOpen, "any signed-in user, on a schedule of an agency they read (scheduleRef, CF-1)"},
	"PUT /api/v1/scopes/{scopeId}/runners":                                {clsObject, "requireScopeAgency; each runner added must serve the scope's agency, and no authority over the runner is asked (LR-62)"},
	"POST /api/v1/scopes/{scopeId}/runners/preview":                       {clsObject, "requireScopeAgency"},
	"POST /api/v1/scope-runners/replace":                                  {clsObject, "the replacement runner, and every scope the old one is bound to (GC-6)"},
	"POST /api/v1/notices/dismiss":                                        {clsObject, "configureApp on each notice's agency (a global administrator for Global's); a retired pin by its scope"},
	"POST /api/v1/scope-binding-notices/dismiss":                          {clsObject, "configureApp on each notice's scope; a notice with no scope is a global administrator's"},
	"PUT /api/v1/script-tags/{name...}":                                   {clsOpen, "any signed-in user, on a script of an agency they read (CF-1, C11); Global's repository's scripts only"},
	"POST /api/v1/service-accounts":                                       {clsObject, "requireGrantWritable — minting is granting (GC-5)"},
	"DELETE /api/v1/service-accounts/{id}":                                {clsObject, "requireGrantWritable on the existing row (GC-5)"},
	"POST /api/v1/trigger/jobs/{name}":                                    {clsToken, "a service-account token; delegates to runJob's own gates"},
	"POST /api/v1/trigger/workflows/{name}":                               {clsToken, "a service-account token; delegates to triggerWorkflow's own gates"},
	"POST /api/v1/trigger/jobs/by-uid/{uid}":                              {clsToken, "a service-account token; the by-name route's gates, found by identity"},
	"POST /api/v1/trigger/workflows/by-uid/{uid}":                         {clsToken, "a service-account token; the by-name route's gates, found by identity"},
	"POST /api/v1/env-vars":                                               {clsObject, "ScopeWritable and requireCreationAgencies"},
	"PUT /api/v1/env-vars/{envVarId}":                                     {clsObject, "ScopeWritable and requireEntityAgency"},
	"DELETE /api/v1/env-vars/{envVarId}":                                  {clsObject, "ScopeWritable and requireEntityAgency"},
	"PUT /api/v1/env-var-tags/{envVarId}":                                 {clsObject, "requireEntityAgency"},
	"POST /api/v1/env-secrets":                                            {clsObject, "ScopeWritable and requireCreationAgencies; a Vault path must lie inside the owner agency's prefixes, and is a global administrator's for a Global row (LR-80)"},
	"PUT /api/v1/env-secrets/{secretId}":                                  {clsObject, "requireRowOwner (2.5.1 SG-42: the OWNER's, 404 to whoever cannot read the row) and ScopeWritable; requireVaultPath for the path the row will name (LR-80)"},
	"DELETE /api/v1/env-secrets/{secretId}":                               {clsObject, "ScopeWritable and requireRowOwner (2.5.1 SG-42)"},
	"POST /api/v1/env-secrets/{secretId}/reveal":                          {clsObject, "requireRowOwner (2.5.1 SG-42)"},
	"POST /api/v1/env-secrets/{secretId}/lock-reveal":                     {clsObject, "requireRowOwner: manageEnvVars on the secret's OWNER (2.5.1 SG-19, SG-42)"},
	"PUT /api/v1/env-secret-tags/{secretId}":                              {clsObject, "requireRowOwner (2.5.1 SG-42)"},
	"POST /api/v1/scopes":                                                 {clsObject, "requireCreationAgencies — born in the creator's agency (GC-6)"},
	"PUT /api/v1/scopes/{scopeId}/inventory":                              {clsObject, "requireScopeAgency"},
	"POST /api/v1/scopes/{scopeId}/inventory/import-hosts":                {clsObject, "requireScopeAgency"},
	"PATCH /api/v1/scopes/{scopeId}":                                      {clsObject, "requireScopeAgency"},
	"POST /api/v1/scopes/{scopeId}/rename":                                {clsObject, "requireScopeAgency (2.7.1 SR: a scope edit's gate)"},
	"DELETE /api/v1/scopes/{scopeId}":                                     {clsObject, "requireScopeAgency"},
	"PUT /api/v1/scope-tags/{scopeId}":                                    {clsObject, "requireScopeAgency"},
	"PUT /api/v1/scopes/{scopeId}/ssh-auth":                               {clsObject, "requireScopeAgency (2.5.8 SC-8)"},
	"PUT /api/v1/scopes/{scopeId}/break-glass":                            {clsObject, "configureApp on the scope's agency (requireScopeAgency, 2.5.8 SC5, SC-21)"},
	"POST /api/v1/scopes/{scopeId}/setup-runs":                            {clsObject, "configureApp on the scope's agency (requireScopeAgency, 2.5.8 SC5, SC-19); a key or a secret named needs manageEnvVars on its agency"},
	"POST /api/v1/scopes/{scopeId}/setup-runs/{traceId}/stop":             {clsObject, "configureApp on the scope's agency (requireScopeAgency, 2.5.9 FOa), as starting one; the run must be that scope's setup run"},
	"POST /api/v1/alert-targets":                                          {clsObject, "AL-3: requireRecordOwnerChoice — the agency administered, Global for a global admin"},
	"PUT /api/v1/alert-targets/{targetId}":                                {clsObject, "AL-3: configureApp on the target's agency (alertTargetFor)"},
	"DELETE /api/v1/alert-targets/{targetId}":                             {clsObject, "AL-3: configureApp on the target's agency (alertTargetFor)"},
	"POST /api/v1/alerts":                                                 {clsObject, "AL-3: requireRecordOwnerChoice — the agency administered, Global for a global admin"},
	"PUT /api/v1/alerts/{alertId}":                                        {clsObject, "AL-3: configureApp on the rule's agency (alertRuleFor)"},
	"DELETE /api/v1/alerts/{alertId}":                                     {clsObject, "AL-3: configureApp on the rule's agency (alertRuleFor)"},
	"POST /api/v1/ssh/hosts":                                              {clsObject, "requireRecordOwnerChoice: born in an agency its author administers, Global for a global administrator (LR-69); its key must be that owner's or Global's"},
	"PUT /api/v1/ssh/hosts/{hostId}":                                      {clsObject, "requireHostOwner (the scope's agency for an imported record, the owner for a hand-written one); a new owner or key is checked in the handler"},
	"DELETE /api/v1/ssh/hosts/{hostId}":                                   {clsObject, "requireHostOwner"},
	"POST /api/v1/ssh/hosts/{hostId}/test":                                {clsObject, "requireHostOwner"},
	"POST /api/v1/ssh/credentials":                                        {clsObject, "requireCreationAgencies; requireVaultPath for a Vault-backed key (LR-80)"},
	"PUT /api/v1/ssh/credentials/{credentialId}":                          {clsObject, "requireRowOwner (2.5.1 SG-42); requireVaultPath for a Vault-backed key (LR-80)"},
	"POST /api/v1/ssh/credentials/{credentialId}/rename":                  {clsObject, "requireRowOwner (2.7.1 SR: a key edit's gate)"},
	"DELETE /api/v1/ssh/credentials/{credentialId}":                       {clsObject, "requireRowOwner (2.5.1 SG-42)"},
	"PUT /api/v1/ssh/credentials/{credentialId}/runners":                  {clsObject, "requireRowOwner, then configureApp on every agency the key is shared with (2.5.7 RK-4)"},
	"POST /api/v1/ssh/credentials/{credentialId}/revoke":                  {clsObject, "the assignment's gate (2.5.7 RK-14); stopping a run asks killJobs on it"},
	"PUT /api/v1/ssh-credential-tags/{credentialId}":                      {clsObject, "requireRowOwner (2.5.1 SG-42)"},
	"PUT /api/v1/settings/general":                                        {clsGlobal, "install-wide setting"},
	"PUT /api/v1/settings/runner-storage":                                 {clsGlobal, "the installation's override of the agencies' storage switch (2.5.7 RK-10)"},
	"PUT /api/v1/settings/notifications":                                  {clsGlobal, "install-wide setting"},
	"POST /api/v1/settings/notifications/test":                            {clsGlobal, "sends over the installation's transports"},
	"PUT /api/v1/settings/audit-compliance":                               {clsGlobal, "install-wide setting"},
	"PUT /api/v1/settings/vault":                                          {clsGlobal, "install-wide setting"},
	"PUT /api/v1/settings/log-storage":                                    {clsGlobal, "install-wide setting"},
	"POST /api/v1/settings/log-storage/sync":                              {clsGlobal, "install-wide setting"},
	"PUT /api/v1/settings/observability":                                  {clsGlobal, "install-wide setting"},
	"POST /api/v1/workflows":                                              {clsCompose, "requireComposeStepScopes over every job, sub-workflows included (GC-10)"},
	"POST /api/v1/workflows/validate":                                     {clsCompose, "validates a graph for the caller; writes nothing"},
	"PUT /api/v1/workflows/{workflowId}":                                  {clsCompose, "requireComposeStepScopes on the existing graph and the new one"},
	"DELETE /api/v1/workflows/{workflowId}":                               {clsCompose, "requireComposeStepScopes on the existing graph"},
}

var writeRouteRe = regexp.MustCompile(`"((?:POST|PUT|PATCH|DELETE) /[^"]*)"`)

// registeredWriteRoutes reads the route patterns out of this package's source.
// http.ServeMux does not expose what was registered, and a source scan also
// catches a route mounted behind a condition the test server does not meet.
func registeredWriteRoutes(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range writeRouteRe.FindAllStringSubmatch(string(src), -1) {
			out[m[1]] = f
		}
	}
	if len(out) < 100 {
		t.Fatalf("found only %d write routes — the scan is broken, not the router", len(out))
	}
	return out
}

func TestEveryWriteRouteIsClassified(t *testing.T) {
	registered := registeredWriteRoutes(t)
	var missing, stale []string
	for route, file := range registered {
		if _, ok := writeRouteGates[route]; !ok {
			missing = append(missing, route+"  ("+file+")")
		}
	}
	for route, g := range writeRouteGates {
		if _, ok := registered[route]; !ok {
			stale = append(stale, route)
		}
		if strings.TrimSpace(g.note) == "" {
			t.Errorf("%s has no note — say what the gate checks", route)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	for _, r := range missing {
		t.Errorf("write route is not classified in writeRouteGates: %s\n"+
			"\tdecide who may call it (see the gateClass constants) and add it — do not reach for clsAnywhere", r)
	}
	for _, r := range stale {
		t.Errorf("writeRouteGates names a route that is no longer registered: %s", r)
	}
}

var pathParamRe = regexp.MustCompile(`\{[^}]+\}`)

func probe(route string) (method, path string) {
	method, path, _ = strings.Cut(route, " ")
	return method, pathParamRe.ReplaceAllString(path, "x")
}

// An administrator of ONE agency is refused by every route the table calls
// global or composeAdmin — and so is gMixed, who additionally reaches every
// scope as a viewer. This is the test that fails if a requireGlobal is ever
// weakened back to requirePerm.
func TestInstallWideRoutesRefuseAnAdminOfOneAgency(t *testing.T) {
	h, _ := gateServer(t)
	for route, g := range writeRouteGates {
		if g.class != clsGlobal && g.class != clsComposeAdmin {
			continue
		}
		method, path := probe(route)
		for _, who := range []string{gFinAdmin, gMixed} {
			if rec := gateReq(t, h, method, path, who, `{}`); rec.Code != http.StatusForbidden {
				t.Errorf("%s as %s = %d, want 403 — the table says %s (%s)", route, who, rec.Code, g.class, strings.TrimSpace(rec.Body.String()))
			}
		}
	}
}

// A viewer of EVERY scope holds no verb, so no gated write may succeed for
// them however far they can read. This is the permission-blind mistake in its
// general form: reach is not authority.
func TestAViewerOfEveryScopeCanChangeNothing(t *testing.T) {
	h, _ := gateServer(t)
	for route, g := range writeRouteGates {
		switch g.class {
		case clsGlobal, clsComposeAdmin, clsObject, clsVerb, clsCompose, clsAnywhere:
		default:
			continue // not a permission gate: self, open, visible, or not a session
		}
		if route == "PUT /api/v1/" {
			continue // the dynamic {kind}-agencies prefix; its four routes share one handler
		}
		method, path := probe(route)
		rec := gateReq(t, h, method, path, gAllViewer, `{}`)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Errorf("%s as a viewer of every scope = %d, want 403 or 404 (%s)", route, rec.Code, strings.TrimSpace(rec.Body.String()))
		}
	}
}
