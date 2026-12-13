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
	for _, tc := range []struct {
		name, cron, interval, startAt, endAt string
		tolerated                            bool // a file 2.6.0 synced with a warning
	}{
		{"cron", "0 2 * * *", "", "", "", false},
		{"cron in a window", "0 2 * * *", "", start, end, false},
		{"six-field cron", "0 0 2 * * *", "", "", "", false},
		{"interval", "", "7d", start, "", false},
		{"interval in a window", "", "36h", start, end, false},
		{"once", "", "", start, "", false},
		{"nothing", "", "", "", "", false},
		{"an end and no start", "", "", "", end, false},
		{"a bad cron", "every day", "", "", "", false},
		{"an interval with no start", "", "7d", "", "", false},
		{"an interval that is not one", "", "soon", start, "", false},
		{"cron and interval", "0 2 * * *", "7d", start, "", true},
		{"a start that is not an instant", "", "", "tomorrow", "", false},
		{"an end before the start", "0 2 * * *", "", end, start, true},
		{"a cron with an end that is not an instant", "0 2 * * *", "", "", "soon", true},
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
			// The editor's own rule, stated for files.
			_, serr := gitlab.ScheduleSpecError(tc.cron, tc.interval, tc.startAt, tc.endAt)
			if spec := serr == nil; spec != editor {
				t.Errorf("the editor accepts it: %v; ScheduleSpecError accepts it: %v (%v)", editor, spec, serr)
			}
			// What refuses a file: everything the editor accepts, and more only
			// where 2.6.0 already took the file (a valid cron with a window
			// that does not read or an interval beside it: sync warns).
			_, ferr := gitlab.ScheduleFileError(tc.cron, tc.interval, tc.startAt, tc.endAt)
			file := ferr == nil
			if editor && !file {
				t.Errorf("the editor accepts it and a file is refused: %v", ferr)
			}
			if file && !editor && !tc.tolerated {
				t.Errorf("a file is accepted that the editor refuses, and 2.6.0 refused the file too")
			}
		})
	}
}
