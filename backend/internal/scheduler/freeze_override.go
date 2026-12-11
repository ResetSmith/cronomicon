package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/auditlog"
	"github.com/ResetSmith/cronomicon/internal/calendar"
	"github.com/ResetSmith/cronomicon/internal/notify"
)

// A person's start through a freeze (2.5.9 FO-1, FO-6). The record is the
// JSON of FreezeOverride, written to runs.freeze_override by the one run
// writer at insert (EnqueueParams.FreezeOverride), and announced once the run
// row exists: a change-log row, an activity row and the alert
// freeze-overridden (FO-7).

// FreezeOverride is the record of an override.
type FreezeOverride struct {
	By     string `json:"by"`
	Reason string `json:"reason"`
	At     string `json:"at"`
	// Relation is how the person stood to the run's agency when they asked
	// (auditlog's member, global_admin, outside), judged at the request: a run
	// parked by Queue policy is written by the scheduler at promotion, with no
	// request to judge (FO0).
	Relation string `json:"relation,omitempty"`
	// Freezes are every freeze overridden: the installation's with its setAt,
	// each calendar's uid, name, agency and day (FO-6).
	Freezes []calendar.FreezeInForce `json:"freezes"`
}

// JSON is the stored form.
func (o FreezeOverride) JSON() string {
	b, _ := json.Marshal(o)
	return string(b)
}

// ParseFreezeOverride reads a stored record; ok is false for none or an
// unreadable one (which overrides nothing).
func ParseFreezeOverride(s string) (FreezeOverride, bool) {
	if strings.TrimSpace(s) == "" {
		return FreezeOverride{}, false
	}
	var o FreezeOverride
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		return FreezeOverride{}, false
	}
	return o, true
}

// SameFreeze reports whether two freezes are the same one (FO-5's identity):
// the installation freeze by its setAt (a save of it, its window moved or
// not, is a new one), a calendar by its uid alone, whatever day it holds (the
// owner, 2026-12-10: an override does not lapse at midnight while the same
// calendar still holds).
func SameFreeze(a, b calendar.FreezeInForce) bool {
	if a.Kind != b.Kind {
		return false
	}
	// An empty identity matches nothing, as in the claim's SQL (json_extract
	// of an absent key is NULL, never equal): the review of FO1, finding 6.
	if a.Kind == calendar.FreezeKindInstallation {
		return a.SetAt != "" && a.SetAt == b.SetAt
	}
	return a.UID != "" && a.UID == b.UID
}

// FreezesCovered reports whether every freeze in got is one of judged: the
// gate re-reads the freezes, and an override may walk through only the ones
// the person's authority was judged on (the review of FO1, finding 1).
func FreezesCovered(judged, got []calendar.FreezeInForce) bool {
	return FreezeOverride{Freezes: judged}.Covers(got)
}

// Covers reports whether every freeze in now is one the override names
// (FO-5: a parked override is honoured at promotion only while the freeze it
// named is the one in force). True for none in force.
func (o FreezeOverride) Covers(now []calendar.FreezeInForce) bool {
	for _, f := range now {
		named := false
		for _, g := range o.Freezes {
			if SameFreeze(f, g) {
				named = true
				break
			}
		}
		if !named {
			return false
		}
	}
	return true
}

// FreezeOverrideNotice is what announcing an override needs: the run and the
// record.
type FreezeOverrideNotice struct {
	TraceID  string
	Agency   string // the run's agency id
	JobName  string // the job's name, or a setup run's reserved name
	JobUID   string
	Scope    string
	What     string // "the job deploy", "the setup run Prepare hosts"
	Override FreezeOverride
}

// FreezeWords names the freezes overridden, joined.
func FreezeWords(fs []calendar.FreezeInForce) string {
	var w []string
	for _, f := range fs {
		w = append(w, f.Words())
	}
	return strings.Join(w, "; ")
}

// AnnounceFreezeOverride writes the change-log row (category Runs, the run's
// agency, the person's relation as judged when they asked), the activity row
// (kind config, outcome warning: nothing failed) and raises
// freeze-overridden (n may be nil). Written once the run row exists, by the
// route for a run started at once and by the scheduler at promotion for one
// parked by Queue policy. A failed audit write is logged by the caller's
// logger only through the returned error.
func AnnounceFreezeOverride(ctx context.Context, database *sql.DB, n notify.Notifier, p FreezeOverrideNotice) error {
	o := p.Override
	if o.Relation != "" {
		rel := o.Relation
		ctx = auditlog.WithActorRelation(ctx, func(string) string { return rel })
	}
	var agencyName string
	_ = database.QueryRowContext(ctx, `SELECT name FROM agencies WHERE id = ?`, p.Agency).Scan(&agencyName)
	if agencyName == "" {
		agencyName = p.Agency
	}
	freezes := FreezeWords(o.Freezes)
	summary := o.By + " started " + p.What + " during " + freezes + ": " + o.Reason
	err := auditlog.WriteChangeLog(ctx, database, p.Agency, o.By, "Runs", "Started during a freeze", p.JobName,
		"trace="+p.TraceID+" scope="+p.Scope+" freezes="+freezes+" reason="+o.Reason)
	if aerr := auditlog.WriteActivity(ctx, database, auditlog.ActivityParams{
		Kind: "config", Outcome: "warning", Actor: o.By,
		JobName: p.JobName, JobUID: p.JobUID, TraceID: p.TraceID, Scope: p.Scope, AgencyID: p.Agency,
		Category: "Runs", Action: "Started during a freeze", Target: p.JobName, Summary: summary,
	}); err == nil {
		err = aerr
	}
	if n != nil {
		n.AlertRaised(notify.AlertEvent{
			Trigger: notify.TriggerFreezeOverridden, JobName: p.JobName, JobUID: p.JobUID, Scope: p.Scope,
			TraceID: p.TraceID, Agency: p.Agency,
			Subject: "[Cronomicon] " + p.What + " of " + agencyName + " was started during a freeze",
			Detail: o.By + " started " + p.What + " of " + agencyName + " during " + freezes + ".\nReason: " + o.Reason +
				"\nThe run is in History, marked as started during a freeze.",
		})
	}
	return err
}
