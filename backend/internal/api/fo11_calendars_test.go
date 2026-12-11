package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// 2.5.9 FO-11: a freeze calendar is Manage freezes's and an ordinary one
// compose's, on the calendar's agency, before AND after a change; the
// catalogue's freezes and the installation freeze are Manage freezes's on
// every agency. Walked with each permission alone: FIN's freezer (Manage
// freezes, nothing else) and FIN's composer (compose, nothing else); a
// conversion needs both (FIN's administrator holds both).
func TestFO11_EachCalendarKindIsItsPermissions(t *testing.T) {
	f := newCatalogueFixture(t)
	code := func(agency, who, method, path, body string) int {
		t.Helper()
		return f.in(agency, who, method, path, body).Code
	}
	mk := func(who, name string, freeze bool) int {
		g := "false"
		if freeze {
			g = "true"
		}
		return code("ag:FIN", who, http.MethodPost, "/api/v1/calendars",
			`{"name":"`+name+`","ownerAgency":"ag:FIN","global":`+g+`,"days":[{"day":"2026-12-25"}]}`)
	}
	// Create.
	if c := mk(gFinComposer, "fz-by-composer", true); c != http.StatusForbidden {
		t.Errorf("a composer creating a freeze = %d", c)
	}
	if c := mk(gFinFreezer, "ord-by-freezer", false); c != http.StatusForbidden {
		t.Errorf("a freezer creating an ordinary calendar = %d", c)
	}
	if c := mk(gFinFreezer, "fz", true); c != http.StatusCreated {
		t.Fatalf("a freezer creating a freeze = %d", c)
	}
	if c := mk(gFinComposer, "ord", false); c != http.StatusCreated {
		t.Fatalf("a composer creating an ordinary calendar = %d", c)
	}
	// Days and delete: the stored kind's.
	days := `{"days":[{"day":"2026-12-26"}]}`
	for _, c := range []struct {
		who, name string
		want      int
	}{{gFinComposer, "fz", 403}, {gFinFreezer, "fz", 200}, {gFinFreezer, "ord", 403}, {gFinComposer, "ord", 200}} {
		if got := code("ag:FIN", c.who, http.MethodPut, "/api/v1/calendars/"+c.name+"/days?agencyId=ag:FIN", days); got != c.want {
			t.Errorf("%s replacing %s's days = %d, want %d", c.who, c.name, got, c.want)
		}
	}
	// A conversion, both ways, needs both: neither alone, FIN's administrator yes.
	upd := func(who, name string, freeze bool) int {
		g := "false"
		if freeze {
			g = "true"
		}
		return code("ag:FIN", who, http.MethodPut, "/api/v1/calendars/"+name+"?agencyId=ag:FIN", `{"description":"x","global":`+g+`}`)
	}
	for _, who := range []string{gFinComposer, gFinFreezer} {
		if c := upd(who, "ord", true); c != http.StatusForbidden {
			t.Errorf("%s making an ordinary calendar a freeze = %d", who, c)
		}
		if c := upd(who, "fz", false); c != http.StatusForbidden {
			t.Errorf("%s lifting a freeze calendar into an ordinary one = %d", who, c)
		}
	}
	if c := upd(gFinFreezer, "fz", true); c != http.StatusOK {
		t.Errorf("a freezer editing a freeze, still a freeze = %d", c)
	}
	if c := upd(gFinAdmin, "ord", true); c != http.StatusOK {
		t.Errorf("FIN's administrator making it a freeze = %d", c)
	}
	if c := upd(gFinAdmin, "ord", false); c != http.StatusOK {
		t.Errorf("FIN's administrator lifting it = %d", c)
	}
	// The flags say the same.
	var list struct {
		Items []struct {
			Name      string `json:"name"`
			CanEdit   bool   `json:"canEdit"`
			CanDelete bool   `json:"canDelete"`
			CanManage bool   `json:"canManage"`
		} `json:"items"`
	}
	for who, want := range map[string]map[string][3]bool{
		gFinFreezer:  {"fz": {true, true, true}, "ord": {false, false, true}},
		gFinComposer: {"fz": {false, false, false}, "ord": {true, true, false}},
	} {
		rec := f.in("ag:FIN", who, http.MethodGet, "/api/v1/calendars", "")
		_ = json.Unmarshal(rec.Body.Bytes(), &list)
		for _, it := range list.Items {
			if w, ok := want[it.Name]; ok && ([3]bool{it.CanEdit, it.CanDelete, it.CanManage} != w) {
				t.Errorf("%s's flags on %s: edit %v delete %v manage %v, want %v", who, it.Name, it.CanEdit, it.CanDelete, it.CanManage, w)
			}
		}
	}

	// The catalogue: read by a freezer; a catalogue freeze added, its copy's
	// update that turns it into a freeze, detached, pushed.
	if c := code("ag:FIN", gFinFreezer, http.MethodGet, "/api/v1/calendars/catalogue", ""); c != http.StatusOK {
		t.Errorf("a freezer reading the catalogue = %d", c)
	}
	uidFreeze := f.catalogue("central-freeze", "2026-12-24")
	if c := code("", gRoot, http.MethodPut, "/api/v1/calendars/central-freeze?agencyId=global", `{"global":true}`); c != http.StatusOK {
		t.Fatalf("making the catalogue calendar a freeze = %d", c)
	}
	add := func(who, uid, name string) int {
		return code("ag:FIN", who, http.MethodPost, "/api/v1/calendars/from-central", `{"catalogueUid":"`+uid+`","name":"`+name+`"}`)
	}
	if c := add(gFinComposer, uidFreeze, "cf-composer"); c != http.StatusForbidden {
		t.Errorf("a composer adding a catalogue freeze = %d", c)
	}
	if c := add(gFinFreezer, uidFreeze, "cf"); c != http.StatusCreated {
		t.Fatalf("a freezer adding a catalogue freeze = %d", c)
	}
	if c := code("ag:FIN", gFinComposer, http.MethodPost, "/api/v1/calendars/cf/detach?agencyId=ag:FIN", ""); c != http.StatusForbidden {
		t.Errorf("a composer detaching a freeze copy = %d", c)
	}
	if c := code("ag:FIN", gFinComposer, http.MethodPut, "/api/v1/calendars/cf/update-mode?agencyId=ag:FIN", `{"updateMode":"auto"}`); c != http.StatusForbidden {
		t.Errorf("a composer setting a freeze copy's updates = %d", c)
	}
	// An ordinary catalogue calendar whose copy an update would make a freeze.
	uidOrd := f.catalogue("central-ord", "2026-12-24")
	if c := add(gFinComposer, uidOrd, "co"); c != http.StatusCreated {
		t.Fatalf("a composer adding an ordinary catalogue calendar = %d", c)
	}
	if c := code("", gRoot, http.MethodPut, "/api/v1/calendars/central-ord?agencyId=global", `{"global":true}`); c != http.StatusOK {
		t.Fatalf("the catalogue calendar made a freeze = %d", c)
	}
	if c := code("ag:FIN", gFinComposer, http.MethodPost, "/api/v1/calendars/co/update?agencyId=ag:FIN", ""); c != http.StatusForbidden {
		t.Errorf("a composer taking an update that makes the copy a freeze = %d", c)
	}
	if c := code("ag:FIN", gFinComposer, http.MethodPut, "/api/v1/calendars/co/update-mode?agencyId=ag:FIN", `{"updateMode":"auto"}`); c != http.StatusForbidden {
		t.Errorf("a composer setting auto, which applies the freeze at once = %d", c)
	}
	if c := code("ag:FIN", gFinAdmin, http.MethodPost, "/api/v1/calendars/co/update?agencyId=ag:FIN", ""); c != http.StatusOK {
		t.Errorf("FIN's administrator taking it = %d", c)
	}
	// Push: a global administrator of the kinds written.
	if c := code("", gAllComposer, http.MethodPost, "/api/v1/calendars/catalogue/"+uidFreeze+"/push", `{"agencyIds":["ag:FIN"]}`); c != http.StatusForbidden {
		t.Errorf("compose on every agency pushing a freeze = %d", c)
	}
	if c := code("", gAllFreezer, http.MethodPost, "/api/v1/calendars/catalogue/"+uidFreeze+"/push", `{"agencyIds":["ag:FIN"]}`); c != http.StatusOK {
		t.Errorf("Manage freezes on every agency pushing a freeze = %d", c)
	}
	// Editing the catalogue freeze is a global holder of Manage freezes's.
	if c := code("", gAllComposer, http.MethodPut, "/api/v1/calendars/central-freeze/days?agencyId=global", `{"days":[{"day":"2026-12-24"}]}`); c != http.StatusForbidden {
		t.Errorf("compose on every agency changing a catalogue freeze's days = %d", c)
	}

	// The installation freeze.
	for who, want := range map[string]int{gAllFreezer: 200, gRoot: 200, gAllNoFreezes: 403, gFinFreezer: 403, gFinAdmin: 403} {
		if c := code("", who, http.MethodPut, "/api/v1/settings/freeze", `{"on":false}`); c != want {
			t.Errorf("%s setting the installation freeze = %d, want %d", who, c, want)
		}
	}
}

// The review of FO1: the paths the walk above left out. Delete by kind; the
// add-to-agencies form of a catalogue freeze; a catalogue calendar made a
// freeze, which its automatic copies take in the same save (propagation), is
// a global holder of Manage freezes's.
func TestFO11_DeleteAddToAgenciesAndPropagation(t *testing.T) {
	f := newCatalogueFixture(t)
	code := func(agency, who, method, path, body string) int {
		t.Helper()
		return f.in(agency, who, method, path, body).Code
	}
	mk := func(who, name string, freeze bool) int {
		g := "false"
		if freeze {
			g = "true"
		}
		return code("ag:FIN", who, http.MethodPost, "/api/v1/calendars", `{"name":"`+name+`","ownerAgency":"ag:FIN","global":`+g+`}`)
	}
	if mk(gFinFreezer, "fz", true) != http.StatusCreated || mk(gFinComposer, "ord", false) != http.StatusCreated {
		t.Fatal("seed calendars")
	}
	for _, c := range []struct {
		who, name string
		want      int
	}{{gFinComposer, "fz", 403}, {gFinFreezer, "ord", 403}, {gFinFreezer, "fz", 200}, {gFinComposer, "ord", 200}} {
		got := code("ag:FIN", c.who, http.MethodDelete, "/api/v1/calendars/"+c.name+"?agencyId=ag:FIN", "")
		if (c.want == 200 && got/100 != 2) || (c.want == 403 && got != http.StatusForbidden) {
			t.Errorf("%s deleting %s = %d, want %d", c.who, c.name, got, c.want)
		}
	}

	// A catalogue freeze added to agencies by name: Manage freezes on every agency.
	uid := f.catalogue("central-freeze", "2026-12-24")
	if c := code("", gRoot, http.MethodPut, "/api/v1/calendars/central-freeze?agencyId=global", `{"global":true}`); c != http.StatusOK {
		t.Fatalf("making it a freeze = %d", c)
	}
	body := `{"catalogueUid":"` + uid + `","agencyIds":["ag:FIN"]}`
	if c := code("", gAllComposer, http.MethodPost, "/api/v1/calendars/from-central", body); c != http.StatusForbidden {
		t.Errorf("compose on every agency adding a catalogue freeze to FIN = %d", c)
	}
	if c := code("", gAllFreezer, http.MethodPost, "/api/v1/calendars/from-central", body); c != http.StatusCreated {
		t.Errorf("Manage freezes on every agency adding it = %d", c)
	}

	// An ordinary catalogue calendar with an automatic copy in TAX.
	uidOrd := f.catalogue("central-ord", "2026-12-24")
	if c := code("ag:TAX", gTaxAdmin, http.MethodPost, "/api/v1/calendars/from-central", `{"catalogueUid":"`+uidOrd+`","name":"tax-copy","updateMode":"auto"}`); c != http.StatusCreated {
		t.Fatalf("TAX's automatic copy = %d", c)
	}
	// Making it a freeze would make TAX's copy one in the same save: a global
	// administrator of everything but Manage freezes may not.
	if c := code("", gAllNoFreezes, http.MethodPut, "/api/v1/calendars/central-ord?agencyId=global", `{"global":true}`); c != http.StatusForbidden {
		t.Errorf("a global administrator without Manage freezes making a catalogue calendar a freeze = %d", c)
	}
	if c := code("", gRoot, http.MethodPut, "/api/v1/calendars/central-ord?agencyId=global", `{"global":true}`); c != http.StatusOK {
		t.Fatalf("a global administrator with it = %d", c)
	}
	if got := f.get("ag:TAX", "tax-copy"); !got.Global {
		t.Errorf("TAX's automatic copy did not take the freeze in the same save: %+v", got)
	}
}
