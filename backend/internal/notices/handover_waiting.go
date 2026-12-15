package notices

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
)

// KindHandoverWaiting — definitions built in the app that were marked to be
// handed over to their agency's repository at least HandoverWaitingAfter ago,
// and whose file no sync has taken up (2.6.1 HO-10, question 285). A mark
// lasts until it is taken up or withdrawn and is not dangerous while it waits
// (only the agency's own repository can take it up), so this is a reminder,
// not a warning: commit the file, or withdraw the mark.
//
// One finding per agency, naming its definitions (the first ten, and how many
// more). Subject: the agency's id. Filed under the agency, whose composers
// mark and withdraw. It clears when the agency has none waiting that long.
const KindHandoverWaiting = "handover_waiting"

// HandoverWaitingAfter is how long a mark waits before it is a notice.
const HandoverWaitingAfter = 14 * 24 * time.Hour

func checkHandoverWaiting(ctx context.Context, database *sql.DB) error {
	cutoff := time.Now().UTC().Add(-HandoverWaitingAfter).Format(time.RFC3339)
	rows, err := database.QueryContext(ctx, `
		SELECT w.agency, COALESCE(a.name, w.agency), w.kind, w.name FROM (
		    SELECT COALESCE(`+agencyid.JobSQL("j")+`, 'global') AS agency, 'job' AS kind, j.name AS name, m.marked_at AS at
		      FROM definition_moves m JOIN jobs j ON j.uid = m.uid
		     WHERE m.kind = 'job' AND m.direction = 'handover' AND j.source = 'cronomicon' AND j.deleted_at IS NULL
		    UNION ALL
		    SELECT COALESCE(NULLIF(f.owner_agency, ''), 'global'), 'workflow', f.name, m.marked_at
		      FROM definition_moves m JOIN workflows f ON f.uid = m.uid
		     WHERE m.kind = 'workflow' AND m.direction = 'handover' AND f.source = 'cronomicon' AND f.deleted_at IS NULL
		    UNION ALL
		    SELECT COALESCE(NULLIF(s.owner_agency, ''), 'global'), 'schedule', s.name, m.marked_at
		      FROM definition_moves m JOIN schedules s ON s.uid = m.uid
		     WHERE m.kind = 'schedule' AND m.direction = 'handover' AND s.source = 'cronomicon' AND s.deleted_at IS NULL
		) w LEFT JOIN agencies a ON a.id = w.agency
		 WHERE w.at <= ?
		 ORDER BY w.agency, w.kind, w.name`, cutoff)
	if err != nil {
		return err
	}
	type agencyWaiting struct {
		name  string
		items []string
	}
	byAgency := map[string]*agencyWaiting{}
	var order []string
	for rows.Next() {
		var agency, agencyName, kind, name string
		if err := rows.Scan(&agency, &agencyName, &kind, &name); err != nil {
			rows.Close()
			return err
		}
		w := byAgency[agency]
		if w == nil {
			w = &agencyWaiting{name: agencyName}
			byAgency[agency] = w
			order = append(order, agency)
		}
		w.items = append(w.items, "the "+kind+" "+name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	var found []Finding
	for _, agency := range order {
		w := byAgency[agency]
		list := w.items
		more := ""
		if len(list) > 10 {
			more = fmt.Sprintf(", and %d more", len(list)-10)
			list = list[:10]
		}
		days := int(HandoverWaitingAfter.Hours() / 24)
		found = append(found, Finding{
			AgencyID: agency,
			Subject:  agency,
			Detail: fmt.Sprintf("Marked to be handed over to %s's repository %d days ago or more, and still waiting for their files: %s%s. "+
				"A definition is handed over when a sync of the repository finds its file (Download files gives it); until then it "+
				"stays built in the app, and nothing else changes. Commit the files and sync, or withdraw the marks.",
				w.name, days, strings.Join(list, ", "), more),
		})
	}
	return Reconcile(ctx, database, KindHandoverWaiting, found)
}
