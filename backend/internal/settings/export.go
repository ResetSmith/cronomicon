package settings

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"golang.org/x/crypto/ssh"
	"io"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
)

// AuditRow is a unified row for export purposes.
type AuditRow struct {
	Source   string `json:"source"`
	At       string `json:"at"`
	Actor    string `json:"actor"`
	Category string `json:"category,omitempty"`
	Action   string `json:"action,omitempty"`
	Target   string `json:"target,omitempty"`
	Details  string `json:"details,omitempty"`
	Status   string `json:"status,omitempty"`
	TraceID  string `json:"traceId,omitempty"`
	// ActingAgency is the agency a global administrator was working in when
	// they made a configuration change (2.4.4); empty otherwise.
	ActingAgency string `json:"actingAgency,omitempty"`
	// Agency is the agency the row is of (2.5.0 C1): an audit row's object's,
	// a run's owner, a push's repository's, a host-key decision's runner's.
	Agency string `json:"agency,omitempty"`
}

// ExportScope is what an export may contain (2.5.0 C1, CF-5): everything for
// a global administrator; for an agency's administrator, the rows of the
// agencies they administer and no authentication events.
type ExportScope struct {
	All        bool
	Agencies   []string
	AuthEvents bool
}

// exportOwner is the agency each exported source's row is of, by the no-owner
// rule; filtered on when the scope is not All.
var exportOwner = map[string]string{
	"change_log": agencyid.ColumnOwnerSQL("change_log", "agency_id"),
	"activity":   agencyid.ColumnOwnerSQL("activity", "agency_id"),
	"runs":       agencyid.ColumnOwnerSQL("runs", "owner_agency"),
	"schedule_pushes": agencyid.Owner(
		`(SELECT g.agency_id FROM git_repos g WHERE g.id = schedule_pushes.repo_id)`),
	"host_key_ledger": agencyid.Owner(
		`(SELECT ru.owner_agency FROM runners ru WHERE ru.id = host_key_ledger.runner_id)`),
	"auth_events": `'` + agencyid.Global + `'`,
	// 2.5.8 SC-11: the issuing agency's (never the administration's).
	"ssh_cert_issuances": "ssh_cert_issuances.agency_id",
}

// ExportAudit streams the requested audit events to w as CSV or JSON. Rows are
// read and written one at a time so a full-table export (no from/to bounds)
// stays flat on memory (CC.10) instead of buffering every change_log / activity
// / runs / schedule_pushes row before marshaling. Sources are emitted in a fixed
// order, each ordered by its own timestamp column.
//
// Because the body is streamed, the caller must have already written the
// response status + headers: a mid-stream failure cannot roll the status back,
// so the returned error is for logging only (the partial body signals the
// truncation to the operator).
func ExportAudit(ctx context.Context, database *sql.DB, w io.Writer, from, to string, eventTypes []string, format string, scope ExportScope) error {
	typeSet := map[string]bool{}
	for _, t := range eventTypes {
		typeSet[t] = true
	}
	all := len(typeSet) == 0

	sources := []struct {
		include bool
		stream  func(context.Context, *sql.DB, string, string, ExportScope, func(AuditRow) error) error
	}{
		{all || typeSet["configChanges"], streamChangeLog},
		{all || typeSet["activity"], streamActivity},
		{all || typeSet["executions"], streamRuns},
		{all || typeSet["schedulePushes"], streamSchedulePushes},
		// LU-9: authEvents used to be a pure alias for configChanges — selecting it
		// alone returned every config change and not one auth event, because no
		// auth event was recorded anywhere. It now streams the table that actually
		// holds them.
		{(all || typeSet["authEvents"]) && (scope.All || scope.AuthEvents), streamAuthEvents},
		// SB: the host-key ledger. The change log carries one row per BATCH; this
		// is the batch's contents, one row per key, so an export answers "which
		// keys, for which hosts, on which runner" without a second lookup.
		{all || typeSet["hostKeys"], streamHostKeyLedger},
		// 2.5.8 SC-11: the SSH certificate issuance ledger, one row per
		// certificate signed.
		{all || typeSet["sshCertificates"], streamSSHIssuances},
	}

	if format == "csv" {
		cw := csv.NewWriter(w)
		if err := cw.Write([]string{"source", "at", "actor", "category", "action", "target", "details", "status", "traceId", "actingAgency", "agency"}); err != nil {
			return err
		}
		emit := func(r AuditRow) error {
			return cw.Write([]string{r.Source, r.At, r.Actor, r.Category, r.Action, r.Target, r.Details, r.Status, r.TraceID, r.ActingAgency, r.Agency})
		}
		for _, src := range sources {
			if !src.include {
				continue
			}
			if err := src.stream(ctx, database, from, to, scope, emit); err != nil {
				cw.Flush()
				return err
			}
		}
		cw.Flush()
		return cw.Error()
	}

	// JSON array, marshaled one row at a time (empty ⇒ "[]"). For a non-empty
	// export this is byte-identical to json.Marshal of the equivalent slice.
	if _, err := io.WriteString(w, "["); err != nil {
		return err
	}
	first := true
	emit := func(r AuditRow) error {
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if !first {
			if _, err := io.WriteString(w, ","); err != nil {
				return err
			}
		}
		first = false
		_, err = w.Write(b)
		return err
	}
	for _, src := range sources {
		if !src.include {
			continue
		}
		if err := src.stream(ctx, database, from, to, scope, emit); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "]")
	return err
}

// streamTable runs a date-filtered, date-ordered query over one audit table and
// calls emit for each row mapped to an AuditRow — the shared core that replaced
// the four copy-pasted query/scan functions.
func streamTable(ctx context.Context, database *sql.DB, table, dateCol, cols string,
	scan func(*sql.Rows) (AuditRow, error), from, to string, scope ExportScope, emit func(AuditRow) error) error {
	owner := exportOwner[table]
	q := "SELECT " + cols + ", " + owner + " FROM " + table
	args, where := buildDateRange(from, to, dateCol)
	if !scope.All {
		in := "1 = 0" // an administrator of no agency exports nothing
		if len(scope.Agencies) > 0 {
			in = owner + " IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(scope.Agencies)), ", ") + ")"
			for _, a := range scope.Agencies {
				args = append(args, a)
			}
		}
		if where != "" {
			where += " AND "
		}
		where += in
	}
	if where != "" {
		q += " WHERE " + where
	}
	q += " ORDER BY " + dateCol
	rows, err := database.QueryContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("query %s: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return err
		}
		if err := emit(r); err != nil {
			return err
		}
	}
	return rows.Err()
}

func streamChangeLog(ctx context.Context, database *sql.DB, from, to string, scope ExportScope, emit func(AuditRow) error) error {
	return streamTable(ctx, database, "change_log", "at", "at, actor, category, action, target, details, acting_agency",
		func(rows *sql.Rows) (AuditRow, error) {
			var r AuditRow
			var target, details, category, acting sql.NullString
			if err := rows.Scan(&r.At, &r.Actor, &category, &r.Action, &target, &details, &acting, &r.Agency); err != nil {
				return r, err
			}
			r.ActingAgency = acting.String
			r.Source = "change_log"
			r.Category = category.String
			r.Target = target.String
			r.Details = details.String
			return r, nil
		}, from, to, scope, emit)
}

func streamActivity(ctx context.Context, database *sql.DB, from, to string, scope ExportScope, emit func(AuditRow) error) error {
	return streamTable(ctx, database, "activity", "at", "at, actor, kind, summary, details, trace_id",
		func(rows *sql.Rows) (AuditRow, error) {
			var r AuditRow
			var summary, details, traceID sql.NullString
			if err := rows.Scan(&r.At, &r.Actor, &r.Category, &summary, &details, &traceID, &r.Agency); err != nil {
				return r, err
			}
			r.Source = "activity"
			r.Action = summary.String
			r.Details = details.String
			r.TraceID = traceID.String
			return r, nil
		}, from, to, scope, emit)
}

func streamRuns(ctx context.Context, database *sql.DB, from, to string, scope ExportScope, emit func(AuditRow) error) error {
	return streamTable(ctx, database, "runs", "created_at", "created_at, triggered_by, job_name, status, id",
		func(rows *sql.Rows) (AuditRow, error) {
			var r AuditRow
			if err := rows.Scan(&r.At, &r.Actor, &r.Target, &r.Status, &r.TraceID, &r.Agency); err != nil {
				return r, err
			}
			r.Source = "runs"
			r.Category = "executions"
			r.Action = "run"
			return r, nil
		}, from, to, scope, emit)
}

func streamSchedulePushes(ctx context.Context, database *sql.DB, from, to string, scope ExportScope, emit func(AuditRow) error) error {
	return streamTable(ctx, database, "schedule_pushes", "at", "at, actor, schedule_file, status, details",
		func(rows *sql.Rows) (AuditRow, error) {
			var r AuditRow
			var details sql.NullString
			if err := rows.Scan(&r.At, &r.Actor, &r.Target, &r.Status, &details, &r.Agency); err != nil {
				return r, err
			}
			r.Source = "schedule_pushes"
			r.Category = "schedulePushes"
			r.Action = "push"
			r.Details = details.String
			return r, nil
		}, from, to, scope, emit)
}

// streamAuthEvents exports the authentication/authorization trail (LU-9).
//
// The two address columns are folded into Details rather than given AuditRow
// columns of their own: AuditRow is a UNION shape across four dissimilar tables
// and its CSV header is a stable contract, so widening it for one source would
// add two permanently-empty columns to every other row. The addresses are the
// detail of an auth event, which is exactly what Details is for.
func streamAuthEvents(ctx context.Context, database *sql.DB, from, to string, scope ExportScope, emit func(AuditRow) error) error {
	return streamTable(ctx, database, "auth_events", "at",
		"at, actor, kind, outcome, reason, target, remote_addr, client_ip, user_agent, details",
		func(rows *sql.Rows) (AuditRow, error) {
			var r AuditRow
			var actor, reason, target, remoteAddr, clientIP, userAgent, details sql.NullString
			if err := rows.Scan(&r.At, &actor, &r.Action, &r.Status, &reason, &target,
				&remoteAddr, &clientIP, &userAgent, &details, &r.Agency); err != nil {
				return r, err
			}
			r.Source = "auth_events"
			r.Category = "authEvents"
			// A NULL actor is legal and meaningful here — a failed login before any
			// identity was established. Rendering it as an explicit marker beats an
			// empty cell an auditor has to guess at.
			r.Actor = actor.String
			if r.Actor == "" {
				r.Actor = "(unauthenticated)"
			}
			r.Target = target.String
			r.Details = joinDetails(
				kv("reason", reason.String),
				kv("remoteAddr", remoteAddr.String),
				kv("clientIp", clientIP.String),
				kv("userAgent", userAgent.String),
				details.String,
			)
			return r, nil
		}, from, to, scope, emit)
}

// streamHostKeyLedger exports every host-key decision (SB). Like the auth
// trail, what is particular to it is folded into Details rather than widening
// the shared row. Status says whether the key is in force NOW, which is what an
// auditor reading an approval most wants to know and cannot tell from the
// approval's own date.
func streamHostKeyLedger(ctx context.Context, database *sql.DB, from, to string, scope ExportScope, emit func(AuditRow) error) error {
	return streamTable(ctx, database, "host_key_ledger", "decided_at",
		`decided_at, actor, decision, runner_name, host, host_name, scope_name, key_type, fingerprint,
		 source, previous_fingerprint, batch_id, matched_server_pin, superseded_at`,
		func(rows *sql.Rows) (AuditRow, error) {
			var r AuditRow
			var runner, host, keyType, fingerprint, source, batch string
			var hostName, scope, previous, superseded sql.NullString
			var matched bool
			if err := rows.Scan(&r.At, &r.Actor, &r.Action, &runner, &host, &hostName, &scope, &keyType,
				&fingerprint, &source, &previous, &batch, &matched, &superseded, &r.Agency); err != nil {
				return r, err
			}
			r.Source = "host_key_ledger"
			r.Category = "hostKeys"
			r.Target = "runner:" + runner
			pin := ""
			if matched {
				pin = "matchedServerPin=true"
			}
			r.Details = joinDetails(
				kv("host", host), kv("hostName", hostName.String), kv("scope", scope.String),
				kv("keyType", keyType), kv("fingerprint", fingerprint), kv("source", source),
				kv("replaced", previous.String), pin, kv("batch", batch),
			)
			switch {
			case r.Action != "approved":
			case superseded.Valid:
				r.Status = "superseded"
			default:
				r.Status = "in-force"
			}
			return r, nil
		}, from, to, scope, emit)
}

// streamSSHIssuances exports the SSH certificate issuance ledger (2.5.8
// SC-11). The target is the runner; Details folds in what the certificate
// was; Status is "revoked" when a revoke stamped it.
func streamSSHIssuances(ctx context.Context, database *sql.DB, from, to string, scope ExportScope, emit func(AuditRow) error) error {
	return streamTable(ctx, database, "ssh_cert_issuances", "at",
		`at, purpose, issuer, slot, ca_fingerprint, serial, COALESCE(store_serial, ''), key_id, public_key, principals, extensions,
		 source_addresses, valid_after, valid_before, COALESCE(trace_id, ''), COALESCE(runner_id, ''), COALESCE(runner_name, ''),
		 COALESCE(job_uid, ''), COALESCE(job_name, ''), COALESCE(scope_id, ''), COALESCE(scope_name, ''), COALESCE(test_id, ''),
		 COALESCE(revoked_at, ''), COALESCE(revoked_by, '')`,
		func(rows *sql.Rows) (AuditRow, error) {
			var r AuditRow
			var issuer, slot, ca, serial, storeSerial, keyID, pubKey, principals, ext, sources, after, before string
			var runnerID, runner, jobUID, job, scopeID, scopeName, test, revokedAt, revokedBy string
			if err := rows.Scan(&r.At, &r.Action, &issuer, &slot, &ca, &serial, &storeSerial, &keyID, &pubKey, &principals, &ext,
				&sources, &after, &before, &r.TraceID, &runnerID, &runner, &jobUID, &job, &scopeID, &scopeName, &test,
				&revokedAt, &revokedBy, &r.Agency); err != nil {
				return r, err
			}
			keyFP := ""
			if k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pubKey)); err == nil {
				keyFP = ssh.FingerprintSHA256(k)
			}
			r.Source = "ssh_cert_issuances"
			r.Category = "sshCertificates"
			r.Actor = "system"
			r.Target = "runner:" + runner
			r.Details = joinDetails(
				kv("issuer", issuer), kv("slot", slot), kv("ca", ca), kv("serial", serial), kv("storeSerial", storeSerial),
				kv("keyId", keyID), kv("principals", principals), kv("extensions", ext), kv("sourceAddresses", sources),
				kv("validAfter", after), kv("validBefore", before), kv("key", keyFP), kv("runnerId", runnerID),
				kv("job", job), kv("jobUid", jobUID), kv("scope", scopeName), kv("scopeId", scopeID), kv("test", test),
				kv("revokedAt", revokedAt), kv("revokedBy", revokedBy),
			)
			if revokedAt != "" {
				r.Status = "revoked"
			}
			return r, nil
		}, from, to, scope, emit)
}

func kv(k, v string) string {
	if v == "" {
		return ""
	}
	return k + "=" + v
}

func joinDetails(parts ...string) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

func buildDateRange(from, to, col string) ([]any, string) {
	var args []any
	var clauses []string
	if from != "" {
		clauses = append(clauses, col+" >= ?")
		args = append(args, from)
	}
	if to != "" {
		clauses = append(clauses, col+" < ?")
		args = append(args, to)
	}
	return args, strings.Join(clauses, " AND ")
}
