package api_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// The agency switcher's choices and defaults (2.4.4 S4): GET /me/context and
// PUT /me/preferences, each step of the rule.
type myContext struct {
	Choices []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Kind string `json:"kind"`
	} `json:"choices"`
	StoredDefault    *string `json:"storedDefault"`
	EffectiveDefault string  `json:"effectiveDefault"`
	WorkingAgency    string  `json:"workingAgency"`
	CanOverview      bool    `json:"canOverview"`
	Clock            string  `json:"clock"`
}

func (c myContext) ids() string {
	var out []string
	for _, ch := range c.Choices {
		out = append(out, ch.ID)
	}
	return strings.Join(out, ",")
}

func readContext(t *testing.T, h http.Handler, groups string) myContext {
	t.Helper()
	rec := gateReq(t, h, http.MethodGet, "/api/v1/me/context", groups, "")
	var c myContext
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &c) != nil {
		t.Fatalf("GET /me/context as %s = %d %s", groups, rec.Code, rec.Body)
	}
	return c
}

func TestSwitcherWhereEachKindOfPersonStarts(t *testing.T) {
	h, _ := gateServer(t)
	for _, c := range []struct {
		who, groups, choices, effective, working string
		overview                                 bool
	}{
		// A global administrator: the overview with two agencies, the first by
		// name for the lists, as Global runs nothing (2.5.3 CA-13; was Global,
		// SW-6).
		{"root", gRoot, "overview,global,ag:FIN,ag:TAX", "overview", "ag:FIN", true},
		// A viewer of every agency, the operations team: the overview (SW-13),
		// with the first agency for the lists, as Global runs nothing (2.5.3
		// question 216; was Global).
		{"all-viewer", gAllViewer, "overview,global,ag:FIN,ag:TAX", "overview", "ag:FIN", true},
		// One agency's people: their agency, and Global to read (SW-5).
		{"fin-admin", gFinAdmin, "ag:FIN", "ag:FIN", "ag:FIN", false},
		{"fin-viewer", gFinViewer, "ag:FIN", "ag:FIN", "ag:FIN", false},
		// Two agencies' people: the first by name (SW-2).
		{"fin+tax admin", gFinAdmin + "," + gTaxAdmin, "ag:FIN,ag:TAX", "ag:FIN", "ag:FIN", false},
		// Nobody's: Global only (SW-7).
		{"no grant", "nobody-group", "global", "global", "global", false},
	} {
		got := readContext(t, h, c.groups)
		if got.ids() != c.choices || got.EffectiveDefault != c.effective || got.WorkingAgency != c.working ||
			got.CanOverview != c.overview || got.StoredDefault != nil {
			t.Errorf("%s: choices %s, starts %s, works in %s, overview %v, stored %v; want %s, %s, %s, %v, none",
				c.who, got.ids(), got.EffectiveDefault, got.WorkingAgency, got.CanOverview, got.StoredDefault,
				c.choices, c.effective, c.working, c.overview)
		}
	}
}

// The first agency by name ignores case: "alpha-tax" comes before "FIN".
func TestSwitcherTheFirstAgencyByNameIgnoresCase(t *testing.T) {
	h, pool := gateServer(t)
	mustExec(t, pool)(`UPDATE agencies SET name = 'alpha-tax' WHERE id = 'ag:TAX'`)
	got := readContext(t, h, gFinAdmin+","+gTaxAdmin)
	if got.EffectiveDefault != "ag:TAX" || got.ids() != "ag:TAX,ag:FIN" {
		t.Errorf("with TAX named alpha-tax: starts %s, choices %s; want ag:TAX, global,ag:TAX,ag:FIN", got.EffectiveDefault, got.ids())
	}
}

func TestSwitcherAPersonChoosesTheirOwnDefault(t *testing.T) {
	h, pool := gateServer(t)
	finTax := gFinAdmin + "," + gTaxAdmin
	put := func(groups, body string) (int, string) {
		t.Helper()
		rec := gateReq(t, h, http.MethodPut, "/api/v1/me/preferences", groups, body)
		return rec.Code, rec.Body.String()
	}
	// Their own choice is where they start.
	if c, b := put(finTax, `{"defaultAgencyId":"ag:TAX"}`); c != http.StatusOK || !strings.Contains(b, `"effectiveDefault":"ag:TAX"`) {
		t.Fatalf("choosing TAX = %d %s", c, b)
	}
	if got := readContext(t, h, finTax); got.EffectiveDefault != "ag:TAX" || got.StoredDefault == nil || *got.StoredDefault != "ag:TAX" {
		t.Errorf("after choosing TAX: starts %s, stored %v", got.EffectiveDefault, got.StoredDefault)
	}
	// Cleared, the rule again.
	if c, b := put(finTax, `{"defaultAgencyId":null}`); c != http.StatusOK || !strings.Contains(b, `"effectiveDefault":"ag:FIN"`) {
		t.Fatalf("clearing = %d %s", c, b)
	}
	// Not theirs, not there, or the overview for one who may not see it: one
	// answer, 422.
	for _, body := range []string{`{"defaultAgencyId":"ag:TAX"}`, `{"defaultAgencyId":"ag:NOPE"}`, `{"defaultAgencyId":"overview"}`} {
		if c, b := put(gFinAdmin, body); c != http.StatusUnprocessableEntity || !strings.Contains(b, `"invalid_default_agency"`) ||
			strings.Contains(b, "NOPE") || strings.Contains(b, "TAX") {
			t.Errorf("FIN's admin choosing %s = %d %s, want 422 invalid_default_agency, naming nothing", body, c, b)
		}
	}
	// A global administrator may store the overview, with the first agency for
	// the lists (CA-13), or Global, which they still may choose (CA-12).
	if c, b := put(gRoot, `{"defaultAgencyId":"overview"}`); c != http.StatusOK ||
		!strings.Contains(b, `"effectiveDefault":"overview"`) || !strings.Contains(b, `"workingAgency":"ag:FIN"`) {
		t.Errorf("root choosing the overview = %d %s", c, b)
	}
	// A default the person has lost access to is ignored, not removed.
	mustExec(t, pool)(`INSERT INTO user_preferences (email, default_agency, updated_at) VALUES ('fin-admins@example.com', 'ag:TAX', 't')`)
	if got := readContext(t, h, gFinAdmin); got.EffectiveDefault != "ag:FIN" || got.StoredDefault == nil || *got.StoredDefault != "ag:TAX" {
		t.Errorf("a stored default no longer theirs: starts %s, stored %v; want ag:FIN, ag:TAX kept", got.EffectiveDefault, got.StoredDefault)
	}
}

// 2.5.3 CA-13: with one agency a global administrator starts in it; with none
// (before the first, CA-16), on the overview, with Global for the lists.
func TestSwitcherAGlobalAdministratorStartsWhereTheWorkIs(t *testing.T) {
	h, pool := gateServer(t)
	if c, b := gateReq(t, h, http.MethodPut, "/api/v1/me/preferences", gRoot, `{"defaultAgencyId":"global"}`).Code, ""; c != http.StatusOK {
		t.Fatalf("root storing Global = %d %s", c, b)
	}
	if got := readContext(t, h, gRoot); got.EffectiveDefault != "global" || got.WorkingAgency != "global" {
		t.Errorf("root with Global stored: starts %s, works in %s; want global, global", got.EffectiveDefault, got.WorkingAgency)
	}
	mustExec(t, pool)(`DELETE FROM user_preferences`)
	dropAgency(t, pool, "ag:TAX")
	if got := readContext(t, h, gRoot); got.EffectiveDefault != "ag:FIN" || got.WorkingAgency != "ag:FIN" ||
		got.ids() != "overview,global,ag:FIN" {
		t.Errorf("root with one agency: starts %s, works in %s, choices %s; want ag:FIN, ag:FIN, overview,global,ag:FIN",
			got.EffectiveDefault, got.WorkingAgency, got.ids())
	}
	dropAgency(t, pool, "ag:FIN")
	if got := readContext(t, h, gRoot); got.EffectiveDefault != "overview" || got.WorkingAgency != "global" {
		t.Errorf("root with no agency: starts %s, works in %s; want overview, global", got.EffectiveDefault, got.WorkingAgency)
	}
}

// dropAgency deletes a gate fixture's agency with what the fixture gave it.
func dropAgency(t *testing.T, pool *sql.DB, agency string) {
	t.Helper()
	exec := mustExec(t, pool)
	exec(`DELETE FROM scopes WHERE id IN (SELECT scope_id FROM scope_agencies WHERE agency_id = ?)`, agency)
	exec(`DELETE FROM access_grants WHERE agency_id = ?`, agency)
	exec(`DELETE FROM agency_groups WHERE agency_id = ?`, agency)
	exec(`DELETE FROM git_repos WHERE agency_id = ?`, agency)
	exec(`DELETE FROM agencies WHERE id = ?`, agency)
}

// 2.7.2 (UN-3): a person's clock is theirs, saved beside their default agency
// and on its own: a field left out of the save is kept, null clears one, a
// body that names neither is refused (it used to clear the default), and a
// clock is "24h" or "12h". GET /me/context answers "24h" until one is chosen.
func TestAPersonsClockAndDefaultAreSavedApart(t *testing.T) {
	h, _ := gateServer(t)
	finTax := gFinAdmin + "," + gTaxAdmin
	put := func(body string) (int, string) {
		t.Helper()
		rec := gateReq(t, h, http.MethodPut, "/api/v1/me/preferences", finTax, body)
		return rec.Code, rec.Body.String()
	}
	if got := readContext(t, h, finTax); got.Clock != "24h" {
		t.Errorf("before any choice: clock %q, want 24h", got.Clock)
	}
	if c, b := put(`{"defaultAgencyId":"ag:TAX"}`); c != http.StatusOK {
		t.Fatalf("choosing TAX = %d %s", c, b)
	}
	// The clock alone: the default stays.
	if c, b := put(`{"clock":"12h"}`); c != http.StatusOK || !strings.Contains(b, `"clock":"12h"`) {
		t.Fatalf("choosing 12h = %d %s", c, b)
	}
	if got := readContext(t, h, finTax); got.Clock != "12h" || got.StoredDefault == nil || *got.StoredDefault != "ag:TAX" {
		t.Errorf("after the clock alone: clock %q, stored default %v; want 12h and ag:TAX kept", got.Clock, got.StoredDefault)
	}
	// The default alone: the clock stays.
	if c, b := put(`{"defaultAgencyId":null}`); c != http.StatusOK {
		t.Fatalf("clearing the default = %d %s", c, b)
	}
	if got := readContext(t, h, finTax); got.Clock != "12h" || got.StoredDefault != nil {
		t.Errorf("after clearing the default: clock %q, stored default %v; want 12h kept and none", got.Clock, got.StoredDefault)
	}
	// null clears the clock: the default 24h again.
	if c, b := put(`{"clock":null}`); c != http.StatusOK || !strings.Contains(b, `"clock":"24h"`) {
		t.Errorf("clearing the clock = %d %s, want 200 and 24h", c, b)
	}
	// Both set before the refusals, so a refusal that wrote anything shows.
	if c, b := put(`{"defaultAgencyId":"ag:TAX","clock":"12h"}`); c != http.StatusOK {
		t.Fatalf("setting both = %d %s", c, b)
	}
	for _, tc := range []struct {
		body, code string
	}{
		{`{}`, "validation_failed"},                                               // names nothing (it used to clear the default)
		{`{"other":1}`, "validation_failed"},                                      // only fields the save does not know
		{`{"clock":"24"}`, "invalid_clock"},                                       // not one of the two
		{`{"clock":"auto"}`, "invalid_clock"},                                     // there is no automatic clock (UN-Q17's answer)
		{`{"clock":12}`, "invalid_json"},                                          // not a string
		{`{"defaultAgencyId":["x"]}`, "invalid_json"},                             // not a string
		{`{"clock":""}`, "invalid_clock"},                                         // empty is not null for the clock
		{`{"defaultAgencyId":"ag:FIN","clock":"bad"}`, "invalid_clock"},           // one bad field: nothing is written
		{`{"defaultAgencyId":"ag:NOPE","clock":"24h"}`, "invalid_default_agency"}, // the other way round
		{`[]`, "invalid_json"},                                                    // not an object
		{`null`, "invalid_json"},
	} {
		if c, b := put(tc.body); c != http.StatusUnprocessableEntity || !strings.Contains(b, `"`+tc.code+`"`) {
			t.Errorf("%s = %d %s, want 422 %s", tc.body, c, b, tc.code)
		}
	}
	// Each refusal changed nothing.
	if got := readContext(t, h, finTax); got.Clock != "12h" || got.StoredDefault == nil || *got.StoredDefault != "ag:TAX" {
		t.Errorf("after the refusals: clock %q, stored default %v; want 12h and ag:TAX, as set", got.Clock, got.StoredDefault)
	}
	// An empty default still clears it, as before 2.7.2.
	if c, b := put(`{"defaultAgencyId":""}`); c != http.StatusOK {
		t.Errorf("an empty default = %d %s, want 200", c, b)
	}
	if got := readContext(t, h, finTax); got.StoredDefault != nil || got.Clock != "12h" {
		t.Errorf("after an empty default: stored %v, clock %q; want none and 12h kept", got.StoredDefault, got.Clock)
	}
	// A clock saved by someone with no stored row yet creates it with no default.
	if c, _ := gateReq(t, h, http.MethodPut, "/api/v1/me/preferences", gFinAdmin, `{"clock":"12h"}`).Code, ""; c != http.StatusOK {
		t.Fatalf("a first save of the clock alone = %d", c)
	}
	if got := readContext(t, h, gFinAdmin); got.Clock != "12h" || got.StoredDefault != nil || got.EffectiveDefault != "ag:FIN" {
		t.Errorf("first save of the clock: clock %q, stored %v, starts %s; want 12h, none, ag:FIN", got.Clock, got.StoredDefault, got.EffectiveDefault)
	}
}
