package api

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyctx"
	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/repoid"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// A workflow built in the app is at home in its agency (2.5.0 C11, defect 79):
// the engine looks its name-only steps up there, a Git name in that agency's
// repository, an in-app name among its jobs (workflow.Engine.Home,
// AgencyHome). The composer asked about every agency's job of the name: a FIN
// workflow whose step names `dup`, which TAX also holds, was refused its save,
// its delete and its re-pin with a 403 naming TAX's scope, while the engine
// would run FIN's (found by the re-review of C11).
//
// The compose routes say whose the workflow is on the request's context, and
// the step lookups below read it: the stored owner on an edit or a delete, and
// on a create or a dry run the agency the request works in (else the agency it
// names). With none, the lookup is across agencies for a global administrator,
// as it was, and among the agencies the caller composes on for anyone else
// (composeReachOf; 2.6.0, question 283).

type composeAgencyKey struct{}

// withComposeAgency is r with the agency the composed workflow is at home in.
func withComposeAgency(r *http.Request, agency string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), composeAgencyKey{}, strings.TrimSpace(agency)))
}

// composeAgencyOf is the agency withComposeAgency set, or "".
func composeAgencyOf(ctx context.Context) string {
	a, _ := ctx.Value(composeAgencyKey{}).(string)
	return a
}

type storedGraphKey struct{}

// asStoredGraph is r for the questions asked of a workflow's STORED graph (an
// edit's, of the graph it replaces; a delete's): its name-only steps are read
// in the workflow's own agency and nowhere else (stepJobRow).
func asStoredGraph(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), storedGraphKey{}, true))
}

// storedGraphOf reports whether asStoredGraph marked the context.
func storedGraphOf(ctx context.Context) bool {
	stored, _ := ctx.Value(storedGraphKey{}).(bool)
	return stored
}

// composeReach is where a name of the graph being SAVED is looked for
// (2.6.0, question 283, the owner's answer (a)): a name-only step is its
// workflow's own agency's job or workflow, or it is unknown. Until then the
// lookup went on to any agency's definition of the name, so that "a step on a
// job of another agency is refused by the scope it is on, not answered
// unknown" (2.5.0 C11): FIN's composer naming a job only TAX holds was
// answered 403 "compose is required on scope tax-hosts", which says that
// another agency holds the name and names its scope, where a name nobody
// holds is answered "unknown job". The engine runs nothing for such a step.
//
// A global administrator keeps the lookup across agencies: a repair names
// another agency's jobs by name, and the save's owner follows from them
// (workflowSaveOwner). A caller with no home (a composer of several agencies
// who sends no agency and names no owner) is read among the agencies they
// hold compose on, and nowhere else. A step that names a definition BY
// IDENTITY is not asked this: it keeps the refusals it had.
type composeReach struct {
	everywhere bool     // a global administrator
	agencies   []string // else: the home, or with none the caller's own
}

// composeReachOf reads the reach of the request behind ctx. No identity on
// the context is nobody's reach: nothing is found by name.
func composeReachOf(ctx context.Context) composeReach {
	id, ok := auth.IdentityFrom(ctx)
	if ok && id.GlobalAdmin(auth.PermCompose) {
		return composeReach{everywhere: true}
	}
	if home := composeAgencyOf(ctx); home != "" {
		return composeReach{agencies: []string{home}}
	}
	if !ok {
		return composeReach{}
	}
	return composeReach{agencies: id.AgenciesFor(auth.PermCompose)}
}

// incomingHome is the engine's home for the walk of a graph being saved: the
// workflow's agency for anyone but a global administrator, whose walk stays
// across agencies ("").
func incomingHome(ctx context.Context) string {
	if composeReachOf(ctx).everywhere {
		return ""
	}
	if home := composeAgencyOf(ctx); home != "" {
		return workflow.AgencyHome(home)
	}
	return ""
}

// graphHome is the agency a graph being saved is at home in: the one the
// request says (composeAgencyOf), else, with none, the ONE agency its job
// steps belong to, which is whose the save makes it (workflowOwner). "" when
// there is neither: no job resolves, or they are several agencies'.
func (s *Server) graphHome(ctx context.Context, steps []workflow.Step) string {
	if home := composeAgencyOf(ctx); home != "" {
		return home
	}
	owner := ""
	for _, ref := range workflow.CollectStepRefs(steps) {
		if ref.Name == "" {
			continue
		}
		_, agency, ok := s.stepJobRow(ctx, ref)
		switch {
		case !ok:
		case owner == "":
			owner = agency
		case owner != agency:
			return ""
		}
	}
	return owner
}

// incomingWalk is the graph and the home for the engine's walk of a graph
// being saved (its sub-workflows' jobs: authorization, and whose the workflow
// becomes). The engine walks with ONE home or across agencies. A caller with
// no home who is not a global administrator has neither, and a walk across
// agencies would let another agency's workflow of a name answer for a step
// by name. Their sub-workflow steps by name are walked as the save will pin
// them (childToPin: the one workflow of the name among those they compose
// in), and one it would not pin is left out, since the save refuses it.
func (s *Server) incomingWalk(ctx context.Context, steps []workflow.Step) ([]workflow.Step, string) {
	if composeReachOf(ctx).everywhere || composeAgencyOf(ctx) != "" {
		return steps, incomingHome(ctx)
	}
	id, _ := auth.IdentityFrom(ctx)
	return s.asPinned(ctx, steps, id, s.graphHome(ctx, steps)), ""
}

// asPinned is the graph with each sub-workflow step by name pinned as
// childToPin would pin it for the caller, or left out.
func (s *Server) asPinned(ctx context.Context, steps []workflow.Step, id auth.Identity, home string) []workflow.Step {
	out := make([]workflow.Step, 0, len(steps))
	for _, st := range steps {
		if name := strings.TrimSpace(st.Workflow); name != "" && strings.TrimSpace(st.WorkflowUID) == "" {
			uid, _, err := s.childToPin(ctx, st.Name, name, "", id, home)
			if err != nil || uid == "" {
				continue
			}
			st.WorkflowUID = uid
		}
		st.Jobs = s.asPinned(ctx, st.Jobs, id, home)
		st.Steps = s.asPinned(ctx, st.Steps, id, home)
		for _, arm := range []**workflow.Branch{&st.Pass, &st.Fail} {
			if *arm != nil {
				b := **arm
				b.Steps = s.asPinned(ctx, b.Steps, id, home)
				*arm = &b
			}
		}
		out = append(out, st)
	}
	return out
}

// agencyPlaceholders is "?, ?, …" and the arguments for an IN over agencies;
// with none it is a list that matches nothing.
func agencyPlaceholders(agencies []string) (string, []any) {
	if len(agencies) == 0 {
		return "NULL", nil
	}
	args := make([]any, len(agencies))
	for i, a := range agencies {
		args[i] = a
	}
	return strings.TrimSuffix(strings.Repeat("?, ", len(agencies)), ", "), args
}

// noAgencyHome is the home of a workflow whose named agency its saver may not
// compose in: no agency has this id (an id never starts with a NUL), so no
// name is found there.
const noAgencyHome = "\x00no agency"

// creationComposeAgency is a new workflow's agency: the one the request works
// in, else the one it names, else the caller's one agency to compose in (as
// workflowSaveOwner decides a new workflow's owner); "" for anyone else (a
// global administrator naming none: across agencies, as before).
//
// An agency the request NAMES (ownerAgency) is the home only for a caller who
// composes in it, or a global administrator. For anyone else it is a home
// that holds nothing (noAgencyHome): the save is refused for the agency
// (workflowSaveOwner), and until the review of DS4 the names of the graph
// were looked for in the named agency first, so FIN's composer who wrote
// "ownerAgency": TAX's and sent no agency header was told which of TAX's
// names exist (a 403 naming tax-hosts, a dry run's "ok", a cycle spelled in
// TAX's workflows' names) where a name nobody holds was "unknown". An agency
// in the header that the caller cannot read is already nobody's
// (agencyctx.From).
func creationComposeAgency(r *http.Request, named string) string {
	if a, ok := agencyctx.From(r); ok {
		return a
	}
	if named = strings.TrimSpace(named); named != "" {
		if id, ok := auth.IdentityFrom(r.Context()); ok && (id.GlobalAdmin(auth.PermCompose) || id.CanAgency(auth.PermCompose, named)) {
			return named
		}
		return noAgencyHome
	}
	if id, ok := auth.IdentityFrom(r.Context()); ok && !id.GlobalAdmin(auth.PermCompose) {
		if mine := id.AgenciesFor(auth.PermCompose); len(mine) == 1 {
			return mine[0]
		}
	}
	return ""
}

// stepJobRow resolves ONE step's job for a workflow at home in
// composeAgencyOf(ctx): its scope and its agency (agencyid.JobSQL; a job whose
// owner cannot be read is Global's). A name-only step is that agency's job of
// the name when it has one, as the engine runs it.
//
// When it has none, the step has no job: the engine runs nothing for it, so
// it is "unknown" to the save (composeReach, question 283) and there is
// nothing of it to hold authority over in a graph that is STORED
// (asStoredGraph: the one an edit replaces, the one a delete removes; 2.6.0,
// the review of DS3a). Until 2.6.0 both went on to any agency's job of the
// name. For the stored graph that was out of an ordinary composer's reach
// while another agency's job of a name a step names was refused (the check
// DS3a corrected); once it is not, FIN's administrator could neither edit nor
// delete FIN's own workflow whose step names, by name, a job TAX made later,
// and the 403 named TAX's scope.
//
// Two callers go on. A global administrator saving a graph: across agencies,
// as before (a repair). A caller with no home: among the agencies they hold
// compose on.
func (s *Server) stepJobRow(ctx context.Context, ref workflow.StepRef) (scope sql.NullString, agency string, ok bool) {
	read := func(where string, args ...any) bool {
		var a sql.NullString
		err := s.db.QueryRowContext(ctx,
			`SELECT j.scope, `+agencyid.JobSQL("j")+` FROM jobs j WHERE `+where+` AND j.deleted_at IS NULL`, args...).Scan(&scope, &a)
		if err != nil {
			return false
		}
		agency = agencyid.Global
		if a.Valid {
			agency = a.String
		}
		return true
	}
	// R2F-2 — a pinned step resolves by identity alone, as the engine does.
	if ref.UID != "" {
		ok = read(`j.uid = ?`, ref.UID)
		return scope, agency, ok
	}
	// In the workflow's agency: its repository's job of the name or its job
	// built in the app, with no order between them (2.6.0 DS-4: a name is one
	// definition per agency across both, DS-3). A jobSource is a statement
	// that must hold (question 276) and narrows the lookup to that source.
	if home := composeAgencyOf(ctx); home != "" {
		where := `j.name = ? AND j.source IN ('git', 'cronomicon')
		          AND ((j.source = 'git' AND COALESCE(j.repo_id, '` + repoid.Global + `') IN (SELECT g.id FROM git_repos g WHERE g.agency_id = ?))
		               OR (j.source = 'cronomicon' AND ` + agencyid.JobOwnerSQL("j") + ` = ?))`
		args := []any{ref.Name, home, home}
		if ref.Source != "" {
			where += ` AND j.source = ?`
			args = append(args, ref.Source)
		}
		if read(where, args...) {
			return scope, agency, true
		}
		if storedGraphOf(ctx) {
			return sql.NullString{}, "", false
		}
	}
	reach := composeReachOf(ctx)
	if !reach.everywhere && composeAgencyOf(ctx) != "" {
		return sql.NullString{}, "", false // not its agency's: unknown (question 283)
	}
	// Across agencies, where two may hold the name, one in each source: the
	// order stays, as a choice between agencies (SourceOrderAcrossAgencies).
	// Every agency for a global administrator; the caller's own for a caller
	// with no home.
	within, withinArgs := "", []any(nil)
	if !reach.everywhere {
		list, args := agencyPlaceholders(reach.agencies)
		within, withinArgs = ` AND `+agencyid.JobOwnerSQL("j")+` IN (`+list+`)`, args
	}
	for _, src := range workflow.SourceOrderAcrossAgencies(ref.Source, "cronomicon") {
		if ok = read(`j.name = ? AND j.source = ?`+within, append([]any{ref.Name, src}, withinArgs...)...); ok {
			return scope, agency, true
		}
	}
	return sql.NullString{}, "", false
}

// composeDryRunKey marks a request whose composer is asked whether it would
// accept an input, and writes nothing (2.6.1 HO3, question 295: the mark to
// keep a definition in the app asks the editor about the definition as its
// file says it). writeComposedJob, writeComposedWorkflow and
// writeComposedSchedule answer 204 at the point where every check of the
// input has passed and before their transaction begins.
type composeDryRunKey struct{}

func withComposeDryRun(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), composeDryRunKey{}, true))
}

func composeDryRun(ctx context.Context) bool {
	v, _ := ctx.Value(composeDryRunKey{}).(bool)
	return v
}
