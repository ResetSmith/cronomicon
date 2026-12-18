package notices

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// KindLocalInventoryUnbound — an agency has an agent on its own inventory
// (runners.inventory = 'local') and scopes that name no runner (2.7.0, the
// deferred items' item 8). Such an agent takes any run of the agency whose
// scope does not name runners, including a scope its own inventory file does
// not list (the run then fails: "scope not found in local inventory"), and an
// ordinary runner of the agency may take the segment's scopes and fail them
// too. The claim does not route a run by what an agent's file holds (the
// owner, 2026-12-18): binding the segment's scopes to the agent is the fix,
// and this says so. It changes no behaviour.
//
// One finding per agency, naming its unbound scopes (the first ten, and how
// many more) and its own-inventory agents. Subject: the agency's id. Filed
// under the agency, whose administrators bind scopes. It clears when every
// scope of the agency names its runners, or the agency has no such agent.
const KindLocalInventoryUnbound = "local_inventory_unbound_scopes"

func checkLocalInventoryUnbound(ctx context.Context, database *sql.DB) error {
	type agencyFacts struct {
		name    string
		runners []string
	}
	rows, err := database.QueryContext(ctx, `
		SELECT ra.agency_id, COALESCE(a.name, ra.agency_id), r.name
		  FROM runners r
		  JOIN runner_agencies ra ON ra.runner_id = r.id
		  LEFT JOIN agencies a ON a.id = ra.agency_id
		 WHERE r.inventory = 'local' AND COALESCE(r.kind, '') <> 'server'
		   AND ra.agency_id <> 'global'
		 ORDER BY ra.agency_id, r.name`)
	if err != nil {
		return err
	}
	byAgency := map[string]*agencyFacts{}
	var order []string
	for rows.Next() {
		var id, name, runner string
		if err := rows.Scan(&id, &name, &runner); err != nil {
			rows.Close()
			return err
		}
		f, ok := byAgency[id]
		if !ok {
			f = &agencyFacts{name: name}
			byAgency[id] = f
			order = append(order, id)
		}
		f.runners = append(f.runners, runner)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	var found []Finding
	for _, id := range order {
		f := byAgency[id]
		scopes, n, err := unboundScopesOf(ctx, database, id)
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		list := strings.Join(scopes, ", ")
		if n > len(scopes) {
			list += fmt.Sprintf(", and %d more", n-len(scopes))
		}
		which := fmt.Sprintf("%d of %s's scopes name no runner", n, f.name)
		if n == 1 {
			which = fmt.Sprintf("One of %s's scopes names no runner", f.name)
		}
		agents := strings.Join(f.runners, ", ")
		found = append(found, Finding{
			AgencyID: id,
			Subject:  id,
			Detail: which + ": " + list + ". " + f.name + " has an agent on its own inventory (" + agents + "), which " +
				"takes any run of the agency whose scope names no runner, including a scope its inventory file does not list " +
				"(the run then fails: \"scope not found in local inventory\"); an ordinary runner of the agency may likewise take " +
				"a scope only that agent can reach, and fail it. Bind each scope to the runners that serve it (Scopes → the " +
				"scope → Runners, working in " + f.name + "): the segment's scopes to the agent, the others to the runners that " +
				"can reach their hosts.",
		})
	}
	return Reconcile(ctx, database, KindLocalInventoryUnbound, found)
}

// unboundScopesOf is an agency's scopes that name no runner: the first ten by
// name, and how many there are.
func unboundScopesOf(ctx context.Context, database *sql.DB, agency string) ([]string, int, error) {
	rows, err := database.QueryContext(ctx, `
		SELECT s.name FROM scopes s
		  JOIN scope_agencies sa ON sa.scope_id = s.id AND sa.agency_id = ?
		 WHERE NOT EXISTS (SELECT 1 FROM scope_runners sr WHERE sr.scope_id = s.id)
		 ORDER BY s.name`, agency)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var names []string
	n := 0
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, 0, err
		}
		n++
		if len(names) < 10 {
			names = append(names, name)
		}
	}
	return names, n, rows.Err()
}
