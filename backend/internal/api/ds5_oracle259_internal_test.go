package api

// The 2.5.9 composer lookups, kept VERBATIM as DS-5's oracle (2.6.0 DS3):
// stepJobRow (renamed stepJobRow259) and the scheduleRefs query
// (scheduleRef259Query). Do not edit them to follow the code.

import (
	"context"
	"database/sql"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/repoid"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// stepSourceOrder259 is workflow.StepSourceOrder as 2.5.9 had it.
func stepSourceOrder259(override, wfSource string) []string {
	if override != "" {
		return []string{override}
	}
	other := "cronomicon"
	if wfSource == "cronomicon" {
		other = "git"
	}
	return []string{wfSource, other}
}

var _ = workflow.StepRef{}

// scheduleRef259Query is job_compose_mount.go's scheduleRefs lookup as 2.5.9
// had it: ?1 the name, ?2 the agency's repository, ?3 Global's repository id,
// ?4 the agency.
const scheduleRef259Query = `SELECT uid, cron, env, start_at, end_at, interval, skip_calendars, only_calendars
			   FROM schedules
			  WHERE name = ?1 AND deleted_at IS NULL
			    AND ((source = 'cronomicon' AND owner_agency = ?4) OR (source = 'git' AND COALESCE(repo_id, ?3) = ?2))
			  ORDER BY (source = 'cronomicon') DESC LIMIT 1`

func (s *Server) stepJobRow259(ctx context.Context, ref workflow.StepRef) (scope sql.NullString, agency string, ok bool) {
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
	sources := stepSourceOrder259(ref.Source, "cronomicon")
	if home := composeAgencyOf(ctx); home != "" {
		for _, src := range sources {
			if src == "git" {
				ok = read(`j.name = ? AND j.source = 'git' AND COALESCE(j.repo_id, '`+repoid.Global+`') IN (SELECT g.id FROM git_repos g WHERE g.agency_id = ?)`, ref.Name, home)
			} else {
				ok = read(`j.name = ? AND j.source = 'cronomicon' AND `+agencyid.JobOwnerSQL("j")+` = ?`, ref.Name, home)
			}
			if ok {
				return scope, agency, true
			}
		}
	}
	for _, src := range sources {
		if ok = read(`j.name = ? AND j.source = ?`, ref.Name, src); ok {
			return scope, agency, true
		}
	}
	return sql.NullString{}, "", false
}
