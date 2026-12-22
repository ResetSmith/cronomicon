package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyctx"
	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/calendar"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/timetext"
	"github.com/ResetSmith/cronomicon/internal/workflow"
)

// mountCalendars owns the working-calendar authoring surface
// (the calendar-update plan, CAL-4 — Phase 1B).
//
// A calendar is a named set of wall-clock dates that schedule entries bind to in
// two polarities (skip / only); Phase 1A built the enforcement, this is what
// makes it authorable by something other than SQL.
//
// # Why writes are admin-only
//
// The write routes sit behind requireCompose, the SAME gate as schedule-defs and
// for the same class of reason: someone who can edit a calendar can lift a change
// freeze, or — by adding a global calendar covering today — halt every scheduled
// fire in the installation. In `only` mode the failure is silent, which is worse:
// an entry whose run-day calendar is emptied simply never fires again and nothing
// in the UI says why.
//
// 🔴 Read the RB-30 note at schedule_compose_mount.go:39 before widening this.
//
// Reads are session-only, not admin: the Inventory, Upcoming and (Phase 1C)
// Calendars views all need them, and a calendar carries no secret material —
// it is a list of dates.
//
//	GET    /api/v1/calendars              list, with coverage summary (CAL-16)
//	GET    /api/v1/calendars/{name}       one calendar with its days
//	POST   /api/v1/calendars              create
//	PUT    /api/v1/calendars/{name}       update metadata/flags (not days)
//	DELETE /api/v1/calendars/{name}       409 when bound unless ?force=true
//	PUT    /api/v1/calendars/{name}/days  bulk replace the day list
func (s *Server) mountCalendars(mux *http.ServeMux) {
	requireSession := s.auth.RequireSession
	mux.Handle("GET /api/v1/calendars", requireSession(http.HandlerFunc(s.listCalendars)))
	mux.Handle("GET /api/v1/calendars/{name}", requireSession(http.HandlerFunc(s.getCalendar)))
	// A calendar is its agency's (§0a, 2.4.0; SO-1): writing one takes compose
	// on its owner, checked in each handler (requireCalendarOwner). Until then
	// every calendar was Global's, a compose administrator over every agency's
	// alone to write, and a global one froze every agency.
	// The outer gate is compose OR Manage freezes (2.5.9 FO-11): which one a
	// write needs is the calendar's kind, before and after, known only in the
	// handler (requireCalendarWrite).
	compose := func(h http.HandlerFunc) http.Handler {
		return s.requirePerm(calendarWritePerms, permComposeOrManageFreezes)(h)
	}
	owned := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			owner, _, ok := s.calendarRef(w, r)
			if !ok || !s.requireCalendarOwner(w, r, owner) {
				return
			}
			h(w, r)
		}
	}
	mux.Handle("POST /api/v1/calendars", compose(s.createCalendar))
	mux.Handle("PUT /api/v1/calendars/{name}", compose(owned(s.updateCalendar)))
	mux.Handle("DELETE /api/v1/calendars/{name}", compose(owned(s.deleteCalendar)))
	mux.Handle("PUT /api/v1/calendars/{name}/days", compose(owned(s.replaceCalendarDays)))
	// Central's catalogue and the agencies' copies (2.5.3 CA4a).
	s.mountCalendarCatalogue(mux)
}

// calendarRef is the calendar a {name} route means: the name in the agency
// ?agencyId= names, else in the one agency that has a calendar of the name. A
// calendar's name is unique within its agency only (I2, IN-5), so two agencies
// may each have `holidays`, and a route by name alone cannot tell them apart:
// 409 ambiguous_calendar asks for the agency. 404 when no agency has one.
// Written on false.
func (s *Server) calendarRef(w http.ResponseWriter, r *http.Request) (owner, name string, ok bool) {
	name = r.PathValue("name")
	if a := strings.TrimSpace(r.URL.Query().Get("agencyId")); a != "" {
		var n int
		if err := s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM calendars WHERE owner_agency = ? AND name = ?`, a, name).Scan(&n); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return "", "", false
		}
		// Of an agency the caller reads (2.5.0 C2, CF-1); else as absent
		// (question 72).
		if n == 0 || !readsAgency(r, a) {
			httpx.Fail(w, http.StatusNotFound, "not_found", "calendar not found")
			return "", "", false
		}
		return a, name, true
	}
	rows, err := s.db.QueryContext(r.Context(), `SELECT owner_agency FROM calendars WHERE name = ? ORDER BY owner_agency`, name)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return "", "", false
	}
	defer rows.Close()
	var owners []string
	for rows.Next() {
		var o string
		// Only the agencies the caller reads (2.5.0 C2): another agency's
		// calendar of the name is neither found nor counted, so "ambiguous" no
		// longer says that another agency has one (question 72).
		if rows.Scan(&o) == nil && readsAgency(r, o) {
			owners = append(owners, o)
		}
	}
	switch len(owners) {
	case 0:
		httpx.Fail(w, http.StatusNotFound, "not_found", "calendar not found")
		return "", "", false
	case 1:
		return owners[0], name, true
	}
	httpx.Fail(w, http.StatusConflict, "ambiguous_calendar",
		"more than one agency has a calendar of this name; say whose with ?agencyId=")
	return "", "", false
}

// calKey is the key a calendar's bindings are filed under: its owner and name
// (I2: a name is unique within an agency only).
func calKey(owner, name string) string { return owner + "\x00" + name }

// requireCalendarOwner answers 403 unless the caller holds, on the agency a
// calendar is (or is to be) owned by, one of the two permissions a calendar is
// written with (2.5.9 FO-11): compose for an ordinary calendar, Manage
// freezes for a freeze calendar. It is the first check, made before the
// handler knows the calendar's kind; requireCalendarWrite then asks for the
// kind's own permission.
func (s *Server) requireCalendarOwner(w http.ResponseWriter, r *http.Request, owner string) bool {
	id, _ := auth.IdentityFrom(r.Context())
	if id.CanAgency(auth.PermCompose, owner) || id.CanAgency(auth.PermManageFreezes, owner) {
		return true
	}
	s.denyEntityAgency(w, r, id, calendarWritePerms, auth.AllScopes,
		"a calendar belongs to one agency, and writing it takes Create jobs & workflows (an ordinary calendar) or Manage freezes (a freeze calendar) on that agency")
	return false
}

// calendarWritePerms names the calendar routes' outer gate in a refusal and
// its audit row (the review of FO1, finding 10): either permission passes it.
const calendarWritePerms = auth.PermCompose + " or " + auth.PermManageFreezes

// calendarKindPerm is the permission a calendar of a kind is written with
// (2.5.9 FO-11): a freeze calendar (calendars.global) is Manage freezes's, an
// ordinary calendar compose's.
func calendarKindPerm(freeze bool) string {
	if freeze {
		return auth.PermManageFreezes
	}
	return auth.PermCompose
}

// requireCalendarWrite answers 403 unless the caller holds, on owner, the
// permission of the calendar's kind BEFORE the change and the one of its kind
// AFTER it (2.5.9 FO-11): turning an ordinary calendar into a freeze, or a
// freeze back, needs both. owner is the built-in agency's for a catalogue
// calendar, where CanAgency is GlobalAdmin: a catalogue freeze is a global
// administrator's of Manage freezes, since a pushed or automatic copy stops
// the agencies it reaches.
func (s *Server) requireCalendarWrite(w http.ResponseWriter, r *http.Request, owner string, before, after bool) bool {
	id, _ := auth.IdentityFrom(r.Context())
	for _, kind := range []bool{before, after} {
		perm := calendarKindPerm(kind)
		if id.CanAgency(perm, owner) {
			continue
		}
		why := "this is an ordinary calendar, and writing one takes Create jobs & workflows on its agency"
		if kind {
			why = "this is a freeze calendar (or would become one), and setting, changing or lifting a freeze takes Manage freezes on its agency"
		}
		s.denyEntityAgency(w, r, id, perm, auth.AllScopes, why)
		return false
	}
	return true
}

// calendarIsFreeze is the stored kind of a calendar (calendars.global).
func (s *Server) calendarIsFreeze(ctx context.Context, owner, name string) (bool, error) {
	var g int
	err := s.db.QueryRowContext(ctx, `SELECT global FROM calendars WHERE owner_agency = ? AND name = ?`, owner, name).Scan(&g)
	return g == 1, err
}

// requireStoredCalendarKind is requireCalendarWrite for a change that keeps
// the calendar's kind (its days, its delete, a detach); it returns the kind
// judged, which the write confirms in its transaction (calendarKindStill).
func (s *Server) requireStoredCalendarKind(w http.ResponseWriter, r *http.Request, owner, name string) (bool, bool) {
	freeze, err := s.calendarIsFreeze(r.Context(), owner, name)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return false, false
	}
	return freeze, s.requireCalendarWrite(w, r, owner, freeze, freeze)
}

// calendarKindStill confirms, inside the write's transaction, that the
// calendar is still of the kind the permission was judged on (the review of
// FO1, finding 4: a freeze made of it meanwhile would otherwise be changed or
// lifted by someone without Manage freezes). Answers 409 when it is not.
func (s *Server) calendarKindStill(w http.ResponseWriter, r *http.Request, tx *sql.Tx, owner, name string, freeze bool) bool {
	var g int
	if err := tx.QueryRowContext(r.Context(), `SELECT global FROM calendars WHERE owner_agency = ? AND name = ?`, owner, name).Scan(&g); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "not_found", "calendar not found")
			return false
		}
		httpx.Fail500(w, s.log, "db_error", err)
		return false
	}
	if (g == 1) != freeze {
		httpx.Fail(w, http.StatusConflict, "calendar_changed", "the calendar was made a freeze, or lifted, as you changed it: reload it and try again")
		return false
	}
	return true
}

// calendarFlags are a calendar row's flags for the caller (2.4.2 question 55;
// 2.5.9 FO-11): what its writes would answer. canEdit and canDelete need the
// permission of its kind on its owner (a copy is read-only until made its own,
// CA-27); canManage says the caller holds Manage freezes there (may make it a
// freeze, or lift one).
func calendarFlags(id auth.Identity, c *calendarRow) {
	c.CanDelete = id.CanAgency(calendarKindPerm(c.Global), c.OwnerAgency)
	c.CanEdit = c.CanDelete && c.FromCentral == nil
	c.CanManage = id.CanAgency(auth.PermManageFreezes, c.OwnerAgency)
}

// calendarInput is the create/update request body (the CalendarInput schema).
type calendarInput struct {
	Name string `json:"name"`
	// OwnerAgency is the agency a new calendar belongs to (§0a, 2.4.0):
	// Global's when empty. Read on create only.
	OwnerAgency string `json:"ownerAgency,omitempty"`
	Description string `json:"description"`
	// Global unions this calendar's days into every entry's skip set (§2.8).
	// Skip-polarity only — see validateGlobalUsable.
	Global bool `json:"global"`
	// RecordSuppressed opts only-mode suppressions into History (CAL-Q4).
	RecordSuppressed bool `json:"recordSuppressed"`
	// Days is accepted on CREATE as a convenience so a calendar and its dates
	// arrive in one call; PUT ignores it (use PUT .../days) so a metadata edit
	// cannot silently wipe a year of dates by omitting the field.
	Days []calendarDayInput `json:"days,omitempty"`
}

type calendarDayInput struct {
	Day   string `json:"day"`
	Label string `json:"label,omitempty"`
}

// calendarRow is the JSON shape of the Calendar schema.
type calendarRow struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	// OwnerAgency is the agency the calendar belongs to (§0a, 2.4.0).
	OwnerAgency string `json:"ownerAgency"`
	// CanEdit and CanDelete say what the caller's writes would answer (2.4.2,
	// question 55): compose on the owner (requireCalendarOwner). Set on the
	// list.
	CanEdit   bool `json:"canEdit"`
	CanDelete bool `json:"canDelete"`
	// CanManage (2.5.9 FO-11): the caller holds Manage freezes on the owner,
	// so may make this calendar a freeze or lift one; an ordinary calendar's
	// editor without it sees the freeze flag disabled, with the reason.
	CanManage        bool   `json:"canManage"`
	Description      string `json:"description,omitempty"`
	Global           bool   `json:"global"`
	RecordSuppressed bool   `json:"recordSuppressed"`
	DayCount         int    `json:"dayCount"`
	// LastDay is the newest date in the calendar, and DaysRemaining how far that
	// is from today — the two fields CAL-16's expiry warning is computed from.
	// Both null for an empty calendar. DaysRemaining goes NEGATIVE once the last
	// day has passed, which is the state that matters: a skip calendar that ran
	// out of days silently stops suppressing.
	LastDay       *string            `json:"lastDay"`
	DaysRemaining *int               `json:"daysRemaining"`
	UsedBy        []calendarBinding  `json:"usedBy,omitempty"`
	Days          []calendarDayInput `json:"days,omitempty"`
	CreatedBy     string             `json:"createdBy,omitempty"`
	CreatedAt     string             `json:"createdAt,omitempty"`
	// UID is the calendar's identity (migration 1700): a copy names the
	// catalogue calendar it came from by it.
	UID string `json:"uid"`
	// FromCentral is a copy's link to Central's catalogue (2.5.3 CA-26 to
	// CA-28); absent on a calendar that is no copy.
	FromCentral *calendarOrigin `json:"fromCentral,omitempty"`
	// Copies are the agencies' copies of a catalogue calendar (one of the
	// built-in agency's), each with its state.
	Copies []calendarCopyRef `json:"copies,omitempty"`

	// The stored link, read by the catalogue code (calendars_catalogue.go).
	originUID, originHash, updateMode string
	originGone                        bool
}

// calendarBinding is one schedule entry that names a calendar.
type calendarBinding struct {
	OwnerKind    string `json:"ownerKind"`
	OwnerName    string `json:"ownerName"`
	OwnerSource  string `json:"ownerSource"`
	ScheduleName string `json:"scheduleName"`
	Polarity     string `json:"polarity"` // skip | only
	// BinnedOwner marks a binding whose owner sits in the recycle bin (FX2-C1).
	// Only the delete guard sees these (allCalendarBindings); every JSON surface
	// serves the live-only set, so the field never reaches a response.
	BinnedOwner bool `json:"-"`
	// R2F-3 — the owner's identity and (for job owners) derived agencies, so a
	// bindings list can qualify an owner name two departments share. Additive.
	OwnerUID      string   `json:"ownerUid,omitempty"`
	OwnerAgencies []string `json:"ownerAgencies,omitempty"`
	// Level is "definition" for a job's or a workflow's own Forbid (skip) or
	// Allow (only) calendar (2.5.3, CA-30), which no schedule entry carries
	// (ScheduleName empty); absent for an entry's.
	Level string `json:"level,omitempty"`
}

// calendarExpiryWarningDays is CAL-16's threshold: warn while there is still
// time to renew rather than at exhaustion. With no shipped holiday content
// (CAL-Q8) an unrenewed calendar is this feature's likeliest failure and this
// number is the only thing standing between it and a silent policy violation.
const calendarExpiryWarningDays = 60

func (s *Server) listCalendars(w http.ResponseWriter, r *http.Request) {
	v, err := s.loadCatalogueView(r.Context())
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	rows := v.rows
	bindings, err := collectCalendarBindings(r.Context(), s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	items := make([]calendarRow, 0, len(rows))
	caller, _ := auth.IdentityFrom(r.Context())
	for _, c := range rows {
		// Whose it is (2.5.0 C2, CF-1), then the agency the request works in.
		if !readsAgency(r, c.OwnerAgency) || !agencyctx.In(r, c.OwnerAgency) {
			continue
		}
		c.UsedBy = bindings[calKey(c.OwnerAgency, c.Name)]
		v.annotate(&c) // a copy's link, a catalogue calendar's copies (CA4a)
		c.Days = nil   // the list view carries counts and coverage, not every date
		// A copy is read-only in its agency until made its own (CA-27); it may
		// be deleted. The kind's permission (2.5.9 FO-11).
		calendarFlags(caller, &c)
		items = append(items, c)
	}
	// The threshold ships with the data so the badge in the UI and any future
	// server-side warning cannot drift to two different numbers.
	httpx.JSON(w, http.StatusOK, map[string]any{
		"items":             items,
		"expiryWarningDays": calendarExpiryWarningDays,
	})
}

func (s *Server) getCalendar(w http.ResponseWriter, r *http.Request) {
	owner, name, ok := s.calendarRef(w, r)
	if !ok {
		return
	}
	rows, err := s.loadCalendarRows(r.Context(), owner, name)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if len(rows) == 0 {
		httpx.Fail(w, http.StatusNotFound, "not_found", "calendar not found")
		return
	}
	c := rows[0]
	bindings, err := collectCalendarBindings(r.Context(), s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	c.UsedBy = bindings[calKey(c.OwnerAgency, c.Name)]
	v, err := s.loadCatalogueView(r.Context())
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if row := v.find(c.OwnerAgency, c.Name); row != nil {
		v.annotate(row)
		c.FromCentral, c.Copies = row.FromCentral, row.Copies
	}
	caller, _ := auth.IdentityFrom(r.Context())
	calendarFlags(caller, &c)
	httpx.JSON(w, http.StatusOK, c)
}

func (s *Server) createCalendar(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	var in calendarInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !composeNameRe.MatchString(in.Name) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid calendar name (want "+composeNameRe.String()+")")
		return
	}
	// GET /calendars/catalogue is Central's catalogue (2.5.3 CA4a): a calendar
	// of that name could not be read by name.
	if in.Name == catalogueReservedName {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", `the name "catalogue" is reserved`)
		return
	}
	// In an agency context, that agency's (2.4.4 S3).
	if a, ok := s.ownerInContext(w, r, in.OwnerAgency, "calendar"); !ok {
		return
	} else {
		in.OwnerAgency = a
	}
	in.OwnerAgency = ownerOrGlobal(in.OwnerAgency)
	var known int
	if err := s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM agencies WHERE id = ?`, in.OwnerAgency).Scan(&known); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if known == 0 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "unknown_agency", "ownerAgency names no agency")
		return
	}
	if !s.requireCalendarOwner(w, r, in.OwnerAgency) || !s.requireCalendarWrite(w, r, in.OwnerAgency, in.Global, in.Global) {
		return
	}
	days, verr := normalizeCalendarDays(in.Days)
	if verr != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", verr)
		return
	}
	// A name is held once per agency (I2, the owner's answer to question 30;
	// across the installation until then): another agency's calendar of the
	// name is no obstacle.
	var exists int
	_ = s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM calendars WHERE owner_agency = ? AND name = ?`, in.OwnerAgency, in.Name).Scan(&exists)
	if exists > 0 {
		httpx.Fail(w, http.StatusConflict, "conflict", "a calendar with this name already exists in this agency")
		return
	}
	// CAL-27's first refusal applies on CREATE too, not only on update: a
	// force-deleted calendar leaves its `only` bindings dangling by design, so
	// re-creating that same name as global is a reachable path to the very state
	// the refusal exists to prevent.
	if in.Global {
		if verr, err := s.calendarUsedAsOnly(r.Context(), in.OwnerAgency, in.Name); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		} else if verr != "" {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", verr)
			return
		}
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	defer tx.Rollback()
	now := timetext.Now()
	if _, err := tx.ExecContext(r.Context(), `
		INSERT INTO calendars(source, name, description, global, record_suppressed,
		                      created_by, created_at, last_modified_by, last_modified_at, owner_agency)
		VALUES('cronomicon', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.Name, nullStrIf(in.Description), boolInt(in.Global), boolInt(in.RecordSuppressed),
		id.Email, now, id.Email, now, in.OwnerAgency); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if err := writeCalendarDays(r.Context(), tx, in.OwnerAgency, in.Name, days); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	s.auditCalendar(r, in.OwnerAgency, id.Email, "Created", in.Name, "Calendar created with "+strconv.Itoa(len(days))+" day(s)")
	s.writeCalendar(w, r, in.OwnerAgency, in.Name, http.StatusCreated)
}

func (s *Server) updateCalendar(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	owner, name, ok := s.calendarRef(w, r)
	if !ok {
		return
	}
	var in calendarInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	if s.refuseCopyWrite(w, r, owner, name) {
		return
	}
	// The kind before and after (2.5.9 FO-11).
	was, err := s.calendarIsFreeze(r.Context(), owner, name)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if !s.requireCalendarWrite(w, r, owner, was, in.Global) {
		return
	}
	// CAL-27 — a calendar bound into any entry's `only` role may not be made
	// global. The two are incompatible by construction: global means "unioned
	// into every skip set", and a calendar that is simultaneously somebody's
	// run-day list would then both permit and forbid the same day.
	if in.Global {
		if verr, err := s.calendarUsedAsOnly(r.Context(), owner, name); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		} else if verr != "" {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", verr)
			return
		}
	}
	// A catalogue calendar's save updates its automatic copies in the same
	// transaction (2.5.3 CA-28): read what they hold first.
	var v *catalogueView
	var next *calendarRow
	if owner == agencyid.Global {
		var err error
		if v, err = s.loadCatalogueView(r.Context()); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		if cur := v.find(owner, name); cur != nil {
			n := *cur
			n.Description, n.Global, n.RecordSuppressed = in.Description, in.Global, in.RecordSuppressed
			next = &n
		}
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	defer tx.Rollback()
	if !s.calendarKindStill(w, r, tx, owner, name, was) {
		return
	}
	now := timetext.Now()
	if _, err := tx.ExecContext(r.Context(), `
		UPDATE calendars SET description=?, global=?, record_suppressed=?,
		                     last_modified_by=?, last_modified_at=?
		 WHERE owner_agency=? AND name=?`,
		nullStrIf(in.Description), boolInt(in.Global), boolInt(in.RecordSuppressed),
		id.Email, now, owner, name); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	var saved catalogueSave
	if next != nil {
		if saved, err = propagateCatalogue(r.Context(), tx, v, next, id.Email, now); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	s.auditCalendar(r, owner, id.Email, "Updated", name, "Calendar updated")
	if next != nil {
		s.afterCatalogueSave(r, name, saved)
	}
	s.writeCalendar(w, r, owner, name, http.StatusOK)
}

// replaceCalendarDays is the bulk day-replacement route. Days are replaced
// wholesale rather than patched: the authoring gesture is "here is next year's
// list", and a per-day diff API would make an eleven-row edit eleven calls.
func (s *Server) replaceCalendarDays(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	owner, name, ok := s.calendarRef(w, r)
	if !ok {
		return
	}
	kind, ok := s.requireStoredCalendarKind(w, r, owner, name)
	if !ok {
		return
	}
	var body struct {
		Days []calendarDayInput `json:"days"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return
	}
	days, verr := normalizeCalendarDays(body.Days)
	if verr != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", verr)
		return
	}
	if s.refuseCopyWrite(w, r, owner, name) {
		return
	}
	var v *catalogueView
	var next *calendarRow
	if owner == agencyid.Global {
		var err error
		if v, err = s.loadCatalogueView(r.Context()); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		if cur := v.find(owner, name); cur != nil {
			n := *cur
			n.Days = days
			next = &n
		}
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	defer tx.Rollback()
	if !s.calendarKindStill(w, r, tx, owner, name, kind) {
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM calendar_days WHERE calendar_owner=? AND calendar_name=?`, owner, name); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if err := writeCalendarDays(r.Context(), tx, owner, name, days); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	now := timetext.Now()
	if _, err := tx.ExecContext(r.Context(),
		`UPDATE calendars SET last_modified_by=?, last_modified_at=? WHERE owner_agency=? AND name=?`,
		id.Email, now, owner, name); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	var saved catalogueSave
	if next != nil {
		if saved, err = propagateCatalogue(r.Context(), tx, v, next, id.Email, now); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	s.auditCalendar(r, owner, id.Email, "Updated", name, "Calendar days replaced ("+strconv.Itoa(len(days))+" day(s))")
	if next != nil {
		s.afterCatalogueSave(r, name, saved)
	}
	s.writeCalendar(w, r, owner, name, http.StatusOK)
}

// deleteCalendar removes a calendar and (by cascade) its days.
//
// 409 when any schedule entry still names it, unless ?force=true — mirroring
// deleteScheduleDef. Forcing leaves dangling names, whose behaviour §2.2 defines
// by set arithmetic: a dangling skip binding fires (visible, correctable), a
// dangling only binding never fires (silent). That asymmetry is exactly why the
// 409 is the default and force has to be asked for.
func (s *Server) deleteCalendar(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	owner, name, ok := s.calendarRef(w, r)
	if !ok {
		return
	}
	kind, ok := s.requireStoredCalendarKind(w, r, owner, name)
	if !ok {
		return
	}
	// FX2-C1 — the guard counts BINNED owners' bindings too, unlike every read
	// surface. This delete is HARD while a binned owner is recoverable: forcing
	// past a binned binding strips a restored job's holiday protection with no
	// signal, so the operator must be told what force would detach — annotated,
	// so "in recycle bin" reads as dormant rather than live.
	bindings, err := allCalendarBindings(r.Context(), s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	used := bindings[calKey(owner, name)]
	if len(used) > 0 && r.URL.Query().Get("force") != "true" {
		refs := make([]string, 0, len(used))
		for _, b := range used {
			ref := b.Polarity + ":" + bindingRef(b)
			if b.BinnedOwner {
				ref += " (in recycle bin)"
			}
			refs = append(refs, ref)
		}
		httpx.Fail(w, http.StatusConflict, "conflict",
			"calendar is bound by "+strconv.Itoa(len(used))+" schedule entry/entries: "+strings.Join(refs, ", ")+
				" — pass ?force=true to delete and leave those bindings dangling")
		return
	}
	// The copies of a catalogue calendar stay, no longer offered (CA-27); a
	// copy deleted takes its notices with it.
	var uid string
	if err := s.db.QueryRowContext(r.Context(), `SELECT COALESCE(uid, '') FROM calendars WHERE owner_agency=? AND name=?`, owner, name).Scan(&uid); err != nil && err != sql.ErrNoRows {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	defer tx.Rollback()
	var copies []string
	if owner == agencyid.Global && uid != "" {
		if _, err := tx.ExecContext(r.Context(), `UPDATE calendars SET origin_gone = 1 WHERE origin_uid = ?`, uid); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		crows, err := tx.QueryContext(r.Context(), `SELECT uid FROM calendars WHERE origin_uid = ?`, uid)
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		for crows.Next() {
			var c string
			if crows.Scan(&c) == nil {
				copies = append(copies, c)
			}
		}
		crows.Close()
	}
	if !s.calendarKindStill(w, r, tx, owner, name, kind) {
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM calendars WHERE owner_agency=? AND name=?`, owner, name); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	s.auditCalendar(r, owner, id.Email, "Deleted", name, "Calendar deleted")
	if uid != "" {
		s.settleCopyNotices(r.Context(), append(copies, uid))
	}
	w.WriteHeader(http.StatusNoContent)
}

// ── helpers ────────────────────────────────────────────────────────────────

// loadCalendarRows reads calendars (all, or one by name) with their days and the
// derived coverage fields. One query for the calendars, one for the days — the
// day rows are drained fully before anything else runs, since a nested query on
// this pool with an iterator still open is the documented deadlock.
//
// owner and only name one calendar (I2: a name is unique within an agency);
// both empty, every calendar.
func (s *Server) loadCalendarRows(ctx context.Context, owner, only string) ([]calendarRow, error) {
	q := `SELECT source, name, COALESCE(description,''), global, record_suppressed,
	             COALESCE(created_by,''), COALESCE(created_at,''), owner_agency,
	             COALESCE(uid,''), COALESCE(origin_uid,''), COALESCE(origin_hash,''), COALESCE(update_mode,''), origin_gone
	        FROM calendars`
	var args []any
	if only != "" {
		q += ` WHERE owner_agency = ? AND name = ?`
		args = append(args, owner, only)
	}
	q += ` ORDER BY name, owner_agency`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	byName := map[string]*calendarRow{}
	var out []calendarRow
	for rows.Next() {
		var c calendarRow
		var global, record, gone int
		if err := rows.Scan(&c.Source, &c.Name, &c.Description, &global, &record, &c.CreatedBy, &c.CreatedAt, &c.OwnerAgency,
			&c.UID, &c.originUID, &c.originHash, &c.updateMode, &gone); err != nil {
			rows.Close()
			return nil, err
		}
		c.Global = global == 1
		c.RecordSuppressed = record == 1
		c.originGone = gone == 1
		c.Days = []calendarDayInput{}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for i := range out {
		byName[calKey(out[i].OwnerAgency, out[i].Name)] = &out[i]
	}
	if len(out) == 0 {
		return out, nil
	}

	dq := `SELECT calendar_owner, calendar_name, day, COALESCE(label,'') FROM calendar_days`
	var dargs []any
	if only != "" {
		dq += ` WHERE calendar_owner = ? AND calendar_name = ?`
		dargs = append(dargs, owner, only)
	}
	dq += ` ORDER BY calendar_name, day`
	drows, err := s.db.QueryContext(ctx, dq, dargs...)
	if err != nil {
		return nil, err
	}
	defer drows.Close()
	for drows.Next() {
		var cowner, cname, day, label string
		if err := drows.Scan(&cowner, &cname, &day, &label); err != nil {
			return nil, err
		}
		if c, ok := byName[calKey(cowner, cname)]; ok {
			c.Days = append(c.Days, calendarDayInput{Day: day, Label: label})
		}
	}
	if err := drows.Err(); err != nil {
		return nil, err
	}

	// CAL-16's coverage summary, derived rather than stored so it cannot go stale.
	todayStr := calendar.DayOf(time.Now(), s.appLocation())
	for i := range out {
		c := &out[i]
		c.DayCount = len(c.Days)
		if c.DayCount == 0 {
			continue
		}
		last := c.Days[len(c.Days)-1].Day // ORDER BY day ⇒ the newest is last
		lastCopy := last
		c.LastDay = &lastCopy
		if n, ok := daysBetween(todayStr, last); ok {
			nn := n
			c.DaysRemaining = &nn
		}
	}
	return out, nil
}

// daysBetween returns whole days from `from` to `to`, negative when `to` is in
// the past. Both are 'YYYY-MM-DD'; the arithmetic is done in UTC on parsed dates
// so it measures calendar days rather than elapsed hours.
func daysBetween(from, to string) (int, bool) {
	f, err := time.Parse(calendar.DayFormat, from)
	if err != nil {
		return 0, false
	}
	t, err := time.Parse(calendar.DayFormat, to)
	if err != nil {
		return 0, false
	}
	return int(t.Sub(f).Hours() / 24), true
}

// collectCalendarBindings maps calendar name → the LIVE schedule entries naming
// it, in one pass over definition_schedules. Used by the list/get responses and
// CAL-16's dangling-reference detection.
//
// FX-A4: entries owned by a binned definition are excluded — they cannot fire,
// so reporting them as bindings showed dangling references an operator could
// not act on. The DELETE guard is the one consumer that must see them
// (FX2-C1), and calls allCalendarBindings instead.
func collectCalendarBindings(ctx context.Context, database *sql.DB) (map[string][]calendarBinding, error) {
	all, err := allCalendarBindings(ctx, database)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]calendarBinding, len(all))
	for name, bs := range all {
		for _, b := range bs {
			if !b.BinnedOwner {
				out[name] = append(out[name], b)
			}
		}
	}
	return out, nil
}

// allCalendarBindings is collectCalendarBindings WITHOUT the live-owner filter:
// bindings whose owner is in the recycle bin are included and flagged (FX2-C1).
//
// The delete guard needs them because a calendar delete is HARD — no bin, no
// tombstone — while a binned owner is fully recoverable: deleting the calendar
// out from under it leaves the restored definition's entry naming a calendar
// that no longer exists, which evaluates as no suppression, and the job
// silently fires on every holiday it was configured to skip. FX2-Q1 split the
// old blanket ruling (FX-Q9) over exactly this asymmetry.
func allCalendarBindings(ctx context.Context, database *sql.DB) (map[string][]calendarBinding, error) {
	// Filed under the binding's agency and the calendar's name (calKey): the
	// calendar an entry names is its own agency's of that name (I2).
	out := map[string][]calendarBinding{}
	addFlag := func(agencyID, kind, owner, src, sched string, names []string, polarity string, binned bool, uid string, agencies []string) {
		for _, n := range names {
			k := calKey(agencyID, n)
			out[k] = append(out[k], calendarBinding{
				OwnerKind: kind, OwnerName: owner, OwnerSource: src,
				ScheduleName: sched, Polarity: polarity, BinnedOwner: binned,
				OwnerUID: uid, OwnerAgencies: agencies,
			})
		}
	}
	// A first-class schedule is its OWN owner — it has no job/workflow identity to
	// carry, so these bindings never badge (nothing to tell apart).
	add := func(agencyID, kind, owner, src, sched string, names []string, polarity string) {
		addFlag(agencyID, kind, owner, src, sched, names, polarity, false, "", nil)
	}

	// Runtime entries — what actually fires (or would, once a binned owner is
	// restored). Binned-ness is computed as a flag rather than a WHERE filter so
	// the live and delete-guard views cannot drift: one query, and the one rule
	// is the shared binnedOwnerSQL fragment (FX2-F2).
	rows, err := database.QueryContext(ctx, `
		SELECT owner_source, owner_kind, owner_name, name,
		       COALESCE(skip_calendars,''), COALESCE(only_calendars,''),
		       `+binnedOwnerSQL+`,
		       -- R2F-3: the owner's identity + derived agencies, in the same
		       -- select rather than a per-binding lookup.
		       COALESCE(ds.owner_uid,''),
		       -- the owner's agency (a job's since 1400; until I2 its scope's)
		       (SELECT a.name FROM agencies a WHERE a.id = `+scheduleOwnerAgencySQL+`),
		       COALESCE(`+scheduleOwnerAgencySQL+`, '`+agencyid.Global+`')
		  FROM definition_schedules ds
		 WHERE (skip_calendars IS NOT NULL OR only_calendars IS NOT NULL)
		 ORDER BY owner_source, owner_kind, owner_name, name`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var src, kind, owner, sched, skipRaw, onlyRaw, ownerUID, agencyID string
		var binned bool
		var agencies sql.NullString
		if err := rows.Scan(&src, &kind, &owner, &sched, &skipRaw, &onlyRaw, &binned, &ownerUID, &agencies, &agencyID); err != nil {
			rows.Close()
			return nil, err
		}
		ag := splitAgencies(agencies)
		addFlag(agencyID, kind, owner, src, sched, calendar.ParseNames(skipRaw), "skip", binned, ownerUID, ag)
		addFlag(agencyID, kind, owner, src, sched, calendar.ParseNames(onlyRaw), "only", binned, ownerUID, ag)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// A job's and a workflow's OWN calendars (2.5.3, CA-30): Forbid as skip and
	// Allow as only, so the delete guard and CAL-27 (a global calendar is never
	// kept to) count them as an entry's. Of the definition's agency.
	for _, d := range []struct{ kind, q string }{
		{"job", `SELECT j.source, j.name, COALESCE(j.uid, ''), j.deleted_at IS NOT NULL,
		                COALESCE(j.forbid_calendars, ''), COALESCE(j.allow_calendars, ''),
		                COALESCE(` + agencyid.JobSQL("j") + `, '` + agencyid.Global + `')
		           FROM jobs j WHERE j.forbid_calendars IS NOT NULL OR j.allow_calendars IS NOT NULL`},
		{"workflow", `SELECT w.source, w.name, COALESCE(w.uid, ''), w.deleted_at IS NOT NULL,
		                COALESCE(w.forbid_calendars, ''), COALESCE(w.allow_calendars, ''),
		                COALESCE(` + agencyid.WorkflowSQL + `, '` + agencyid.Global + `')
		           FROM workflows w WHERE w.forbid_calendars IS NOT NULL OR w.allow_calendars IS NOT NULL`},
	} {
		drows, err := database.QueryContext(ctx, d.q)
		if err != nil {
			return nil, err
		}
		for drows.Next() {
			var src, name, uid, forbidRaw, allowRaw, agencyID string
			var binned bool
			if err := drows.Scan(&src, &name, &uid, &binned, &forbidRaw, &allowRaw, &agencyID); err != nil {
				drows.Close()
				return nil, err
			}
			for _, pl := range []struct {
				polarity string
				names    []string
			}{{"skip", calendar.ParseNames(forbidRaw)}, {"only", calendar.ParseNames(allowRaw)}} {
				polarity := pl.polarity
				for _, n := range pl.names {
					k := calKey(agencyID, n)
					out[k] = append(out[k], calendarBinding{
						OwnerKind: d.kind, OwnerName: name, OwnerSource: src, Polarity: polarity,
						BinnedOwner: binned, OwnerUID: uid, Level: "definition",
					})
				}
			}
		}
		if err := drows.Err(); err != nil {
			drows.Close()
			return nil, err
		}
		drows.Close()
	}

	// FIRST-CLASS schedules — a reusable policy object that no job references YET
	// is still a binding. Omitting these would let a calendar be deleted (or
	// promoted to global) out from under a schedule that names it, and the damage
	// would only appear when somebody bound the ref to a job.
	srows, err := database.QueryContext(ctx, `
		SELECT source, name, COALESCE(skip_calendars,''), COALESCE(only_calendars,''), owner_agency
		  FROM schedules
		 WHERE skip_calendars IS NOT NULL OR only_calendars IS NOT NULL
		 ORDER BY source, name`)
	if err != nil {
		return nil, err
	}
	defer srows.Close()
	for srows.Next() {
		var src, name, skipRaw, onlyRaw, agencyID string
		if err := srows.Scan(&src, &name, &skipRaw, &onlyRaw, &agencyID); err != nil {
			return nil, err
		}
		add(agencyID, "schedule", name, src, name, calendar.ParseNames(skipRaw), "skip")
		add(agencyID, "schedule", name, src, name, calendar.ParseNames(onlyRaw), "only")
	}
	return out, srows.Err()
}

// calendarUsedAsOnly returns a validation message if the named calendar is bound
// into any entry's `only` role (CAL-27's first refusal).
//
// FX2-C1 — this is a VALIDATION guard, not a runtime gate, so like the delete
// guard it judges on ALL bindings including recycle-binned owners. The state it
// refuses is unfireable by construction: a global calendar is unioned into every
// entry's skip set, so an entry that also names it as `only` has every day
// either vetoed by the global tier or suppressed by the only-rule — the job
// never fires again. Judging on live bindings alone let an operator reach that
// state by binning the sole referrer first, and the damage appeared silently on
// its restore. Binned bindings are annotated so the refusal is actionable.
func (s *Server) calendarUsedAsOnly(ctx context.Context, owner, name string) (string, error) {
	bindings, err := allCalendarBindings(ctx, s.db)
	if err != nil {
		return "", err
	}
	return onlyBindingReason(bindings, owner, name, true), nil
}

// normalizeCalendarDays validates, de-duplicates and sorts a day list.
func normalizeCalendarDays(in []calendarDayInput) ([]calendarDayInput, string) {
	seen := map[string]bool{}
	out := make([]calendarDayInput, 0, len(in))
	for _, d := range in {
		day := strings.TrimSpace(d.Day)
		if !calendar.ValidDay(day) {
			return nil, "invalid day " + strconv.Quote(d.Day) + " (want a real YYYY-MM-DD date)"
		}
		if seen[day] {
			continue // a repeated date is the same fact twice, not an error
		}
		seen[day] = true
		out = append(out, calendarDayInput{Day: day, Label: strings.TrimSpace(d.Label)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day < out[j].Day })
	return out, ""
}

func writeCalendarDays(ctx context.Context, tx *sql.Tx, owner, name string, days []calendarDayInput) error {
	for _, d := range days {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO calendar_days(calendar_owner, calendar_source, calendar_name, day, label)
			VALUES(?, 'cronomicon', ?, ?, ?)`, owner, name, d.Day, nullStrIf(d.Label)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) writeCalendar(w http.ResponseWriter, r *http.Request, owner, name string, status int) {
	s.writeAnnotatedCalendar(w, r, owner, name, status)
}

func (s *Server) auditCalendar(r *http.Request, agency, actor, action, target, summary string) {
	_ = workflow.InsertChangeLog(r.Context(), s.db, agency, actor, "Calendars", action, target, summary)
	_ = workflow.EmitActivity(r.Context(), s.db, workflow.ActivityParams{
		AgencyID: agency, Kind: "config", Actor: actor, Category: "Calendars", Action: action, Target: target, Summary: summary,
	})
}
