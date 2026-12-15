package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/ResetSmith/cronomicon/internal/calendar"
)

// 2.5.9 FO0 (the advisor's review): two readers say whether a run of an
// agency is frozen. freezeTier decides cron, reactions and the gate;
// calendar.ReadFreezesNow decides the override's record, the refusal's list,
// the claim and the freeze tick (FO-13). If they disagreed, a route would
// admit a run and the tick would end it. Held equal over the installation
// freeze's four states crossed with an agency's own freeze calendar, another
// agency's, the built-in agency's (a catalogue freeze), an ordinary calendar
// that lists the day, and a freeze calendar that lists another day.
func TestFO_TheFreezeReadersAgree(t *testing.T) {
	pool := mustPool(t)
	ctx := context.Background()
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := pool.Exec(q, a...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	exec(`INSERT INTO agencies (id, name, created_at) VALUES ('ag-fin', 'Finance', 't'), ('ag-tax', 'Tax', 't'), ('ag-ops', 'Ops', 't')`)
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	day := calendar.DayOf(at, time.UTC)
	cal := func(name, owner string, global int, d string) {
		exec(`INSERT INTO calendars (source, name, global, record_suppressed, created_by, created_at, owner_agency, uid) VALUES ('cronomicon', ?, ?, 0, 't', 't', ?, ?)`,
			name, global, owner, "uid-"+name)
		exec(`INSERT INTO calendar_days (calendar_owner, calendar_source, calendar_name, day, label) VALUES (?, 'cronomicon', ?, ?, 'holiday')`, owner, name, d)
	}
	cal("central-freeze", "global", 1, day)
	cal("fin-freeze", "ag-fin", 1, day)
	cal("tax-ordinary", "ag-tax", 0, day)
	cal("ops-freeze-later", "ag-ops", 1, "2026-12-31")
	windows := map[string]calendar.Freeze{
		"off":       {On: false},
		"scheduled": {On: true, Reason: "r", From: at.Add(time.Hour).Format(time.RFC3339)},
		"in_effect": {On: true, Reason: "r", From: at.Add(-time.Hour).Format(time.RFC3339), SetAt: "2026-12-24T00:00:00Z"},
		"ended":     {On: true, Reason: "r", Until: at.Add(-time.Minute).Format(time.RFC3339)},
		"open":      {On: true, Reason: "r"},
	}
	checked := 0
	for state, f := range windows {
		b, _ := json.Marshal(f)
		exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, calendar.FreezeKey, string(b))
		now, err := calendar.ReadFreezesNow(ctx, pool, at, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		for _, agency := range []string{"global", "ag-fin", "ag-tax", "ag-ops"} {
			v, err := freezeTier(ctx, pool, agency, calendar.Bindings{}, day, at)
			if err != nil {
				t.Fatal(err)
			}
			got := now.For(agency)
			label := fmt.Sprintf("freeze %s, agency %s", state, agency)
			if v.Suppressed != (len(got) > 0) {
				t.Errorf("%s: freezeTier suppressed=%v (%q), the reader %+v", label, v.Suppressed, v.Calendar, got)
				continue
			}
			if !v.Suppressed {
				continue
			}
			first := got[0]
			want := first.Name
			if first.Kind == calendar.FreezeKindInstallation {
				want = calendar.FreezeCalendar
			}
			if v.Calendar != want {
				t.Errorf("%s: freezeTier names %q, the reader first %q", label, v.Calendar, want)
			}
			checked++
		}
	}
	// What the reader adds: every freeze, with its identity.
	b, _ := json.Marshal(windows["in_effect"])
	exec(`UPDATE settings SET value = ? WHERE key = ?`, string(b), calendar.FreezeKey)
	now, _ := calendar.ReadFreezesNow(ctx, pool, at, time.UTC)
	got := now.For("ag-fin")
	if len(got) != 2 || got[0].SetAt != "2026-12-24T00:00:00Z" || got[1].UID != "uid-fin-freeze" || got[1].Day != day || got[1].Agency != "Finance" {
		t.Errorf("ag-fin's freezes %+v", got)
	}
	if checked == 0 {
		t.Fatal("no frozen case was compared")
	}
}
