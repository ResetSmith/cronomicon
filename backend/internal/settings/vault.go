package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/internal/secretstore"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

type VaultConfig struct {
	Addr       string `json:"addr"`
	AuthMethod string `json:"authMethod"`       // approle | token
	RoleId     string `json:"roleId,omitempty"` // AppRole only; unused under token auth
	RoleIdSet  bool   `json:"roleIdSet"`
	// SecretId is write-only and carries whichever credential the auth method
	// needs: the AppRole secret_id, or the Vault token under token auth.
	SecretId       string  `json:"secretId,omitempty"`
	SecretIdSet    bool    `json:"secretIdSet"`
	Namespace      *string `json:"namespace"`
	Status         string  `json:"status"` // ok | degraded | unconfigured
	LastModifiedBy string  `json:"lastModifiedBy,omitempty"`
	LastModifiedAt string  `json:"lastModifiedAt,omitempty"`
	// Source says which connection is in force (2.7.2 B2): "environment" when
	// CRONOMICON_VAULT_ADDR and an AppRole are both set (ResolveVaultRuntime's
	// rule), else "stored". Every other field above is the STORED row's,
	// whichever is in force, so a save of what was read changes nothing.
	Source string `json:"source"`
	// EnvironmentAddr is CRONOMICON_VAULT_ADDR when it is set: in force when
	// Source is "environment", ignored (no AppRole beside it) when "stored".
	EnvironmentAddr string `json:"environmentAddr,omitempty"`
	// EnvironmentNamespace is CRONOMICON_VAULT_NAMESPACE when it is set. Unlike
	// the address it is in force on its own, whichever connection is
	// (ResolveVaultNamespace), so while it is set Namespace above, the stored
	// one, is not used. Reported so the card does not show a namespace no
	// request sends (2.7.2, B2's namespace half).
	EnvironmentNamespace string `json:"environmentNamespace,omitempty"`
}

// VaultSourceEnvironment and VaultSourceStored are VaultConfig.Source's values.
const (
	VaultSourceEnvironment = "environment"
	VaultSourceStored      = "stored"
)

// GetVaultConfig reads the vault_config singleton.
func GetVaultConfig(ctx context.Context, database *sql.DB, appCfg *config.Config) (*VaultConfig, error) {
	row := database.QueryRowContext(ctx, `
		SELECT addr, auth_method, role_id, secret_id_enc, namespace,
		       last_modified_by, last_modified_at
		FROM vault_config WHERE id=1`)
	var addr, authMethod, roleId, secretIdEnc, namespace, lastModBy, lastModAt sql.NullString

	var dbExists = true
	if err := row.Scan(&addr, &authMethod, &roleId, &secretIdEnc, &namespace, &lastModBy, &lastModAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			dbExists = false
		} else {
			return nil, fmt.Errorf("read vault_config: %w", err)
		}
	}

	cfg := &VaultConfig{
		AuthMethod: "approle",
		Status:     "unconfigured",
	}

	if dbExists {
		cfg.Addr = addr.String
		cfg.AuthMethod = kvStrOr(authMethod.String, "approle")
		cfg.LastModifiedBy = lastModBy.String
		cfg.LastModifiedAt = lastModAt.String
		if namespace.Valid {
			val := namespace.String
			cfg.Namespace = &val
		}

		if roleId.Valid && roleId.String != "" {
			decrypted, err := secrets.DecryptSetting(appCfg, secrets.SettingsBinding(secrets.LabelVaultRoleID, ""), roleId.String)
			if err == nil {
				cfg.RoleId = decrypted
				cfg.RoleIdSet = true
			}
		}
		if secretIdEnc.Valid && secretIdEnc.String != "" {
			cfg.SecretIdSet = true
		}
	}

	// 2.7.2 (B2): the fields above are the stored row's and stay so. They used
	// to be overlaid with the environment field by field, an address alone
	// included, while ResolveVaultRuntime uses the environment only when the
	// address AND an AppRole are both set: the card showed (and health-checked)
	// a connection no run used, and saving what it showed wrote the
	// environment's address into vault_config. Which connection is in force is
	// Source; the status is the health of THAT connection.
	cfg.EnvironmentAddr = appCfg.VaultAddr
	cfg.EnvironmentNamespace = appCfg.VaultNamespace
	var addrInForce, methodInForce, roleInForce, secretInForce string
	if envRoleID, envSecretID, envOk := appCfg.VaultAppRole(); envOk {
		cfg.Source = VaultSourceEnvironment
		addrInForce, methodInForce, roleInForce, secretInForce = appCfg.VaultAddr, "approle", envRoleID, envSecretID
	} else {
		cfg.Source = VaultSourceStored
		addrInForce, methodInForce, roleInForce = cfg.Addr, cfg.AuthMethod, cfg.RoleId
		if secretIdEnc.Valid && secretIdEnc.String != "" {
			if decrypted, err := secrets.DecryptSetting(appCfg, secrets.SettingsBinding(secrets.LabelVaultSecretID, ""), secretIdEnc.String); err == nil {
				secretInForce = decrypted
			}
		}
	}
	cfg.Status = checkVaultStatus(addrInForce, methodInForce, roleInForce, secretInForce, appCfg.VaultCAFile,
		httpx.EgressPolicy{AllowPrivate: appCfg.OutboundAllowPrivate, AllowLoopback: appCfg.OutboundAllowLoopback})

	return cfg, nil
}

// UpdateVaultConfig updates the vault_config singleton.
func UpdateVaultConfig(ctx context.Context, database *sql.DB, appCfg *config.Config, inp VaultConfig, actor string) (*VaultConfig, error) {
	now := timetext.Now()

	// Validate before the SQL CHECK constraint can turn a bad enum into a 500.
	if inp.AuthMethod != "" && inp.AuthMethod != "approle" && inp.AuthMethod != "token" {
		return nil, &ValidationError{Field: "authMethod", Message: "authMethod must be 'approle' or 'token'"}
	}
	if inp.AuthMethod == "" {
		inp.AuthMethod = "approle"
	}

	// Read the current row once: both credentials are "leave blank to keep the
	// stored value", and the stored auth method decides whether keeping it is even
	// meaningful (see below).
	var prevAuth, prevRole, prevSecret sql.NullString
	err := database.QueryRowContext(ctx,
		`SELECT auth_method, role_id, secret_id_enc FROM vault_config WHERE id=1`).
		Scan(&prevAuth, &prevRole, &prevSecret)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("read existing vault_config: %w", err)
	}
	// A stored credential belongs to the auth method it was entered under: an
	// AppRole secret_id is not a Vault token. Carrying it across a method switch
	// would wire a client that 403s on every read with no hint why, so a switch
	// requires the operator to supply the new credential.
	methodChanged := prevAuth.Valid && prevAuth.String != "" && prevAuth.String != inp.AuthMethod

	// role_id is NOT NULL with a '' default (migration 060), so it must be bound as
	// a string and never as a nil *string: token auth sends no role ID, and binding
	// NULL failed the constraint on every first save under token auth (a column
	// DEFAULT does not apply when a value is supplied explicitly).
	var roleIdEnc string
	if inp.RoleId != "" {
		token, encErr := secrets.EncryptSetting(appCfg, secrets.SettingsBinding(secrets.LabelVaultRoleID, ""), inp.RoleId)
		if encErr != nil {
			return nil, fmt.Errorf("encrypt RoleId: %w", encErr)
		}
		roleIdEnc = token
	} else {
		roleIdEnc = prevRole.String
	}

	var secretIdEnc *string
	if inp.SecretId != "" {
		token, encErr := secrets.EncryptSetting(appCfg, secrets.SettingsBinding(secrets.LabelVaultSecretID, ""), inp.SecretId)
		if encErr != nil {
			return nil, fmt.Errorf("encrypt SecretId: %w", encErr)
		}
		secretIdEnc = &token
	} else if !methodChanged && prevSecret.Valid && prevSecret.String != "" {
		secretIdEnc = &prevSecret.String
	}

	var nsVal *string
	if inp.Namespace != nil && *inp.Namespace != "" {
		nsVal = inp.Namespace
	}

	_, err = database.ExecContext(ctx, `
		INSERT INTO vault_config
		  (id, addr, auth_method, role_id, secret_id_enc, namespace, last_modified_by, last_modified_at)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
		  addr=excluded.addr, auth_method=excluded.auth_method,
		  role_id=excluded.role_id, secret_id_enc=excluded.secret_id_enc,
		  namespace=excluded.namespace,
		  last_modified_by=excluded.last_modified_by, last_modified_at=excluded.last_modified_at`,
		inp.Addr, inp.AuthMethod, roleIdEnc, secretIdEnc, nsVal, actor, now,
	)
	if err != nil {
		return nil, fmt.Errorf("upsert vault_config: %w", err)
	}

	secrets.RedactionSourceChanged() // AM-4b: before the audit row, which the dictionary must already cover
	_ = WriteChangeLog(ctx, database, agencyid.Global, actor, "Settings", "updated", "HashiCorp Vault Connection", "")
	return GetVaultConfig(ctx, database, appCfg)
}

// vaultCredsComplete reports whether the credentials for authMethod are fully
// present. Token auth needs only the token (carried in the secret_id slot, the
// same write-only field the UI collects it in); AppRole needs both halves. This
// is the single definition of "configured" shared by the settings status badge
// and ResolveVaultRuntime, so the badge cannot say ok while the client stays a
// stub, or vice versa.
func vaultCredsComplete(authMethod, roleID, secretID string) bool {
	if authMethod == "token" {
		return secretID != ""
	}
	return roleID != "" && secretID != ""
}

// checkVaultStatus probes Vault's unauthenticated sys/health endpoint. A real
// AppRole login here would mint a fresh Vault token on every settings-page
// view (token sprawl); sys/health answers reachability without authenticating.
// 200 = active, 429 = standby — both reachable and serviceable.
func checkVaultStatus(addr, authMethod, roleID, secretID, caFile string, egress httpx.EgressPolicy) string {
	if addr == "" || !vaultCredsComplete(authMethod, roleID, secretID) {
		return "unconfigured"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	// SU-7: guard egress (SSRF) — the probe dials the operator-configured Vault addr.
	// Also honor CRONOMICON_VAULT_CA_FILE, which this probe previously ignored (it fell
	// back to system roots, inconsistent with the KV client) — a private-CA Vault
	// would then always read "degraded".
	if caFile != "" {
		if tr, err := secrets.CATransport(caFile); err == nil {
			client.Transport = httpx.SafeTransport(tr, egress)
		} else {
			client.Transport = httpx.SafeTransport(nil, egress)
		}
	} else {
		client.Transport = httpx.SafeTransport(nil, egress)
	}
	url := strings.TrimRight(addr, "/") + "/v1/sys/health"
	resp, err := client.Get(url)
	if err != nil {
		return "degraded"
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusTooManyRequests {
		return "ok"
	}
	return "degraded"
}

// VaultEnvironmentAddrIgnored reports whether CRONOMICON_VAULT_ADDR is set
// with no AppRole beside it (2.7.2 B2). The environment is in force only with
// both (ResolveVaultRuntime), so the stored connection is used and the address
// is ignored: start-up says so, and so does Settings → Installation secret
// store. (config.VaultAppRole ignores an AppRole without the address, so the
// address alone is the one partly set case.)
func VaultEnvironmentAddrIgnored(appCfg *config.Config) bool {
	if appCfg == nil || appCfg.VaultAddr == "" {
		return false
	}
	_, _, envOk := appCfg.VaultAppRole()
	return !envOk
}

// VaultRuntime is the effective Vault connection Cronomicon should use: the
// credentials plus the auth method that gives them meaning. Under AuthMethod
// "token", SecretID holds the Vault token and RoleID is empty.
type VaultRuntime struct {
	Addr       string
	AuthMethod string // approle | token
	RoleID     string
	SecretID   string
}

// ResolveVaultRuntime returns the effective Vault credentials for wiring the
// client: env (CRONOMICON_VAULT_*) wins when fully set (E.3 precedence, and is
// always AppRole); otherwise the DB-backed vault_config is used with its stored
// auth method. ok is false when neither source yields an addr plus the
// credentials that method requires — Vault operations then fail "unavailable"
// (decision #8). The dynamic client re-runs this per operation, so a
// vault_config change takes effect on the next Vault operation, no restart.
func ResolveVaultRuntime(ctx context.Context, database *sql.DB, appCfg *config.Config) (rt VaultRuntime, ok bool) {
	if envRole, envSecret, envOk := appCfg.VaultAppRole(); envOk && appCfg.VaultAddr != "" {
		return VaultRuntime{Addr: appCfg.VaultAddr, AuthMethod: "approle", RoleID: envRole, SecretID: envSecret}, true
	}

	row := database.QueryRowContext(ctx, `
		SELECT addr, auth_method, role_id, secret_id_enc FROM vault_config WHERE id=1`)
	var dbAddr, authMethod, roleIDEnc, secretIDEnc sql.NullString
	if err := row.Scan(&dbAddr, &authMethod, &roleIDEnc, &secretIDEnc); err != nil {
		return VaultRuntime{}, false
	}
	method := kvStrOr(authMethod.String, "approle")
	if dbAddr.String == "" {
		return VaultRuntime{}, false
	}
	// Decrypt what the method needs. Token auth stores nothing in role_id, so a
	// blank/absent role there is normal, not a misconfiguration.
	var role string
	if method != "token" {
		if !roleIDEnc.Valid || roleIDEnc.String == "" {
			return VaultRuntime{}, false
		}
		decrypted, err := secrets.DecryptSetting(appCfg, secrets.SettingsBinding(secrets.LabelVaultRoleID, ""), roleIDEnc.String)
		if err != nil {
			return VaultRuntime{}, false
		}
		role = decrypted
	}
	if !secretIDEnc.Valid || secretIDEnc.String == "" {
		return VaultRuntime{}, false
	}
	secret, err := secrets.DecryptSetting(appCfg, secrets.SettingsBinding(secrets.LabelVaultSecretID, ""), secretIDEnc.String)
	if err != nil {
		return VaultRuntime{}, false
	}
	if !vaultCredsComplete(method, role, secret) {
		return VaultRuntime{}, false
	}
	return VaultRuntime{Addr: dbAddr.String, AuthMethod: method, RoleID: role, SecretID: secret}, true
}

// ResolveVaultNamespace returns the effective Vault namespace for the client's
// X-Vault-Namespace header (D4): env (CRONOMICON_VAULT_NAMESPACE) wins when set,
// otherwise the DB-backed vault_config.namespace. Empty ⇒ no namespace header
// (single-namespace / OSS Vault) — the dormant-until-configured default.
func ResolveVaultNamespace(ctx context.Context, database *sql.DB, appCfg *config.Config) string {
	if appCfg.VaultNamespace != "" {
		return appCfg.VaultNamespace
	}
	var ns sql.NullString
	if err := database.QueryRowContext(ctx,
		`SELECT namespace FROM vault_config WHERE id=1`).Scan(&ns); err != nil {
		return ""
	}
	return strings.TrimSpace(ns.String)
}

// vaultClientCache is the process-wide, config-keyed cache of the wired Vault
// client (H4). WireVaultClient is called from every subsystem that resolves
// vault-source rows (API server, SSH executor, runner, SSH-key backfill, and the
// probe-only executor), and each previously built its OWN httpVaultClient. With
// CRONOMICON_VAULT_SECRET_ID_WRAPPED=true the wrapping token is single-use: whichever
// client unwrapped it first won, and every other client 400'd forever on its own
// resolveSecretID — so the losing executor failed closed on every vault-source
// run. Caching by resolved config makes all callers with the same config (the
// only real case at runtime) share ONE client and ONE unwrap; distinct configs
// (e.g. per-test mock Vaults on distinct addresses) still get distinct clients, so
// there is no cross-test bleed.
var (
	vaultClientMu    sync.Mutex
	vaultClientCache = map[string]secrets.VaultClient{}
	// vaultClientErrKeys dedupes the invalid-hardening-config error log by config
	// key: the dynamic client re-resolves per operation, and a persistently bad
	// config (e.g. unreadable CA bundle) must not emit one error line per secret
	// resolution. The build is still retried every time — the CA FILE may be fixed
	// in place without the key (its path) changing — only the logging is once-per-key.
	vaultClientErrKeys = map[string]bool{}
	// vaultClientSlots is the key each connection last used (2.5.1 SG3.2):
	// "installation", and "agency:<id>" for each agency's own Vault. When a
	// slot's key changes (a rotated secret id, another address), the client
	// built for the old key is dropped, so the cache holds one client per
	// connection instead of one per configuration it has ever seen.
	vaultClientSlots = map[string]string{}
)

// cacheVaultClientLocked records vc under key for slot and drops the client
// the slot held before. vaultClientMu must be held.
func cacheVaultClientLocked(slot, key string, vc secrets.VaultClient) {
	if old, ok := vaultClientSlots[slot]; ok && old != key {
		delete(vaultClientCache, old)
		delete(vaultClientErrKeys, old)
	}
	vaultClientSlots[slot] = key
	vaultClientCache[key] = vc
}

// WireVaultClient attaches the app's Vault client to sec: a dynamic client that
// resolves the CURRENT env-or-DB credentials (ResolveVaultRuntime: AppRole, or a
// static token when the stored auth method says so) plus the D4 hardening knobs
// (namespace, private CA, wrapped secret_id) on every Vault operation. Shared by
// the API server, the SSH executor, AND the runner so all three resolve
// vault-source rows (secrets and, per P2.4, SSH credentials) through an
// identically-configured client rather than each building its own. The underlying
// client is a process singleton keyed on the resolved config (H4), so a
// response-wrapped secret_id is unwrapped exactly once no matter how many
// subsystems wire a client — while a vault_config CHANGE keys a fresh client, so
// editing Vault settings (first-time setup, a rotated token or secret_id) takes
// effect on the next Vault operation with no restart. When Vault is unconfigured
// or the hardening config is invalid, operations fail with the stub's
// "vault unavailable" error and VaultConfigured reports false; a bad CA bundle
// still fails loud rather than silently trusting system roots the operator did
// not intend. Returns sec for chaining.
func WireVaultClient(_ context.Context, database *sql.DB, appCfg *config.Config, sec *secrets.Service, log *slog.Logger) *secrets.Service {
	sec.WithVaultClient(&dynamicVaultClient{db: database, cfg: appCfg, log: log})
	return sec
}

// dynamicVaultClient is the VaultClient WireVaultClient installs: a thin
// indirection that resolves the current config through the process-wide cache on
// EVERY operation instead of freezing whatever config existed when the holding
// service was constructed. Before it, the runner service, SSH executor, and API
// secrets service wired a concrete client once at startup, so a vault_config
// edit (rotate a token, fix an address, configure Vault for the first time)
// reached the per-request paths (capabilities, run-detail redaction) but NOT
// dispatch until a restart — with the status badge meanwhile probing the new
// config and reading "ok". The per-operation cost is two SQLite point reads
// (runtime + namespace), noise next to the Vault HTTP round-trip that follows;
// an unchanged config hits the cache and keeps its client, token cache, and
// single-use unwrap.
type dynamicVaultClient struct {
	db  *sql.DB
	cfg *config.Config
	log *slog.Logger
	// agency, when set, is the agency whose rows this client answers for
	// (2.5.1 SG-21): its own Vault when it has connected one, the
	// installation's when it has not, and an error, never the installation's,
	// when its own cannot be read or used.
	agency string
}

// ForAgency is the client for owner's rows (secrets.AgencyVault).
func (d *dynamicVaultClient) ForAgency(owner string) secrets.VaultClient {
	return &dynamicVaultClient{db: d.db, cfg: d.cfg, log: d.log, agency: owner}
}

// failedVaultClient answers every operation with why the agency's own Vault
// cannot be used: the installation's is never offered in its place.
type failedVaultClient struct{ err error }

func (f failedVaultClient) Fetch(string) (string, error) { return "", f.err }
func (f failedVaultClient) Configured() bool             { return false }

// resolve returns the client for the config as of now, or nil when Vault is
// unconfigured/misconfigured. Operations arrive without a context (the
// VaultClient interface predates one), so the config reads get their own bounded
// background context — never a request context, since the resolved client
// outlives any request.
func (d *dynamicVaultClient) resolve() secrets.VaultClient {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if d.agency != "" && d.agency != agencyid.Global {
		rt, found, err := ReadAgencyVaultRuntime(ctx, d.db, d.cfg, d.agency)
		if err != nil {
			return failedVaultClient{fmt.Errorf("%w: the agency's own Vault cannot be read: %v", secrets.ErrVaultUnavailable, err)}
		}
		if found {
			vc, err := AgencyVaultClient(ctx, d.db, d.cfg, rt)
			if err != nil {
				return failedVaultClient{fmt.Errorf("%w: the agency's own Vault: %v", secrets.ErrVaultUnavailable, err)}
			}
			return vc
		}
	}
	return sharedVaultClient(ctx, d.db, d.cfg, d.log)
}

// InstallationVaultClient is the installation's Vault client as configured
// now, or nil when none is (the connection test, 2.5.1 SG3).
func InstallationVaultClient(ctx context.Context, database *sql.DB, appCfg *config.Config, log *slog.Logger) secrets.VaultClient {
	return sharedVaultClient(ctx, database, appCfg, log)
}

// AgencyVaultClient builds (or reuses, from the process cache) the client for
// an agency's own Vault. The address is held to the allowed hosts here as
// well as on write, so a host taken off the list stops being reached.
func AgencyVaultClient(ctx context.Context, database *sql.DB, appCfg *config.Config, rt AgencyVaultRuntime) (secrets.VaultClient, error) {
	if err := checkStoreAddress(ctx, database, rt); err != nil {
		return nil, err
	}
	egress := agencyVaultEgress(appCfg)
	// The whole connection is in the key (its settings and credential as
	// JSON, for every provider): a changed field builds a new client.
	conn := rt.Connection()
	settingsJSON, _ := json.Marshal(conn.Settings)
	credJSON, _ := json.Marshal(conn.Credential)
	key := strings.Join([]string{"agency", rt.Agency, rt.Addr, rt.RoleID, rt.SecretID, rt.Namespace, string(rt.CAPEM),
		fmt.Sprintf("%t/%t", egress.AllowPrivate, egress.AllowLoopback), rt.provider(), string(settingsJSON), string(credJSON)}, "\x00")
	vaultClientMu.Lock()
	defer vaultClientMu.Unlock()
	if vc, ok := vaultClientCache[key]; ok {
		return vc, nil
	}
	vc, err := newStoreClient(rt, egress)
	if err != nil {
		return nil, err
	}
	cacheVaultClientLocked("agency:"+rt.Agency, key, vc)
	return vc, nil
}

// NewAgencyVaultClient builds a client for a proposed connection (the Test,
// the preview and the save's own check), outside the cache (2.5.1 SG6.2, the
// review's A6): taking the agency's cache slot dropped the live client and its
// token, or, with the stored credentials, a Login on the live client did.
func NewAgencyVaultClient(ctx context.Context, database *sql.DB, appCfg *config.Config, rt AgencyVaultRuntime) (secrets.VaultClient, error) {
	if err := checkStoreAddress(ctx, database, rt); err != nil {
		return nil, err
	}
	return newStoreClient(rt, agencyVaultEgress(appCfg))
}

// checkStoreAddress applies the allowed hosts to the address the connection
// dials, when its provider dials one an administrator chose (SM-7).
func checkStoreAddress(ctx context.Context, database *sql.DB, rt AgencyVaultRuntime) error {
	p, err := secretstore.Lookup(rt.provider())
	if err != nil {
		return err
	}
	if addr := p.Address(rt.Connection()); addr != "" {
		return CheckVaultURL(ctx, database, addr)
	}
	return nil
}

// newStoreClient builds a connection's client through its provider (2.5.5
// SM-1). An unknown provider is an error, never another provider's client.
func newStoreClient(rt AgencyVaultRuntime, egress httpx.EgressPolicy) (secrets.VaultClient, error) {
	p, err := secretstore.Lookup(rt.provider())
	if err != nil {
		return nil, err
	}
	return p.NewClient(rt.Connection(), egress)
}

func agencyVaultEgress(appCfg *config.Config) httpx.EgressPolicy {
	return httpx.EgressPolicy{AllowPrivate: appCfg.OutboundAllowPrivate, AllowLoopback: appCfg.OutboundAllowLoopback}
}

func (d *dynamicVaultClient) Fetch(vaultRef string) (string, error) {
	vc := d.resolve()
	if vc == nil {
		return "", secrets.ErrVaultUnavailable
	}
	v, err := vc.Fetch(vaultRef)
	// 2.5.5 SM-6: a read that says the whole store cannot be used is
	// remembered for the agency's notice; any read that works forgets it.
	switch {
	case err == nil:
		forgetStoreReadFailure(d.agency)
	case errors.Is(err, secretstore.ErrStoreUnusable):
		rememberStoreReadFailure(d.agency, err)
		return "", fmt.Errorf("%w: %w", secrets.ErrVaultUnavailable, err)
	}
	return v, err
}

// The last read of each agency's store that failed as unusable
// (secretstore.ErrStoreUnusable), until a read or the health check succeeds.
// In memory: a restart forgets it, and the next read that fails says it again.
var (
	storeReadFailuresMu sync.Mutex
	storeReadFailures   = map[string]string{}
)

func rememberStoreReadFailure(agency string, err error) {
	if agency == "" {
		return
	}
	storeReadFailuresMu.Lock()
	defer storeReadFailuresMu.Unlock()
	storeReadFailures[agency] = err.Error()
}

func forgetStoreReadFailure(agency string) {
	storeReadFailuresMu.Lock()
	defer storeReadFailuresMu.Unlock()
	delete(storeReadFailures, agency)
}

func lastStoreReadFailure(agency string) string {
	storeReadFailuresMu.Lock()
	defer storeReadFailuresMu.Unlock()
	return storeReadFailures[agency]
}

// Configured is the live L7 signal secrets.Service.VaultConfigured asks for:
// whether resolving the CURRENT config yields a usable client.
func (d *dynamicVaultClient) Configured() bool { return d.resolve() != nil }

// sharedVaultClient resolves the config and returns the process-singleton Vault
// client for it (building it at most once per distinct config), or nil when Vault
// is unconfigured or the hardening config is invalid — the dynamic client then
// fails the operation with ErrVaultUnavailable.
func sharedVaultClient(ctx context.Context, database *sql.DB, appCfg *config.Config, log *slog.Logger) secrets.VaultClient {
	rt, ok := ResolveVaultRuntime(ctx, database, appCfg)
	if !ok {
		return nil
	}
	opts := secrets.VaultOptions{
		AuthMethod: rt.AuthMethod,
		Namespace:  ResolveVaultNamespace(ctx, database, appCfg),
		CAFile:     appCfg.VaultCAFile,
		// Response wrapping wraps an AppRole secret_id; it has no meaning for a
		// static token, and the client rejects the pairing outright.
		SecretIDWrapped: appCfg.VaultSecretIDWrapped && rt.AuthMethod != "token",
		Egress:          httpx.EgressPolicy{AllowPrivate: appCfg.OutboundAllowPrivate, AllowLoopback: appCfg.OutboundAllowLoopback},
	}
	// Key on every field that changes the client's identity, including secretID —
	// with a wrapped secret_id that IS the single-use wrapping token, so all callers
	// sharing the config share the one client that consumes it.
	key := strings.Join([]string{rt.Addr, rt.AuthMethod, rt.RoleID, rt.SecretID, opts.Namespace, opts.CAFile,
		fmt.Sprintf("%t", opts.SecretIDWrapped), fmt.Sprintf("%t/%t", opts.Egress.AllowPrivate, opts.Egress.AllowLoopback)}, "\x00")

	vaultClientMu.Lock()
	defer vaultClientMu.Unlock()
	if vc, cached := vaultClientCache[key]; cached {
		return vc
	}
	vc, err := secrets.NewVaultClientWithOptions(rt.Addr, rt.RoleID, rt.SecretID, opts)
	if err != nil {
		if log != nil && !vaultClientErrKeys[key] {
			vaultClientErrKeys[key] = true
			log.Error("vault client disabled: invalid hardening config", "error", err)
		}
		return nil
	}
	cacheVaultClientLocked("installation", key, vc)
	if log != nil {
		log.Info("vault client enabled", "authMethod", rt.AuthMethod, "addr", rt.Addr,
			"namespace", opts.Namespace != "", "customCA", opts.CAFile != "", "wrappedSecretID", opts.SecretIDWrapped)
	}
	return vc
}
