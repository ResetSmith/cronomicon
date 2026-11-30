package execspec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrKeyNotAssigned is the refusal when a run, or the local runner's own
// connection, would hand a RESTRICTED SSH key to a runner it is not assigned to
// (2.5.7 RK-5). The manifest answers it as 409 key_not_assigned and sshexec as
// a connection error; neither sends or loads the material.
var ErrKeyNotAssigned = errors.New("key_not_assigned")

// RunnerMayHoldKey is THE question of 2.5.7's keys by runner (RK-5): may this
// runner be handed this ssh_credentials row? An unrestricted key (every key
// from before 2.5.7) may go to any runner of its agency, as before; a
// restricted one only to a runner with a runner_keys row for it. A restriction
// with no assignment reaches nobody.
//
// It is asked where the material leaves, by row id, after the label has been
// resolved: the manifest (runner/manifest.go) for an agent and sshexec for the
// local runner. Everything earlier (the claim, from RK2) only narrows towards
// it. A key that is not there, and a read that fails, are refusals: an
// unreadable answer must never read as "unrestricted".
func RunnerMayHoldKey(ctx context.Context, q rowQueryer, runnerID, credentialID string) (bool, error) {
	if credentialID == "" {
		return false, nil
	}
	// An empty runnerID (no local runner row: a database never started) is
	// assigned nothing, so it may hold an unrestricted key and no other.
	var restricted, assigned int
	err := q.QueryRowContext(ctx, `
		SELECT c.runner_restricted,
		       EXISTS (SELECT 1 FROM runner_keys rk
		                WHERE rk.credential_id = c.id AND rk.runner_id = ?)
		  FROM ssh_credentials c
		 WHERE c.id = ?`, runnerID, credentialID).Scan(&restricted, &assigned)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("may runner %s hold key %s: %w", runnerID, credentialID, err)
	}
	return restricted == 0 || assigned == 1, nil
}
