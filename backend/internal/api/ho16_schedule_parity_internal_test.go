package api

import (
	"testing"

	"github.com/ResetSmith/cronomicon/internal/gitlab"
)

// 2.6.1 HO-16: what the schedule editor accepts as a schedule, a file accepts,
// and what one refuses the other refuses. TestDS8_AFileCanSayWhatTheEditorCan
// compares the two shapes' KEYS, and passed while a file had to say spec.cron
// and the editor did not: this holds the two to one answer on how a schedule
// fires, by asking each its own question (the editor's: parseWindowPair, then
// scheduleInput.specOf(...).Validate(), as writeComposedSchedule does; the
// file's: gitlab.ScheduleSpecError, as validateYAMLBytes does).
func TestHO16_AFileTakesTheSchedulesTheEditorTakes(t *testing.T) {
	const start, end = "2027-01-01T00:00:00Z", "2027-06-01T00:00:00Z"
	for _, tc := range []struct{ name, cron, interval, startAt, endAt string }{
		{"cron", "0 2 * * *", "", "", ""},
		{"cron in a window", "0 2 * * *", "", start, end},
		{"six-field cron", "0 0 2 * * *", "", "", ""},
		{"interval", "", "7d", start, ""},
		{"interval in a window", "", "36h", start, end},
		{"once", "", "", start, ""},
		{"nothing", "", "", "", ""},
		{"an end and no start", "", "", "", end},
		{"a bad cron", "every day", "", "", ""},
		{"an interval with no start", "", "7d", "", ""},
		{"an interval that is not one", "", "soon", start, ""},
		{"cron and interval", "0 2 * * *", "7d", start, ""},
		{"a start that is not an instant", "", "", "tomorrow", ""},
		{"an end before the start", "0 2 * * *", "", end, start},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ptr := func(v string) *string {
				if v == "" {
					return nil
				}
				return &v
			}
			editor := func() bool {
				startAt, endAt, werr := parseWindowPair(ptr(tc.startAt), ptr(tc.endAt))
				if werr != nil {
					return false
				}
				return scheduleInput{Cron: tc.cron, Interval: ptr(tc.interval)}.specOf(startAt, endAt).Validate() == nil
			}()
			_, ferr := gitlab.ScheduleSpecError(tc.cron, tc.interval, tc.startAt, tc.endAt)
			if file := ferr == nil; file != editor {
				t.Errorf("the editor accepts it: %v; a file accepts it: %v (%v)", editor, file, ferr)
			}
		})
	}
}
