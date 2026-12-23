package calendar

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
)

// Every freeze in force (2.5.9 FO-4, FO-5, FO-6, FO-8, FO-13): the
// installation-wide freeze when it is in effect, and each agency's freeze
// calendars (global = 1) that hold the day. The gate's freezeTier answers one
// verdict (the installation freeze, else the first freeze calendar of the
// agency); an override must name every freeze it walks through, a refusal
// must list them, and the claim judges a queued run against them, so this is
// the one reader of them all. It agrees with freezeTier on whether an agency
// is frozen (the scheduler's test holds them equal).

// Freeze kinds.
const (
	FreezeKindInstallation = "installation"
	FreezeKindCalendar     = "calendar"
)

// FreezeInForce is one freeze that holds. An installation freeze carries its
// SetAt (its identity: a save of the freeze, its window moved or not, is a new
// one) and reason; a calendar its uid (its identity), name, owner and the day
// it holds, with the day's label.
type FreezeInForce struct {
	Kind     string `json:"kind"`
	SetAt    string `json:"setAt,omitempty"`
	Reason   string `json:"reason,omitempty"`
	From     string `json:"from,omitempty"`
	Until    string `json:"until,omitempty"`
	UID      string `json:"uid,omitempty"`
	Name     string `json:"name,omitempty"`
	AgencyID string `json:"agencyId,omitempty"`
	Agency   string `json:"agency,omitempty"`
	Day      string `json:"day,omitempty"`
	Label    string `json:"label,omitempty"`
}

// Words is the freeze in a sentence's words: "the installation freeze
// (reason)" or "the freeze calendar <name> of <agency> (label)".
func (f FreezeInForce) Words() string {
	if f.Kind == FreezeKindInstallation {
		if f.Reason != "" {
			return "the installation freeze (" + f.Reason + ")"
		}
		return "the installation freeze"
	}
	w := "the freeze calendar " + f.Name
	if f.Agency != "" {
		w += " of " + f.Agency
	}
	if f.Label != "" {
		w += " (" + f.Label + ")"
	}
	return w
}

// FreezesNow is every freeze in force at one moment, read once.
type FreezesNow struct {
	// Day is the moment's day in the application's zone, the day a freeze
	// calendar is judged on.
	Day string
	// Installation is the installation-wide freeze when it is in effect.
	Installation *FreezeInForce
	// Calendars are every agency's freeze calendars that hold Day, by owner
	// then name.
	Calendars []FreezeInForce
}

// For is the freezes that stop a run of agency (an id; "" is the built-in
// agency's): the installation freeze first, then the agency's own freeze
// calendars. A freeze calendar applies to its own agency's runs only (§0a).
func (f FreezesNow) For(agency string) []FreezeInForce {
	if agency == "" {
		agency = "global"
	}
	var out []FreezeInForce
	if f.Installation != nil {
		out = append(out, *f.Installation)
	}
	for _, c := range f.Calendars {
		if c.AgencyID == agency {
			out = append(out, c)
		}
	}
	return out
}

// Any reports whether any freeze is in force anywhere.
func (f FreezesNow) Any() bool { return f.Installation != nil || len(f.Calendars) > 0 }

// AppLocation is the application's zone, from the settings key `timezone`,
// as settings.ResolveEffectiveTimezone resolves it (the review of FO1, finding
// 7: the gate and the API judge a day there, so the claim and the freeze tick
// must too): UTC when the key is absent (the app's default), the stored zone
// when it loads, and time.Local for a stored value that is empty or does not
// load. A calendar day in the wrong zone is the FX-B #11 defect class.
func AppLocation(ctx context.Context, database *sql.DB) *time.Location {
	var tz sql.NullString
	if err := database.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'timezone'`).Scan(&tz); err != nil || !tz.Valid {
		return time.UTC
	}
	if v := strings.TrimSpace(tz.String); v != "" {
		if l, err := time.LoadLocation(v); err == nil {
			return l
		}
	}
	return time.Local
}

// ReadFreezesNow reads every freeze in force at t: the installation freeze in
// effect then, and every agency's freeze calendars that hold t's day in loc
// (nil: the application's zone, read here). Two queries; an error is an error,
// never "none" (each caller decides what a failed read means: the gate and the
// claim admit, logged, FO-13).
func ReadFreezesNow(ctx context.Context, database *sql.DB, t time.Time, loc *time.Location) (FreezesNow, error) {
	if loc == nil {
		loc = AppLocation(ctx, database)
	}
	out := FreezesNow{Day: DayOf(t, loc)}
	f, err := ReadFreeze(ctx, database)
	if err != nil {
		return FreezesNow{}, err
	}
	if FreezeState(f, t) == FreezeInEffect {
		out.Installation = &FreezeInForce{Kind: FreezeKindInstallation, SetAt: f.SetAt, Reason: f.Reason, From: f.From, Until: f.Until}
	}
	rows, err := database.QueryContext(ctx, `
		SELECT `+agencyid.Owner("c.owner_agency")+`, COALESCE(a.name, ''), COALESCE(c.uid, ''), c.name, COALESCE(d.label, '')
		  FROM calendars c
		  JOIN calendar_days d
		    ON d.calendar_owner = c.owner_agency AND d.calendar_source = c.source AND d.calendar_name = c.name
		  LEFT JOIN agencies a ON a.id = `+agencyid.Owner("c.owner_agency")+`
		 WHERE c.global = 1 AND d.day = ?
		 ORDER BY 1, c.name`, out.Day)
	if err != nil {
		return FreezesNow{}, fmt.Errorf("read the freeze calendars: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		c := FreezeInForce{Kind: FreezeKindCalendar, Day: out.Day}
		if err := rows.Scan(&c.AgencyID, &c.Agency, &c.UID, &c.Name, &c.Label); err != nil {
			return FreezesNow{}, fmt.Errorf("read the freeze calendars: %w", err)
		}
		out.Calendars = append(out.Calendars, c)
	}
	if err := rows.Err(); err != nil {
		return FreezesNow{}, fmt.Errorf("read the freeze calendars: %w", err)
	}
	sort.SliceStable(out.Calendars, func(i, j int) bool {
		if out.Calendars[i].AgencyID != out.Calendars[j].AgencyID {
			return out.Calendars[i].AgencyID < out.Calendars[j].AgencyID
		}
		return out.Calendars[i].Name < out.Calendars[j].Name
	})
	return out, nil
}
