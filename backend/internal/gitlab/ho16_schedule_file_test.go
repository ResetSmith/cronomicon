package gitlab

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// 2.6.1 HO-16 (question 297): a schedule file takes what the schedule editor
// takes. The editor has always made schedules that fire by interval or once;
// a file had to say spec.cron, so such a schedule had no file form, and one
// built in the app could not be handed over. The rule is the composer's own
// now (cronutil.Spec.Validate, through ScheduleSpecError).

func ho16Schedule(name, spec string) string {
	return "apiVersion: cronomicon.io/v1\nkind: Schedule\nmetadata:\n  name: " + name + "\nspec:\n" + spec
}

func TestHO16_ValidateTakesEveryModeTheEditorTakes(t *testing.T) {
	for _, tc := range []struct {
		name, spec string
		wantField  string // "" = the file is accepted
	}{
		{"cron", "  cron: \"0 2 * * *\"\n", ""},
		{"cron with a window", "  cron: \"0 2 * * *\"\n  startAt: \"2027-01-01T00:00:00Z\"\n  endAt: \"2027-06-01T00:00:00Z\"\n", ""},
		{"interval", "  interval: 7d\n  startAt: \"2027-01-01T00:00:00Z\"\n", ""},
		{"once", "  startAt: \"2027-01-01T06:00:00Z\"\n", ""},
		{"nothing", "  description: says nothing of when\n", "spec.cron"},
		{"a bad cron", "  cron: \"every day\"\n", "spec.cron"},
		{"an interval with no start", "  interval: 7d\n", "spec.interval"},
		{"an interval that is not one", "  interval: soon\n  startAt: \"2027-01-01T00:00:00Z\"\n", "spec.interval"},
		// A file with a cron is judged by its cron, as in 2.6.0: a window that
		// does not read, or an interval beside the cron, is sync's warning.
		{"cron and interval", "  cron: \"0 2 * * *\"\n  interval: 7d\n  startAt: \"2027-01-01T00:00:00Z\"\n", ""},
		{"cron in an inverted window", "  cron: \"0 2 * * *\"\n  startAt: \"2027-06-01T00:00:00Z\"\n  endAt: \"2027-01-01T00:00:00Z\"\n", ""},
		{"cron with an end that is not an instant", "  cron: \"0 2 * * *\"\n  endAt: soon\n", ""},
		{"once, with an end that is not an instant", "  startAt: \"2027-01-01T06:00:00Z\"\n  endAt: soon\n", "spec.endAt"},
		{"a start that is not an instant", "  startAt: tomorrow\n", "spec.startAt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errs, err := validateYAMLBytes("schedules/s.yaml", []byte(ho16Schedule("s", tc.spec)))
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantField == "" {
				if len(errs) != 0 {
					t.Fatalf("the file is refused: %v", errs)
				}
				return
			}
			if len(errs) != 1 || errs[0].Field != tc.wantField {
				t.Fatalf("errors = %v, want one on %s", errs, tc.wantField)
			}
		})
	}
}

// Sync stores an interval schedule and a once schedule from their files, and
// a job that names one by scheduleRefs gets an entry that fires as it says.
func TestHO16_SyncStoresAnIntervalAndAOnceSchedule(t *testing.T) {
	svc, repo, remote := newSyncFixture(t)
	gitCommitFile(t, repo, remote, "schedules/weekly.yaml",
		ho16Schedule("weekly", "  interval: 7d\n  startAt: \"2027-01-04T02:00:00Z\"\n  env:\n    MODE: weekly\n"), "weekly")
	gitCommitFile(t, repo, remote, "schedules/cutover.yaml",
		ho16Schedule("cutover", "  startAt: \"2027-03-01T06:00:00Z\"\n"), "cutover")
	gitCommitFile(t, repo, remote, "jobs/uses.yaml",
		ds8Job("uses", "  scope: "+fixtureScope+"\n  scheduleRefs:\n    - weekly\n    - cutover\n"), "uses")
	r := svc.SyncBlocking(context.Background(), "manual")
	if r.Status != "success" {
		t.Fatalf("sync = %s (%s) %v", r.Status, r.ErrorMessage, r.Errors)
	}

	for name, want := range map[string][3]string{
		"weekly":  {"", "7d", "2027-01-04T02:00:00Z"},
		"cutover": {"", "", "2027-03-01T06:00:00Z"},
	} {
		var cron string
		var interval, start sql.NullString
		if err := svc.db.QueryRow(`SELECT cron, interval, start_at FROM schedules WHERE source = 'git' AND name = ?`, name).
			Scan(&cron, &interval, &start); err != nil {
			t.Fatalf("the schedule %s: %v", name, err)
		}
		if got := [3]string{cron, interval.String, start.String}; got != want {
			t.Errorf("schedule %s is stored as cron/interval/start %v, want %v", name, got, want)
		}
		// The job's entry expanded from it carries the same.
		if err := svc.db.QueryRow(`SELECT ds.cron, ds.interval, ds.start_at FROM definition_schedules ds
		                            JOIN jobs j ON j.uid = ds.owner_uid
		                           WHERE j.name = 'uses' AND ds.source_ref = ?`, name).Scan(&cron, &interval, &start); err != nil {
			t.Fatalf("the job's entry for %s: %v", name, err)
		}
		if got := [3]string{cron, interval.String, start.String}; got != want {
			t.Errorf("the job's entry for %s is cron/interval/start %v, want %v", name, got, want)
		}
	}

	// A file that says nothing of when is still refused, and says what a
	// schedule may say.
	gitCommitFile(t, repo, remote, "schedules/empty.yaml", ho16Schedule("empty", "  description: nothing\n"), "empty")
	r = svc.SyncBlocking(context.Background(), "manual")
	var said bool
	for _, e := range r.Errors {
		if strings.Contains(e.Message, "spec.interval with spec.startAt") {
			said = true
		}
	}
	if !said {
		t.Errorf("a schedule file with no cron, interval or start: errors = %v, want the refusal that names the three modes", r.Errors)
	}
	var n int
	if err := svc.db.QueryRow(`SELECT COUNT(*) FROM schedules WHERE name = 'empty'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("the empty schedule was stored")
	}
}
