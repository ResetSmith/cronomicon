package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// The agency switcher's choices and defaults (2.4.4 S4; plan-2.4.4 §3, SW-2,
// SW-5, SW-6, SW-7, SW-9, SW-13).
//
//	GET /api/v1/me/context      → where the caller may work, and where they start
//	PUT /api/v1/me/preferences  → the caller's own default (clsSelf)

// overviewChoice is the Operations overview's id among the choices: a page,
// not an agency (SW-12).
const overviewChoice = "overview"

type agencyChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"` // overview | agency
}

type myAgencyContext struct {
	Choices          []agencyChoice `json:"choices"`
	StoredDefault    *string        `json:"storedDefault"`
	EffectiveDefault string         `json:"effectiveDefault"`
	WorkingAgency    string         `json:"workingAgency"`
	CanOverview      bool           `json:"canOverview"`
	// GlobalName is the built-in agency's name now (2.5.2 GR), for everyone:
	// an agency's people do not read Global's rows, but they see its name.
	GlobalName string `json:"globalName"`
	// Clock is how the caller reads times (2.7.2 UN-3): "24h" or "12h",
	// "24h" when they have not chosen (user_preferences.clock NULL).
	Clock string `json:"clock"`
}

// The clock's values (2.7.2 UN-3); clockDefault is a person's who never chose.
const (
	clock24h     = "24h"
	clock12h     = "12h"
	clockDefault = clock24h
)

func (s *Server) mountMeContext(mux *http.ServeMux) {
	mux.Handle("GET /api/v1/me/context", s.auth.RequireSession(http.HandlerFunc(s.getMyAgencyContext)))
	mux.Handle("PUT /api/v1/me/preferences",
		s.auth.RequireSession(s.auth.RequireCSRF(http.HandlerFunc(s.putMyPreferences))))
}

// canSeeOverview reports whether the caller may open the Operations overview:
// a grant that reaches every agency (a global administrator's has one).
func canSeeOverview(id auth.Identity) bool {
	everywhere, _ := id.AgenciesRead()
	return everywhere
}

// agencyChoices is what the caller may switch to: the overview first for those
// who may see it, then Global, then the agencies they may read, by name and
// ignoring case.
func (s *Server) agencyChoices(ctx context.Context, id auth.Identity) ([]agencyChoice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name FROM agencies`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var agencies []agencyChoice
	globalName := agencyid.GlobalName
	for rows.Next() {
		var c agencyChoice
		if err := rows.Scan(&c.ID, &c.Name); err != nil {
			return nil, err
		}
		if c.ID == agencyid.Global {
			globalName = c.Name
			continue
		}
		if id.ReadsAgency(c.ID) {
			c.Kind = "agency"
			agencies = append(agencies, c)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(agencies, func(i, j int) bool {
		a, b := strings.ToLower(agencies[i].Name), strings.ToLower(agencies[j].Name)
		if a != b {
			return a < b
		}
		return agencies[i].ID < agencies[j].ID
	})
	out := []agencyChoice{}
	if canSeeOverview(id) {
		out = append(out, agencyChoice{ID: overviewChoice, Name: "All agencies", Kind: "overview"})
	}
	// Global is a choice for those who read it (2.5.0 C2, question 77), and
	// the one choice of someone who holds no grant at all, so that the shell
	// has an agency to work in (its lists are empty to them).
	if id.ReadsAgency(agencyid.Global) || len(agencies) == 0 {
		out = append(out, agencyChoice{ID: agencyid.Global, Name: globalName, Kind: "agency"})
	}
	return append(out, agencies...), nil
}

// ordinaryAgencies is the choices that are agencies other than Global, in
// agencyChoices' order (by name).
func ordinaryAgencies(choices []agencyChoice) []string {
	var out []string
	for _, c := range choices {
		if c.Kind == "agency" && c.ID != agencyid.Global {
			out = append(out, c.ID)
		}
	}
	return out
}

// workingAgencyFor is the rule for the agency the lists start in, without the
// stored default and without the overview: for a global administrator, and
// for a reader of every agency (2.5.3 question 216), the first ordinary agency
// by name, as Global runs nothing (CA-13), else Global (before the first
// agency exists); else the first, by name, of the agencies the caller holds a
// grant on; else Global. choices is agencyChoices' answer (sorted by name).
func workingAgencyFor(id auth.Identity, choices []agencyChoice) string {
	if id.GlobalAdmin(auth.PermConfigureApp) || canSeeOverview(id) {
		if ordinary := ordinaryAgencies(choices); len(ordinary) > 0 {
			return ordinary[0]
		}
		return agencyid.Global
	}
	_, held := id.AgenciesRead()
	heldSet := map[string]bool{}
	for _, a := range held {
		heldSet[a] = true
	}
	for _, c := range choices {
		if c.Kind == "agency" && heldSet[c.ID] {
			return c.ID
		}
	}
	return agencyid.Global
}

// myAgencyContextFor is GET /me/context's answer for the caller.
func (s *Server) myAgencyContextFor(ctx context.Context, id auth.Identity) (myAgencyContext, error) {
	choices, err := s.agencyChoices(ctx, id)
	if err != nil {
		return myAgencyContext{}, err
	}
	out := myAgencyContext{Choices: choices, CanOverview: canSeeOverview(id), GlobalName: agencyid.CurrentGlobalName(ctx, s.db)}
	var stored, clock sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT default_agency, clock FROM user_preferences WHERE email = ?`, prefKey(id)).Scan(&stored, &clock)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return myAgencyContext{}, err
	}
	out.Clock = clockDefault
	if clock.Valid && clock.String != "" {
		out.Clock = clock.String
	}
	if stored.Valid && stored.String != "" {
		v := stored.String
		out.StoredDefault = &v
	}
	working := workingAgencyFor(id, choices)
	switch {
	case out.StoredDefault != nil && isChoice(choices, *out.StoredDefault):
		out.EffectiveDefault = *out.StoredDefault
	// A global administrator, and a reader of every agency (question 216),
	// starts where the work is (2.5.3 CA-13): in the one agency there is, else
	// on the overview (which holds the first-agency card while there is none,
	// CA-16).
	case (id.GlobalAdmin(auth.PermConfigureApp) || out.CanOverview) && len(ordinaryAgencies(choices)) == 1:
		out.EffectiveDefault = ordinaryAgencies(choices)[0]
	case out.CanOverview:
		out.EffectiveDefault = overviewChoice
	default:
		out.EffectiveDefault = working
	}
	out.WorkingAgency = out.EffectiveDefault
	if out.WorkingAgency == overviewChoice {
		out.WorkingAgency = working
	}
	return out, nil
}

func isChoice(choices []agencyChoice, id string) bool {
	for _, c := range choices {
		if c.ID == id {
			return true
		}
	}
	return false
}

// prefKey is the key of the caller's row in user_preferences: their sign-in's
// email, as recent_logins keys it, in lower case.
func prefKey(id auth.Identity) string { return strings.ToLower(strings.TrimSpace(id.Email)) }

func (s *Server) getMyAgencyContext(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	out, err := s.myAgencyContextFor(r.Context(), id)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) putMyPreferences(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok || prefKey(id) == "" {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	// 2.7.2 (UN-3): two choices now, each saved on its own. A field left out is
	// KEPT, a field sent as null is cleared, and a body that names neither is
	// refused. Decoded ONCE into raw fields, since a plain *string cannot tell
	// a missing key from null (before 2.7.2 a body without defaultAgencyId,
	// {} included, cleared the default). Other keys are ignored, as before.
	var in map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in == nil {
		msg := "the body must be a JSON object"
		if err != nil {
			msg = err.Error()
		}
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", msg)
		return
	}
	rawDefault, hasDefault := in["defaultAgencyId"]
	rawClock, hasClock := in["clock"]
	if !hasDefault && !hasClock {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed",
			"name defaultAgencyId or clock: a field left out is kept, and null clears one")
		return
	}
	// optString reads a present field: null is nil.
	optString := func(raw json.RawMessage, field string) (*string, bool) {
		var v *string
		if err := json.Unmarshal(raw, &v); err != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", field+" must be a string or null")
			return nil, false
		}
		return v, true
	}
	set := []string{}
	args := []any{}
	if hasDefault {
		want, ok := optString(rawDefault, "defaultAgencyId")
		if !ok {
			return
		}
		// An empty default clears it, as it always has (the switcher's "use
		// the rule" sends null; an older client may send "").
		if want != nil && strings.TrimSpace(*want) == "" {
			want = nil
		}
		var stored any
		if want != nil {
			choice := strings.TrimSpace(*want)
			choices, err := s.agencyChoices(r.Context(), id)
			if err != nil {
				httpx.Fail500(w, s.log, "db_error", err)
				return
			}
			// One answer whether the agency is not there or not the caller's.
			if !isChoice(choices, choice) {
				httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_default_agency",
					"that is not an agency you can start in")
				return
			}
			stored = choice
		}
		set = append(set, "default_agency")
		args = append(args, stored)
	}
	if hasClock {
		want, ok := optString(rawClock, "clock")
		if !ok {
			return
		}
		var stored any
		if want != nil {
			if *want != clock24h && *want != clock12h {
				httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_clock", `clock must be "24h" or "12h", or null for the default`)
				return
			}
			stored = *want
		}
		set = append(set, "clock")
		args = append(args, stored)
	}
	// Insert with the named columns (the others NULL: their defaults), or
	// update the named columns only.
	cols := strings.Join(set, ", ")
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(set)), ", ")
	updates := make([]string, 0, len(set)+1)
	for _, c := range set {
		updates = append(updates, c+" = excluded."+c)
	}
	updates = append(updates, "updated_at = excluded.updated_at")
	//nolint:gosec // the column names are two literals above
	q := `INSERT INTO user_preferences (email, ` + cols + `, updated_at) VALUES (?, ` + marks + `, ?)
		ON CONFLICT(email) DO UPDATE SET ` + strings.Join(updates, ", ")
	qargs := append(append([]any{prefKey(id)}, args...), timetext.Now())
	if _, err := s.db.ExecContext(r.Context(), q, qargs...); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	out, err := s.myAgencyContextFor(r.Context(), id)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}
