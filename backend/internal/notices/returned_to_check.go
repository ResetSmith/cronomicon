package notices

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
)

// KindReturnedToCheck — definitions a sync kept in the app (the return, 2.6.1
// HO-9) with something the app's editor was not asked about: the file changed
// after the mark to keep it, its script's run type changed, or a script or a
// schedule it names went in the same commit (definition_return_checks). The
// definition was kept all the same (the owner, 2026-12-13: "move anyways with a
// warning/notice"); opening it in the editor and saving it runs every check the
// editor has, and clears it (HO5).
//
// One finding per agency, naming each definition and what to check (the first
// ten, and how many more). Subject: the agency's id. Filed under the agency.
// It clears when none of the agency's is left to check.
const KindReturnedToCheck = "returned_to_check"

func checkReturnedToCheck(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `
		SELECT w.agency, COALESCE(a.name, w.agency), w.kind, w.name, w.notes FROM (
		    SELECT COALESCE(`+agencyid.JobSQL("j")+`, 'global') AS agency, 'job' AS kind, j.name AS name, c.notes AS notes
		      FROM definition_return_checks c JOIN jobs j ON j.uid = c.uid
		     WHERE c.kind = 'job' AND j.source = 'cronomicon' AND j.deleted_at IS NULL
		    UNION ALL
		    SELECT COALESCE(NULLIF(f.owner_agency, ''), 'global'), 'workflow', f.name, c.notes
		      FROM definition_return_checks c JOIN workflows f ON f.uid = c.uid
		     WHERE c.kind = 'workflow' AND f.source = 'cronomicon' AND f.deleted_at IS NULL
		    UNION ALL
		    SELECT COALESCE(NULLIF(s.owner_agency, ''), 'global'), 'schedule', s.name, c.notes
		      FROM definition_return_checks c JOIN schedules s ON s.uid = c.uid
		     WHERE c.kind = 'schedule' AND s.source = 'cronomicon' AND s.deleted_at IS NULL
		) w LEFT JOIN agencies a ON a.id = w.agency
		 ORDER BY w.agency, w.kind, w.name`)
	if err != nil {
		return err
	}
	type agencyItems struct {
		name  string
		items []string
	}
	byAgency := map[string]*agencyItems{}
	var order []string
	for rows.Next() {
		var agency, agencyName, kind, name, raw string
		if err := rows.Scan(&agency, &agencyName, &kind, &name, &raw); err != nil {
			rows.Close()
			return err
		}
		var notes []string
		_ = json.Unmarshal([]byte(raw), &notes)
		g := byAgency[agency]
		if g == nil {
			g = &agencyItems{name: agencyName}
			byAgency[agency] = g
			order = append(order, agency)
		}
		item := "the " + kind + " " + name
		if len(notes) > 0 {
			item += " (" + strings.Join(notes, "; ") + ")"
		}
		g.items = append(g.items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	var found []Finding
	for _, agency := range order {
		g := byAgency[agency]
		list, more := g.items, ""
		if len(list) > 10 {
			more = fmt.Sprintf("; and %d more", len(list)-10)
			list = list[:10]
		}
		found = append(found, Finding{
			AgencyID: agency,
			Subject:  agency,
			Detail: fmt.Sprintf("Kept in the app when their files were removed from %s's repository, with something the app's editor "+
				"was not asked about: %s%s. Open each in its editor and save it: the save runs every check the editor has, and "+
				"clears this.", g.name, strings.Join(list, "; "), more),
		})
	}
	return Reconcile(ctx, database, KindReturnedToCheck, found)
}
