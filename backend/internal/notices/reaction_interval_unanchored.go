package notices

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/reaction"
)

// KindReactionIntervalUnanchored — an agency's reactions whose minimum
// interval is longer than the runs retention window (2.7.2 B1). The rate
// brake measures from the last delivery that fired, and reaction_deliveries
// is pruned with runs, so once that row is swept the brake no longer holds:
// the reaction can fire again at once.
//
// The API refuses such an interval at the save, but a reaction in a file is
// stored as written (sync warns), and a reaction saved before the window was
// lowered was valid then. This lists all three, from present state. The window
// is the STORED one (Settings → Audit & Compliance), the prune's; a window of
// 0 keeps runs forever and nothing is listed.
//
// One finding per agency of the reacting definition, naming its reactions
// (the first ten, and how many more). Subject: the agency's id. Filed under
// that agency: its composers change the interval (in its repository, or with
// compose on it), and the detail names each reaction and its definition so
// whoever reads the notice can hand it on. A disabled reaction, or one of a
// definition in the recycle bin, fires nothing and is not listed. It clears
// when the agency has none.
const KindReactionIntervalUnanchored = "reaction_interval_unanchored"

// runsRetentionDays reads the stored runs window the way settings reads it
// (settings.GetAuditCompliance: no row is the default, 90; the blob is read
// over the defaults). This package cannot import settings (settings imports
// notices), so it reads the row itself, as it does agency_vaults.provider.
func runsRetentionDays(ctx context.Context, database *sql.DB) (int, error) {
	var raw string
	err := database.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'auditCompliance'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 90, nil
	}
	if err != nil {
		return 0, err
	}
	blob := struct {
		RetentionDays struct {
			Runs int `json:"runs"`
		} `json:"retentionDays"`
	}{}
	blob.RetentionDays.Runs = 90
	if err := json.Unmarshal([]byte(raw), &blob); err != nil {
		return 0, err
	}
	return blob.RetentionDays.Runs, nil
}

func checkReactionIntervalUnanchored(ctx context.Context, database *sql.DB) error {
	days, err := runsRetentionDays(ctx, database)
	if err != nil {
		return err
	}
	ceiling, bounded := reaction.IntervalCeiling(days)
	if !bounded {
		return Reconcile(ctx, database, KindReactionIntervalUnanchored, nil)
	}
	// The reacting definition by its uid, else (a row from before 1020's
	// backfill that recorded none) the ONE live definition of its source and
	// name, never a guess between two (AGENTS.md: identity from a name). The
	// reactor still loads such a row, so it is listed like any other.
	ownerUID := `COALESCE(r.owner_uid, CASE r.owner_kind
		WHEN 'job' THEN (SELECT CASE WHEN COUNT(*) = 1 THEN MAX(d.uid) END FROM jobs d
		                  WHERE d.source = r.owner_source AND d.name = r.owner_name AND d.deleted_at IS NULL)
		ELSE (SELECT CASE WHEN COUNT(*) = 1 THEN MAX(d.uid) END FROM workflows d
		       WHERE d.source = r.owner_source AND d.name = r.owner_name AND d.deleted_at IS NULL)
		END)`
	owner := agencyid.Owner(agencyid.DefinitionOf("y.owner_uid", "y.owner_kind"))
	rows, err := database.QueryContext(ctx, `
		SELECT x.agency, COALESCE(a.name, x.agency), x.owner_kind, x.owner_name, x.name, x.min_interval_seconds
		  FROM (SELECT `+owner+` AS agency, y.owner_kind, y.owner_name, y.name, y.min_interval_seconds
		          FROM (SELECT `+ownerUID+` AS owner_uid, r.owner_kind, r.owner_name, r.name, r.min_interval_seconds
		                  FROM reactions r
		                 WHERE r.enabled = 1 AND r.min_interval_seconds > ?) y
		         WHERE y.owner_uid IS NOT NULL
		           AND CASE y.owner_kind
		                 WHEN 'job' THEN EXISTS (SELECT 1 FROM jobs j WHERE j.uid = y.owner_uid AND j.deleted_at IS NULL)
		                 ELSE EXISTS (SELECT 1 FROM workflows w WHERE w.uid = y.owner_uid AND w.deleted_at IS NULL)
		               END) x
		  LEFT JOIN agencies a ON a.id = x.agency
		 ORDER BY x.agency, x.owner_kind, x.owner_name, x.name`, ceiling)
	if err != nil {
		return err
	}
	byAgency := map[string][]string{}
	names := map[string]string{}
	var order []string
	for rows.Next() {
		var agency, agencyName, kind, ownerName, name string
		var interval int
		if err := rows.Scan(&agency, &agencyName, &kind, &ownerName, &name, &interval); err != nil {
			rows.Close()
			return err
		}
		if _, seen := byAgency[agency]; !seen {
			order = append(order, agency)
			names[agency] = agencyName
		}
		byAgency[agency] = append(byAgency[agency], fmt.Sprintf("%s (%s %s, %s)", name, kind, ownerName, intervalWords(interval)))
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	var found []Finding
	for _, agency := range order {
		list := byAgency[agency]
		n := len(list)
		shown := list
		if n > 10 {
			shown = list[:10]
		}
		text := strings.Join(shown, ", ")
		if n > 10 {
			text += fmt.Sprintf(", and %d more", n-10)
		}
		name := names[agency]
		whose := fmt.Sprintf("%d of %s's reactions wait longer between fires than runs are kept", n, name)
		if n == 1 {
			whose = fmt.Sprintf("One of %s's reactions waits longer between fires than runs are kept", name)
		}
		found = append(found, Finding{
			AgencyID: agency,
			Subject:  agency,
			Detail: whose + ": " + text + ". Runs are kept " + fmt.Sprintf("%d days", days) +
				" (Settings → Audit & Compliance), and the minimum interval is measured from the last time the " +
				"reaction fired, which is deleted with the runs: after that the interval no longer holds and the " +
				"reaction can fire again at once. Shorten each interval to the window or less, in the definition's " +
				"file (minIntervalSeconds) or its reactions in the app, or keep runs longer.",
		})
	}
	return Reconcile(ctx, database, KindReactionIntervalUnanchored, found)
}

// intervalWords is an interval in seconds as a person reads it: whole days
// where it is days, else hours, else seconds.
func intervalWords(seconds int) string {
	switch {
	case seconds%86400 == 0:
		if seconds == 86400 {
			return "1 day"
		}
		return fmt.Sprintf("%d days", seconds/86400)
	case seconds%3600 == 0:
		return fmt.Sprintf("%dh", seconds/3600)
	default:
		return fmt.Sprintf("%ds", seconds)
	}
}
