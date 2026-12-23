package secrets

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/config"
)

// SettingsColumn is one config-table column holding an EncryptString
// self-describing token. These are a DIFFERENT code path from the four-column
// envelope stores (secrets, ssh_credentials), and are what an implementation
// written only against ciphertext/nonce/wrapped_dek silently misses.
type SettingsColumn struct {
	Label  string // dotted settings path, for messages
	Table  string
	Column string
	Where  string
	// Key names the column that identifies a row, for a table that holds one
	// token PER ROW (git_repos: a token and two webhook secrets per repository).
	// Empty for a singleton, whose Where selects its one row. With a Key, Where
	// selects the rows to cover and every one of them is read, masked and
	// re-wrapped. A many-row table listed WITHOUT a Key would be read with a
	// single-row query and silently cover its first row only.
	Key string
	// JSON marks a column whose plaintext is a JSON object of strings (2.5.5
	// SM-3: a secret store's credential). Each string in it is masked on its
	// own: masked whole, the object would match no log line, and the secret
	// id or access key inside it would print in clear.
	JSON bool
}

// SettingsToken is one stored token of a SettingsColumn: the raw (still
// encrypted) value, and the Key of the row it is in ("" for a singleton).
type SettingsToken struct {
	Key   string
	Token string
}

// EncryptedSettingsColumns is the complete set, shared by `cronomicon
// rewrap-secrets` (which re-wraps each under the active KEK) and the redaction
// dictionary (which decrypts each so the value is masked wherever it is echoed).
// Adding an encrypted settings field means adding a row here, or rotation will
// silently skip it AND its value will print in clear.
//
// AM-4a: before the two consumers shared this table, the redaction side listed
// three of the seven — the GitLab webhook secret, the S3 log-storage key, the
// Vault role id and the observability bearer token were re-wrapped by rotation
// but never masked.
//
// 2.4.0: a repository is a row of git_repos (migration 1310), one per agency
// to come, so its three entries carry a Key and cover every row. The third is
// the PREVIOUS webhook secret, which a rotation keeps (and the webhook still
// accepts) for an overlap: it was on neither side of this list until now.
var EncryptedSettingsColumns = []SettingsColumn{
	{Label: LabelGitToken, Table: "git_repos", Column: "token_enc", Where: "1=1", Key: "id"},
	{Label: LabelGitWebhookSecret, Table: "git_repos", Column: "webhook_secret_enc", Where: "1=1", Key: "id"},
	{Label: LabelGitWebhookSecretPrev, Table: "git_repos", Column: "webhook_secret_prev_enc", Where: "1=1", Key: "id"},
	{Label: LabelLogStorageS3SecretKey, Table: "log_storage_config", Column: "s3_secret_key_enc", Where: "id=1"},
	{Label: LabelVaultRoleID, Table: "vault_config", Column: "role_id", Where: "id=1"},
	{Label: LabelVaultSecretID, Table: "vault_config", Column: "secret_id_enc", Where: "id=1"},
	{Label: LabelSMTPPassword, Table: "notification_config", Column: "smtp_password_enc", Where: "id=1"},
	{Label: LabelObservabilityBearer, Table: "settings", Column: "value", Where: "key='obs.bearerTokenEnc'"},
	// 2.5.1 SG2.8: a push target's URL carries the service's token. Sealed at
	// write and by settings.SealAlertTargetURLs at start; a plain URL from
	// before (or with no KEK) is not a token, and is skipped by both consumers.
	{Label: LabelAlertTargetURL, Table: "alert_targets", Column: "url", Where: "1=1", Key: "id"},
	// 2.5.5 SM-3: an agency's secret store credential, one JSON object per
	// connection. (Its two AppRole columns of 2.5.1 were dropped by migration
	// 1790, 2.5.8 SC2.)
	{Label: LabelAgencyStoreCredential, Table: "agency_vaults", Column: "credential_enc", Where: "1=1", Key: "agency_id", JSON: true},
}

// ReadSettingsTokens returns every raw (still encrypted) token stored in one
// settings column: at most one for a singleton, one per row that has a value
// for a column with a Key. An absent row, a NULL and an empty value yield
// nothing. It is the ONLY reader, for both consumers, so that neither can read
// a many-row column as if it had one row.
func ReadSettingsTokens(ctx context.Context, database *sql.DB, sc SettingsColumn) ([]SettingsToken, error) {
	key := "''"
	order := ""
	if sc.Key != "" {
		key = sc.Key
		order = " ORDER BY " + sc.Key
	}
	q := fmt.Sprintf("SELECT %s, %s FROM %s WHERE (%s) AND %s IS NOT NULL AND %s <> ''%s", //nolint:gosec // identifiers from the fixed table above
		key, sc.Column, sc.Table, sc.Where, sc.Column, sc.Column, order)
	rows, err := database.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", sc.Label, err)
	}
	defer rows.Close()
	var out []SettingsToken
	for rows.Next() {
		var t SettingsToken
		if err := rows.Scan(&t.Key, &t.Token); err != nil {
			return nil, fmt.Errorf("read %s: %w", sc.Label, err)
		}
		out = append(out, t)
		if sc.Key == "" {
			break // a singleton is one row by definition
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", sc.Label, err)
	}
	return out, nil
}

// RowLabel names one token for a message: the column's label, and the row's
// key when the column has one ("gitlab.token[global]").
func (sc SettingsColumn) RowLabel(key string) string {
	if sc.Key == "" {
		return sc.Label
	}
	return sc.Label + "[" + key + "]"
}

// RedactionReport returns every plaintext the server can decrypt from its three
// encrypted stores — stored secrets, stored SSH credentials (SK.14) and the
// encrypted settings columns (PP-L3) — plus a count of the encrypted values it
// COULD NOT decrypt: rows wrapped under a KEK version that is not configured,
// undecryptable ciphertext, or every encrypted value when no KEK is configured
// at all.
//
// The count is what distinguishes "nothing to mask" from "cannot mask" (AM-Q3):
// an empty dictionary over an empty table is complete, while an empty
// dictionary over a table of rows the KEK cannot open is a masking outage. Both
// used to return nil, nil. err is reserved for the database itself.
//
// IMPORTANT: never log or persist the returned values (S7).
func RedactionReport(ctx context.Context, database *sql.DB, cfg *config.Config) (values []string, undecryptable int, err error) {
	return redactionReport(ctx, database, cfg, nil)
}

// NamedValue is one value to mask and what it is called (2.7.0): a stored
// secret's key (Kind "secret") or an SSH key's label (Kind "key"), with the id
// of the agency that owns the row. Kind and Name are empty for a value with no
// name a log should show: an encrypted settings column (a repository's token,
// the mail relay's password).
type NamedValue struct {
	Value string
	Kind  string
	Name  string
	Owner string
}

// Kinds of a NamedValue.
const (
	NamedSecret = "secret"
	NamedKey    = "key"
)

// RedactionNamedFor is RedactionValuesFor with each stored secret's and SSH
// key's name (2.7.0), for a run's own log: a masked value says which secret it
// is. nil agencyIDs is every agency's, as RedactionValues is.
//
// IMPORTANT: never log or persist the returned values (S7).
func RedactionNamedFor(ctx context.Context, database *sql.DB, cfg *config.Config, agencyIDs []string) ([]NamedValue, error) {
	var owners map[string]bool
	if agencyIDs != nil {
		owners = map[string]bool{"global": true}
		for _, a := range agencyIDs {
			if a != "" {
				owners[a] = true
			}
		}
	}
	named, _, err := redactionNamed(ctx, database, cfg, owners)
	return named, err
}

// RedactionValuesFor is the dictionary for ONE run of the given agencies (ids)
// (2.5.1 SG2.8, SG-18): the stored secrets and SSH keys those agencies and
// Global own, the installation's encrypted settings, and of the per-agency
// settings (a repository's token, an agency's own Vault credentials) only
// those agencies'. A run's log used to be masked with every agency's values,
// so a run of one agency could test a guess at another's secret by echoing it.
// The process-wide audit dictionary is RedactionReport's, unchanged.
func RedactionValuesFor(ctx context.Context, database *sql.DB, cfg *config.Config, agencyIDs []string) ([]string, error) {
	owners := map[string]bool{"global": true}
	for _, a := range agencyIDs {
		if a != "" {
			owners[a] = true
		}
	}
	values, _, err := redactionReport(ctx, database, cfg, owners)
	return values, err
}

// settingsRowOwner is the agency a keyed settings row belongs to, or "" for an
// installation-wide (singleton) column.
func settingsRowOwner(ctx context.Context, database *sql.DB, sc SettingsColumn, key string) string {
	var owner string
	switch sc.Table {
	case "git_repos":
		_ = database.QueryRowContext(ctx, `SELECT agency_id FROM git_repos WHERE id = ?`, key).Scan(&owner)
	case "agency_vaults":
		owner = key
	case "alert_targets":
		_ = database.QueryRowContext(ctx, `SELECT owner_agency FROM alert_targets WHERE id = ?`, key).Scan(&owner)
	}
	if sc.Key != "" && owner == "" {
		return "global"
	}
	return owner
}

// redactionReport is RedactionReport, limited to the rows owners own when
// owners is not nil.
func redactionReport(ctx context.Context, database *sql.DB, cfg *config.Config, owners map[string]bool) (values []string, undecryptable int, err error) {
	named, undecryptable, err := redactionNamed(ctx, database, cfg, owners)
	if err != nil {
		return nil, 0, err
	}
	for _, n := range named {
		values = append(values, n.Value)
	}
	return values, undecryptable, nil
}

// redactionNamed is the one reader behind every redaction dictionary: each
// value with the name of its row, where the row has one a log may show.
func redactionNamed(ctx context.Context, database *sql.DB, cfg *config.Config, owners map[string]bool) (values []NamedValue, undecryptable int, err error) {
	kekCache := map[int][]byte{}
	kekFor := func(ver int) []byte {
		if k, ok := kekCache[ver]; ok {
			return k
		}
		k, kerr := loadKEKForVersion(cfg, ver)
		if kerr != nil {
			k = nil // remember the miss so we don't retry every row
		}
		kekCache[ver] = k
		return k
	}

	// The two envelope stores share one column layout. Only source='stored'
	// rows hold a value; a vault-sourced row holds a reference. A key created
	// directly as a credential has NO backing secret row, so without the second
	// table that private key would never enter the dictionary.
	for _, table := range []string{"secrets", "ssh_credentials"} {
		nameCol, kind := "key", NamedSecret
		if table == "ssh_credentials" {
			nameCol, kind = "label", NamedKey
		}
		rows, qerr := database.QueryContext(ctx,
			`SELECT id, ciphertext, nonce, wrapped_dek, COALESCE(kek_version, 1), `+agencyid.Owner("owner_agency")+`, seal_format, COALESCE(`+nameCol+`, '') FROM `+table+
				` WHERE source='stored' AND ciphertext IS NOT NULL`)
		if qerr != nil {
			if table == "secrets" {
				return nil, 0, fmt.Errorf("query %s for redaction: %w", table, qerr)
			}
			continue // a missing ssh_credentials table (schema upgrade in progress) must not fail the secrets above
		}
		for rows.Next() {
			var ciphertext, nonce, wrappedDEK []byte
			var kekVer, format int
			var id, owner, name string
			if serr := rows.Scan(&id, &ciphertext, &nonce, &wrappedDEK, &kekVer, &owner, &format, &name); serr != nil {
				undecryptable++
				continue
			}
			if owners != nil && !owners[owner] {
				continue
			}
			kek := kekFor(kekVer)
			if kek == nil {
				undecryptable++
				continue
			}
			var ad []byte
			if format == SealBound {
				ad = []byte(RowBinding(table, id))
			} else if UnboundSealsRefused() {
				undecryptable++
				continue
			}
			plain, derr := envelopeDecryptAD(kek, ciphertext, nonce, wrappedDEK, ad)
			if derr != nil {
				undecryptable++
				continue
			}
			if len(plain) > 0 {
				values = append(values, NamedValue{Value: string(plain), Kind: kind, Name: name, Owner: owner})
			}
		}
		rerr := rows.Err()
		rows.Close()
		if rerr != nil {
			return nil, 0, fmt.Errorf("read %s for redaction: %w", table, rerr)
		}
	}

	// The encrypted settings columns (PP-L3): integration credentials that a
	// git clone error or a Vault client error can print. A missing table or
	// column (schema upgrade in progress) is skipped; an unreadable token counts.
	for _, sc := range EncryptedSettingsColumns {
		toks, terr := ReadSettingsTokens(ctx, database, sc)
		if terr != nil {
			continue
		}
		for _, t := range toks {
			if _, isToken := TokenKEKVersion(t.Token); !isToken {
				continue // an un-encrypted legacy value set by hand; not ours to count
			}
			if owners != nil && sc.Key != "" && !owners[settingsRowOwner(ctx, database, sc, t.Key)] {
				continue
			}
			plain, derr := DecryptSetting(cfg, sc.Binding(t.Key), t.Token)
			if derr != nil {
				undecryptable++
				continue
			}
			// Unnamed on purpose: a settings token is no secret of the Env Vars
			// page, and its label is a dotted path with a row id in it.
			for _, v := range settingsValues(sc, plain) {
				values = append(values, NamedValue{Value: v})
			}
		}
	}
	return values, undecryptable, nil
}

// changeHook is called after any write that changes what RedactionReport would
// return: a secret, SSH credential or encrypted settings column written,
// rotated or deleted, and env_vars (whose multi-line values are key material).
// It lives here, not in the package that consumes it, because every writer of
// those stores already imports secrets and the consumer (redactdict) imports
// secrets too — a hook in the consumer would be an import cycle.
var changeHook atomic.Pointer[func()]

// SetRedactionChangeHook installs the function RedactionSourceChanged calls.
// Nil removes it. Installed once by main; tests install and restore their own.
func SetRedactionChangeHook(f func()) {
	if f == nil {
		changeHook.Store(nil)
		return
	}
	changeHook.Store(&f)
}

// RedactionSourceChanged is called by every writer of a redaction source AFTER
// its write is committed. Calling it inside the writer's transaction is the
// documented mistake: a rebuild that reads before the commit sees the old row.
// The set of writers that must call it is pinned by
// redactdict.TestEveryRedactionSourceWriterNotifies.
func RedactionSourceChanged() {
	if p := changeHook.Load(); p != nil {
		(*p)()
	}
}

// settingsValues is what one decrypted settings token adds to the dictionary:
// the value, or for a JSON column each non-empty string in its object. A JSON
// column whose plaintext is not such an object is masked whole, so nothing is
// left out.
func settingsValues(sc SettingsColumn, plain string) []string {
	if plain == "" {
		return nil
	}
	if !sc.JSON {
		return []string{plain}
	}
	var obj map[string]string
	if err := json.Unmarshal([]byte(plain), &obj); err != nil {
		return []string{plain}
	}
	var out []string
	for _, v := range obj {
		if v != "" {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}
