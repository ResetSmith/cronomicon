package runner

import (
	"context"
	"database/sql"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/redactdict"
	"github.com/ResetSmith/cronomicon/internal/secrets"
)

// Redactor holds the ordered list of plaintext values that should be masked
// in log output. It is the PER-RUN dictionary; the process-wide one that masks
// the audit stream is redactdict (AM-4), and the rules for what enters either —
// minimum length, common literals, per-line PEM handling — live there. Values are loaded at run-claim time from B6's stored secrets
// (decrypted via the KEK) plus multi-line env_vars values (key material — see
// below). Redaction happens at ingest (T7/S7) so runners stream raw bytes and
// Cronomicon masks before persisting.
//
// Plain (single-line) Variables and per-run prompt answers are deliberately NOT
// in the dictionary: variables are plaintext, log-safe values (D7), and masking
// them everywhere they happened to appear only confused users. The one carve-out
// is a MULTI-LINE env_vars value: hosts may reference an SSH private key stored
// in env_vars by name (sshexec.signerFromEnvVar, `@variable:` references), so a
// multi-line value is treated as key material and stays masked.
//
// Redaction is UNCONDITIONAL: there is no per-job or global toggle. The former
// `sensitive_logging` flag (job-level) and `sensitiveLogging` settings toggle were
// inert — this redactor never consulted them and the agent never read the manifest
// field — so they were removed in PP-M9. Every run's known secret/env values are
// always masked.
//
// 2.7.0: a value the dictionary knows by name is masked under it,
// "[REDACTED:DB_PASSWORD]" or "[REDACTED:key deploy]", whoever owns the secret
// (the owner's decision: a log is read to find a fault, and "which secret was
// that" is the question). A value with no name (a settings token, a multi-line
// variable) is "[REDACTED]" as before. The names are those of the run's own
// agency's rows and the built-in agency's, the rows whose values the
// dictionary holds: another agency's secret is not in it, so it is neither
// matched nor named.
type Redactor struct {
	dict *redactdict.Dictionary
	// entries are what dict was built from, kept so WithNames can add to them.
	entries []redactdict.Entry
	// agencyNames is agency id to name, for an owner shown beside a name.
	agencyNames map[string]string
}

// redactMask is the replacement text — one constant, owned by redactdict.
const redactMask = redactdict.Mask

// redactSkip and addRedactionValue are the shared rules (V1.1-9, PP-B4a); see
// redactdict.Skip / redactdict.AddValue. Kept as package aliases so the
// per-run builder below and its tests read the same as before AM-4a.
func redactSkip(v string) bool                           { return redactdict.Skip(v) }
func addRedactionValue(vals []string, v string) []string { return redactdict.AddValue(vals, v) }

// RunAgencyIDs is the run's owner agency, as NewRedactor takes it (2.5.1
// SG2.8). nil when it cannot be read: the dictionary then keeps every
// agency's values, which masks more, never less, and names none of them
// (2.7.0), since a name could be another agency's.
func RunAgencyIDs(ctx context.Context, db *sql.DB, traceID string) []string {
	var owner sql.NullString
	if err := db.QueryRowContext(ctx, `SELECT owner_agency FROM runs WHERE id = ?`, traceID).Scan(&owner); err != nil {
		return nil
	}
	if owner.String == "" {
		return []string{"global"}
	}
	return []string{owner.String}
}

// NewRedactor builds a Redactor for a run: all stored-secret plaintext values
// (B6's secrets.RedactionValues, which decrypts via the KEK) plus any MULTI-LINE
// env_var value for the run's scope — key material referenced by name, per the
// type comment. Single-line Variables stay visible in logs (D7). cfg may be nil
// in tests, in which case stored secrets contribute nothing.
//
// agencies are the run's (agency ids): only those agencies' and Global's
// stored values are in its dictionary (2.5.1 SG2.8). nil keeps every agency's,
// for a caller that cannot say whose the run is, and masks them all as plain
// [REDACTED] (2.7.0): with every agency's values in the dictionary, a name
// would show the run's readers another agency's secret names. What the run
// was handed is still named (WithNames), since that is the run's own.
func NewRedactor(ctx context.Context, db *sql.DB, cfg *config.Config, scope string, agencies []string, extra ...string) (*Redactor, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT value FROM env_vars WHERE scope = ? OR scope = '*'`, scope)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []redactdict.Entry
	var vals []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		// Single-line Variables are log-safe (D7) and stay visible; only a
		// multi-line value (an SSH private key a host references by name) is
		// treated as secret material.
		if strings.ContainsAny(v, "\r\n") {
			vals = addRedactionValue(vals, v)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Append stored-secret plaintext values (S14 envelope-decrypted by B6) so
	// they're masked too (S7). Best-effort: a nil cfg or missing KEK yields none.
	agencyNames := agencyNamesByID(ctx, db)
	if cfg != nil {
		named, err := secrets.RedactionNamedFor(ctx, db, cfg, agencies)
		if err != nil {
			return nil, err
		}
		for _, n := range named {
			e := namedEntry(n, agencyNames)
			if agencies == nil {
				e.Name, e.Owner = "", ""
			}
			entries = redactdict.AddEntry(entries, e)
		}
	}

	// extra carries the dispatch-time injected values the global dictionary does
	// not know: vault-source secret values and delivered SSH key material (P1.3/
	// P1.5). Per-run prompt answers, schedule env (§3.7) and job env (JC12) are
	// all deliberately NOT fed in — run inputs and variables are plaintext and
	// log-visible.
	for _, v := range extra {
		vals = addRedactionValue(vals, v)
	}

	// The unnamed values: multi-line variables above, and extra.
	for _, v := range vals {
		entries = append(entries, redactdict.Entry{Value: v})
	}

	// Longest-first ordering and the matching live in redactdict.
	return &Redactor{dict: redactdict.FromEntries(entries), entries: entries, agencyNames: agencyNames}, nil
}

// WithNames returns the redactor with these values added under their names
// (2.7.0): what the run was handed, as the resolver named it
// (runref.Resolved.RedactNames). A value already in the dictionary gains the
// name; one that was not (a secret read from an external store) is added. The
// receiver is not changed, since one redactor may be cached for several runs.
func (r *Redactor) WithNames(named []secrets.NamedValue) *Redactor {
	if r == nil || len(named) == 0 {
		return r
	}
	entries := make([]redactdict.Entry, len(r.entries), len(r.entries)+len(named))
	copy(entries, r.entries)
	for _, n := range named {
		entries = redactdict.AddEntry(entries, namedEntry(n, r.agencyNames))
	}
	return &Redactor{dict: redactdict.FromEntries(entries), entries: entries, agencyNames: r.agencyNames}
}

// namedEntry is a stored value as the dictionary shows it: a secret by its
// key, an SSH key as "key <label>", its owner by the agency's name.
func namedEntry(n secrets.NamedValue, agencyNames map[string]string) redactdict.Entry {
	name := n.Name
	if name != "" && n.Kind == secrets.NamedKey {
		name = "key " + name
	}
	owner := n.Owner
	if owner == "" {
		owner = "global"
	}
	if known, ok := agencyNames[owner]; ok {
		owner = known
	}
	return redactdict.Entry{Value: n.Value, Name: name, Owner: owner}
}

// agencyNamesByID reads every agency's name by id, the built-in agency's
// included (its name is data: agencyid.CurrentGlobalName). Best-effort: with
// no names an owner is shown by id, and only where two owners hold one value.
func agencyNamesByID(ctx context.Context, db *sql.DB) map[string]string {
	out := map[string]string{}
	rows, err := db.QueryContext(ctx, `SELECT id, name FROM agencies`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if rows.Scan(&id, &name) == nil && name != "" {
			out[id] = name
		}
	}
	return out
}

// Redact replaces all known sensitive values in p with their mask: [REDACTED],
// or [REDACTED:<name>] for a value the dictionary knows by name.
// Returns the redacted bytes. Never logs the original content (S7).
func (r *Redactor) Redact(p []byte) []byte {
	if r == nil {
		return p
	}
	return r.dict.Redact(p)
}

// noopRedactor is used when scope is empty (bootstrap/test).
var noopRedactor = &Redactor{}
