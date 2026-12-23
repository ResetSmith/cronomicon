package api

import (
	"context"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ResetSmith/cronomicon/internal/auditlog"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/calendar"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/notify"
	"github.com/ResetSmith/cronomicon/internal/scheduler"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// Running during a freeze (2.5.9 FO-1 to FO-9): a person's start of one job,
// or a setup run, through a freeze in force, by someone who could lift it,
// with a reason, recorded and announced.

// freezeOverrideIn is the request's `freezeOverride` (FO-4).
type freezeOverrideIn struct {
	Reason string `json:"reason"`
}

// maxFreezeOverrideReason bounds the reason (FO-4: 1 to 500 characters).
const maxFreezeOverrideReason = 500

// freezeOverrideReason validates the reason, trimmed; "" with a message when
// it is not 1 to 500 characters.
func freezeOverrideReason(in *freezeOverrideIn) (string, string) {
	reason := strings.TrimSpace(in.Reason)
	if n := utf8.RuneCountInString(reason); n == 0 || n > maxFreezeOverrideReason {
		return "", "freezeOverride.reason: why the run must start during the freeze, 1 to 500 characters"
	}
	return reason, ""
}

// freezeInForceView is one freeze in force as a refusal or a job's answer
// lists it (FO-4, FO-9): the freeze, and whether THIS caller may walk through
// it.
type freezeInForceView struct {
	calendar.FreezeInForce
	Overridable bool `json:"overridable"`
}

// overrideStart is what kind of start asks for an override, for FO-2's
// authority.
type overrideStart struct {
	// perm is the run's own permission: triggerJobs for a job, configureApp
	// for a setup run.
	perm string
	// agency is the run's agency (id), scope its scope ("" for a job with no
	// scope of its own).
	agency, scope string
	// setup: a setup run, whose permission is agency-wide (the setup route
	// asks configureApp on the scope's agency, not on the scope).
	setup bool
}

// mayOverride is FO-2's authority for one freeze (scope-aware, FO0): the
// run's permission and Manage freezes from ONE grant. The installation freeze
// is the installation's control: a grant that reaches every agency. An
// agency's freeze calendar: a grant on the run's agency that also covers its
// scope (CanIn authorises the Run itself), or for a setup run on the agency;
// a job with no scope needs a global administrator, as its Run does.
func mayOverride(id auth.Identity, f calendar.FreezeInForce, st overrideStart) bool {
	if f.Kind == calendar.FreezeKindInstallation {
		return id.GlobalAdminAll(st.perm, auth.PermManageFreezes)
	}
	switch {
	case st.setup:
		return id.CanAgencyAll(st.agency, st.perm, auth.PermManageFreezes)
	case st.scope == "":
		return id.GlobalAdminAll(st.perm, auth.PermManageFreezes)
	}
	return id.CanInAll(st.agency, st.scope, st.perm, auth.PermManageFreezes)
}

// freezeViews lists freezes with the caller's authority over each; all is
// true when the caller may walk through every one (and there is one).
func freezeViews(id auth.Identity, fs []calendar.FreezeInForce, st overrideStart, allowed bool) ([]freezeInForceView, bool) {
	out := make([]freezeInForceView, 0, len(fs))
	all := allowed && len(fs) > 0
	for _, f := range fs {
		ok := allowed && mayOverride(id, f, st)
		if !ok {
			all = false
		}
		out = append(out, freezeInForceView{FreezeInForce: f, Overridable: ok})
	}
	return out, all
}

// failFrozen answers a start a freeze refused (FO-4): 409
// suppressed_by_calendar, as before, with the freezes in force (each with the
// caller's authority) and overridable, at the top level beside code and
// message (the setup family's shape, which the screens read). note, when
// set, is added to the message (the workflow route's "one by one").
func failFrozen(w http.ResponseWriter, message string, views []freezeInForceView, overridable bool, note string) {
	if note != "" {
		message += ". " + note
	}
	httpx.JSON(w, http.StatusConflict, map[string]any{
		"code": "suppressed_by_calendar", "message": message, "freezes": views, "overridable": overridable,
	})
}

// failOverrideNotAllowed answers an override the caller may not make (FO-4):
// 403 freeze_override_not_allowed, naming the freeze(s) they lack.
func failOverrideNotAllowed(w http.ResponseWriter, views []freezeInForceView) {
	var lacking []string
	for _, v := range views {
		if !v.Overridable {
			who := "Manage freezes, with the run's own permission, on one grant that reaches every agency"
			if v.Kind == calendar.FreezeKindCalendar {
				who = "Manage freezes, with the run's own permission, on one grant that covers the run's scope in its agency"
			}
			lacking = append(lacking, v.Words()+" (it takes "+who+")")
		}
	}
	httpx.JSON(w, http.StatusForbidden, map[string]any{
		"code":    "freeze_override_not_allowed",
		"message": "you may not start a run through " + strings.Join(lacking, "; ") + ": ask someone who may lift the freeze",
		"freezes": views, "overridable": false,
	})
}

// freezesFor reads every freeze in force now for a run of agency. An error is
// logged and read as none: the override then records nothing and the gate
// judges as it always has (fail-open, as at production).
func (s *Server) freezesFor(ctx context.Context, agency string) []calendar.FreezeInForce {
	now, err := calendar.ReadFreezesNow(ctx, s.db, time.Now(), s.appLocation())
	if err != nil {
		s.log.Error("freeze override: read the freezes in force", "error", err)
		return nil
	}
	return now.For(agency)
}

// newFreezeOverride is the record of an override the gate let through (FO-6):
// the person, the reason, now, how the person stands to the run's agency, and
// every freeze overridden.
func newFreezeOverride(ctx context.Context, id auth.Identity, reason, agency string, overrode []calendar.FreezeInForce) scheduler.FreezeOverride {
	return scheduler.FreezeOverride{
		By: id.Email, Reason: reason, At: timetext.Now(),
		Relation: auditlog.ActorRelation(ctx, agency), Freezes: overrode,
	}
}

// announceFreezeOverride writes the override's change-log and activity rows
// and raises freeze-overridden (FO-6, FO-7), once the run row exists.
func (s *Server) announceFreezeOverride(ctx context.Context, p scheduler.FreezeOverrideNotice) {
	if err := scheduler.AnnounceFreezeOverride(ctx, s.db, notify.New(s.db, s.cfg, s.log), p); err != nil {
		s.log.Error("freeze override: record it", "trace_id", p.TraceID, "error", err)
	}
}

// overrideJSONOrEmpty is the stored record, or "" when nothing was overridden.
func overrideJSONOrEmpty(overrode []calendar.FreezeInForce, o scheduler.FreezeOverride) string {
	if len(overrode) == 0 {
		return ""
	}
	return o.JSON()
}
