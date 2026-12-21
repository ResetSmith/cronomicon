package settings

import (
	"context"
	"database/sql"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/config"
)

// 2.7.2 (B2) — the installation Vault card reads the STORED connection and
// says which one is in force. Before, GetVaultConfig overlaid the environment
// field by field (an address alone included) while ResolveVaultRuntime uses
// the environment only with the address AND an AppRole; the card's save then
// stored the environment's address (reproduced on a scratch server,
// 2026-12-21), and with an env AppRole over a stored token method the read
// said "approle", so saving it back dropped the stored token.
//
// Each case: what the read says, that saving what was read leaves the row as
// it was, and that the runtime uses the connection the read says is in force.
func TestVaultCardReadsTheStoredConnectionAndNamesTheOneInForce(t *testing.T) {
	const unreachable = "http://127.0.0.1:1" // health probe: degraded
	type stored struct {
		addr, method, role, secret string
	}
	for _, tc := range []struct {
		name                     string
		stored                   stored
		envAddr, envRole, envSec string
		wantSource               string
		wantStatus               string
		wantRuntimeAddr          string
		wantIgnored              bool
	}{
		{
			name:            "no environment",
			stored:          stored{addr: "HEALTHY", method: "approle", role: "r", secret: "s"},
			wantSource:      VaultSourceStored,
			wantStatus:      "ok",
			wantRuntimeAddr: "HEALTHY",
		},
		{
			// The reproduced case: the address alone is ignored by the runtime,
			// so the card reads, probes and saves the stored connection.
			name:            "address alone",
			stored:          stored{addr: "HEALTHY", method: "approle", role: "r", secret: "s"},
			envAddr:         unreachable,
			wantSource:      VaultSourceStored,
			wantStatus:      "ok",
			wantRuntimeAddr: "HEALTHY",
			wantIgnored:     true,
		},
		{
			name:            "address and AppRole",
			stored:          stored{addr: unreachable, method: "approle", role: "r", secret: "s"},
			envAddr:         "HEALTHY",
			envRole:         "env-role",
			envSec:          "env-secret",
			wantSource:      VaultSourceEnvironment,
			wantStatus:      "ok", // the environment's connection's health
			wantRuntimeAddr: "HEALTHY",
		},
		{
			name:            "address and AppRole over a stored token method",
			stored:          stored{addr: unreachable, method: "token", secret: "hvs.stored-token"},
			envAddr:         "HEALTHY",
			envRole:         "env-role",
			envSec:          "env-secret",
			wantSource:      VaultSourceEnvironment,
			wantStatus:      "ok",
			wantRuntimeAddr: "HEALTHY",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := openTestPool(t)
			ctx := context.Background()
			healthy := healthyVault(t)
			fill := func(s string) string {
				if s == "HEALTHY" {
					return healthy
				}
				return s
			}
			cfg := vaultTestConfig(t)
			if _, err := UpdateVaultConfig(ctx, pool, cfg, VaultConfig{
				Addr: fill(tc.stored.addr), AuthMethod: tc.stored.method,
				RoleId: tc.stored.role, SecretId: tc.stored.secret,
			}, "tester"); err != nil {
				t.Fatalf("store the connection: %v", err)
			}
			cfg.VaultAddr = fill(tc.envAddr)
			cfg.VaultRoleID = tc.envRole
			cfg.VaultSecretID = tc.envSec

			got, err := GetVaultConfig(ctx, pool, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if got.Addr != fill(tc.stored.addr) || got.AuthMethod != tc.stored.method {
				t.Errorf("read addr %q method %q, want the stored %q %q", got.Addr, got.AuthMethod, fill(tc.stored.addr), tc.stored.method)
			}
			if got.Source != tc.wantSource || got.EnvironmentAddr != fill(tc.envAddr) {
				t.Errorf("read source %q environmentAddr %q, want %q %q", got.Source, got.EnvironmentAddr, tc.wantSource, fill(tc.envAddr))
			}
			if got.Status != tc.wantStatus {
				t.Errorf("status %q, want %q (the connection in force)", got.Status, tc.wantStatus)
			}
			if VaultEnvironmentAddrIgnored(cfg) != tc.wantIgnored {
				t.Errorf("VaultEnvironmentAddrIgnored = %v, want %v", !tc.wantIgnored, tc.wantIgnored)
			}

			// Save exactly what was read (the card's body: no secret, it is never returned).
			before := vaultRow(t, pool, cfg)
			if _, err := UpdateVaultConfig(ctx, pool, cfg, *got, "tester"); err != nil {
				t.Fatalf("save what was read: %v", err)
			}
			if after := vaultRow(t, pool, cfg); after != before {
				t.Errorf("saving what was read changed the row:\n before %+v\n after  %+v", before, after)
			}

			rt, ok := ResolveVaultRuntime(ctx, pool, cfg)
			if !ok || rt.Addr != fill(tc.wantRuntimeAddr) {
				t.Errorf("runtime = %+v (ok %v), want addr %q", rt, ok, fill(tc.wantRuntimeAddr))
			}
		})
	}
}

// vaultRowState is what a save could change: the address, the method, the
// stored credential's ciphertext (kept as is when the save sends none), and
// the role id (re-sealed on every save, so compared as read).
type vaultRowState struct {
	addr, method, secretEnc, role string
}

func vaultRow(t *testing.T, pool *sql.DB, cfg *config.Config) vaultRowState {
	t.Helper()
	var st vaultRowState
	var secretEnc sql.NullString
	if err := pool.QueryRow(`SELECT addr, auth_method, secret_id_enc FROM vault_config WHERE id = 1`).
		Scan(&st.addr, &st.method, &secretEnc); err != nil {
		t.Fatal(err)
	}
	st.secretEnc = secretEnc.String
	got, err := GetVaultConfig(context.Background(), pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	st.role = got.RoleId
	return st
}

// 2.7.2 (B2, the namespace half) — CRONOMICON_VAULT_NAMESPACE is in force on
// its own, whichever connection is (ResolveVaultNamespace). The read reports
// it beside the stored namespace, so the card can say which is sent; saving
// what was read keeps the stored namespace as it was.
func TestVaultCardReportsTheEnvironmentsNamespace(t *testing.T) {
	pool := openTestPool(t)
	ctx := context.Background()
	cfg := vaultTestConfig(t)
	stored := "team-stored"
	if _, err := UpdateVaultConfig(ctx, pool, cfg, VaultConfig{
		Addr: healthyVault(t), AuthMethod: "approle", RoleId: "r", SecretId: "s", Namespace: &stored,
	}, "tester"); err != nil {
		t.Fatal(err)
	}
	cfg.VaultNamespace = "team-env"

	got, err := GetVaultConfig(ctx, pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.Namespace == nil || *got.Namespace != "team-stored" || got.EnvironmentNamespace != "team-env" {
		t.Errorf("read namespace %v, environmentNamespace %q; want the stored team-stored and the environment's team-env",
			got.Namespace, got.EnvironmentNamespace)
	}
	if ns := ResolveVaultNamespace(ctx, pool, cfg); ns != "team-env" {
		t.Errorf("namespace in force = %q, want the environment's team-env", ns)
	}
	if _, err := UpdateVaultConfig(ctx, pool, cfg, *got, "tester"); err != nil {
		t.Fatal(err)
	}
	cfg.VaultNamespace = ""
	if ns := ResolveVaultNamespace(ctx, pool, cfg); ns != "team-stored" {
		t.Errorf("after saving what was read and unsetting the variable: namespace %q, want the stored team-stored", ns)
	}
}
