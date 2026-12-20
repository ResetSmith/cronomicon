package notices

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// KindFormerNameCalled — a trigger (a service account's token) called a job
// or workflow by a name it had before a rename (2.7.1). A former name reaches
// nothing: the call was answered 404 as for a name nobody holds, so the
// caller (a pipeline, a script) is broken until it calls the name the
// definition has now, or triggers it by identity
// (`/trigger/{jobs,workflows}/by-uid/{uid}`), which no rename changes.
//
// Written by the trigger route when it answers such a call; refreshed by each
// later one. Subject: "<kind>:<uid>:<former name>". Filed under the
// definition's agency, whose administrators own its callers. It clears when
// no such call has come for FormerNameCalledFor, or once the definition is
// gone. It is a condition of the callers, which only they can put right.
const KindFormerNameCalled = "former_name_called"

// FormerNameCalledFor is how long a call by a former name keeps its notice.
const FormerNameCalledFor = 7 * 24 * time.Hour

// FormerNameCalled records a trigger's call by a former name.
func FormerNameCalled(ctx context.Context, database *sql.DB, kind, uid, formerName, nameNow, agencyID, caller string) error {
	who := caller
	if who == "" {
		who = "a service account"
	}
	return Upsert(ctx, database, KindFormerNameCalled, Finding{
		AgencyID: agencyID,
		Subject:  kind + ":" + uid + ":" + formerName,
		Detail: fmt.Sprintf("A trigger called the %s %s by its former name %q and was refused (404); last by %s at %s. Point the caller at %q, or at the trigger by identity (/api/v1/trigger/%ss/by-uid/%s), which no rename changes.",
			kind, nameNow, formerName, who, time.Now().UTC().Format(time.RFC3339), nameNow, kind, uid),
	})
}

func checkFormerNameCalled(ctx context.Context, database *sql.DB) error {
	cutoff := time.Now().UTC().Add(-FormerNameCalledFor).Format(time.RFC3339)
	rows, err := database.QueryContext(ctx, `SELECT subject, last_seen_at FROM notices WHERE kind = ? AND resolved_at IS NULL`, KindFormerNameCalled)
	if err != nil {
		return err
	}
	type open struct{ subject, last string }
	var all []open
	for rows.Next() {
		var o open
		if err := rows.Scan(&o.subject, &o.last); err != nil {
			rows.Close()
			return err
		}
		all = append(all, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, o := range all {
		gone := o.last < cutoff
		if !gone {
			parts := strings.SplitN(o.subject, ":", 3)
			table := map[string]string{"job": "jobs", "workflow": "workflows"}[parts[0]]
			if len(parts) != 3 || table == "" {
				gone = true
			} else {
				var n int
				if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+` WHERE uid = ? AND deleted_at IS NULL`, parts[1]).Scan(&n); err != nil {
					return err
				}
				gone = n == 0
			}
		}
		if gone {
			if err := Resolve(ctx, database, KindFormerNameCalled, o.subject); err != nil {
				return err
			}
		}
	}
	return nil
}
