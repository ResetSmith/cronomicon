package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/execspec"
)

// "Refuse runners without memory-backed storage" (2.5.7 RK-10, question 233):
// a switch per agency (agencies.refuse_disk_storage), and an installation-wide
// override a global administrator may set to refuse for every agency (the
// settings row execspec.RefuseDiskStorageKey). Nothing forces an agency to
// accept such runners. The effective rule for a run is the override OR its
// agency's switch, and the claim and both mirrors read exactly that
// (execspec.RunRefusesDiskSQL); these are its writers and readers for the
// screens.

// RunnerStorage is one agency's answer: its own switch, the installation's
// override, and what holds for its runs.
type RunnerStorage struct {
	RefuseDiskStorage   bool `json:"refuseDiskStorage"`
	InstallationRefuses bool `json:"installationRefuses"`
	Effective           bool `json:"effective"`
}

// InstallationRefusesDiskStorage reads the override. No row is off.
func InstallationRefusesDiskStorage(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (bool, error) {
	var v string
	err := q.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, execspec.RefuseDiskStorageKey).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", execspec.RefuseDiskStorageKey, err)
	}
	return v == "true", nil
}

// AgencyRunnerStorage reads an agency's switch with the override. ErrUnknownAgency
// for an agency that does not exist.
func AgencyRunnerStorage(ctx context.Context, database *sql.DB, agencyID string) (RunnerStorage, error) {
	var out RunnerStorage
	err := database.QueryRowContext(ctx, `SELECT refuse_disk_storage FROM agencies WHERE id = ?`, agencyID).Scan(&out.RefuseDiskStorage)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrUnknownAgency
	}
	if err != nil {
		return out, fmt.Errorf("read the agency's storage switch: %w", err)
	}
	if out.InstallationRefuses, err = InstallationRefusesDiskStorage(ctx, database); err != nil {
		return out, err
	}
	out.Effective = out.RefuseDiskStorage || out.InstallationRefuses
	return out, nil
}

// SetAgencyRunnerStorage sets an agency's switch and writes the change log
// under the agency. The built-in agency runs nothing (2.5.3), so it has no
// switch: ErrValidation.
func SetAgencyRunnerStorage(ctx context.Context, database *sql.DB, agencyID string, refuse bool, actor string) (RunnerStorage, error) {
	if agencyID == agencyid.Global {
		return RunnerStorage{}, fmt.Errorf("%w: the built-in administration agency runs nothing, so it has no runners to refuse", ErrValidation)
	}
	ag, err := GetAgency(ctx, database, agencyID)
	if err != nil {
		return RunnerStorage{}, err
	}
	if ag == nil {
		return RunnerStorage{}, ErrUnknownAgency
	}
	res, err := database.ExecContext(ctx,
		`UPDATE agencies SET refuse_disk_storage = ?, last_modified_by = ?, last_modified_at = ?
		  WHERE id = ? AND refuse_disk_storage <> ?`,
		refuse, actor, time.Now().UTC().Format(time.RFC3339), agencyID, refuse)
	if err != nil {
		return RunnerStorage{}, fmt.Errorf("set the agency's storage switch: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		audit(ctx, database, agencyID, actor, "Runners", "storage-refusal-set", ag.Name, storageWords(refuse))
	}
	return AgencyRunnerStorage(ctx, database, agencyID)
}

// SetInstallationRefusesDiskStorage sets the override (a global
// administrator's), logged as the installation's change.
func SetInstallationRefusesDiskStorage(ctx context.Context, database *sql.DB, refuse bool, actor string) error {
	was, err := InstallationRefusesDiskStorage(ctx, database)
	if err != nil {
		return err
	}
	if was == refuse {
		return nil
	}
	v := "false"
	if refuse {
		v = "true"
	}
	if _, err := database.ExecContext(ctx,
		`INSERT INTO settings (key, value, last_modified_by, last_modified_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value,
		  last_modified_by = excluded.last_modified_by, last_modified_at = excluded.last_modified_at`,
		execspec.RefuseDiskStorageKey, v, actor, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("upsert setting %q: %w", execspec.RefuseDiskStorageKey, err)
	}
	audit(ctx, database, agencyid.Global, actor, "Runners", "storage-refusal-set", "every agency", storageWords(refuse))
	return nil
}

func storageWords(refuse bool) string {
	if refuse {
		return "runners without memory-backed storage are refused"
	}
	return "runners without memory-backed storage are accepted"
}
