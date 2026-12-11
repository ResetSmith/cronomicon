package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ResetSmith/cronomicon/internal/agencyctx"
	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/runref"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/envref"
	"github.com/ResetSmith/cronomicon/internal/execspec"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/notify"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/sshexec"
	"github.com/ResetSmith/cronomicon/internal/sshkeys"
	"github.com/ResetSmith/cronomicon/internal/tagutil"
)

// mountSettings is owned by B6 (config + settings APIs + secrets).
// All operator routes: s.auth.RequireSession + RequireCSRF on state-changing.
func (s *Server) mountSettings(mux *http.ServeMux) {
	// SL-1: seed the archive store from the stored log-storage settings, the way
	// mountRunners seeds the log dir. Pushed to every consumer on save thereafter.
	s.applyLogArchive(context.Background())

	sec := secrets.New(s.db, s.cfg, s.log)
	keys := sshkeys.New(s.db, s.cfg, s.log)

	// Vault (C.3): wire the real AppRole/KV-v2 client only when configured —
	// env first, DB-backed settings otherwise (E.3/E.5); resolved once at
	// startup, so settings changes take effect on restart. Unconfigured keeps
	// the stub and vault-source secrets report "unavailable" exactly as before
	// (decision #8 — built, disabled by default).
	settings.WireVaultClient(context.Background(), s.db, s.cfg, sec, s.log)

	// ── Server capabilities (feature gating for the SPA) ───────────────────────
	mux.Handle("GET /api/v1/capabilities", s.auth.RequireSession(http.HandlerFunc(s.handleCapabilities)))

	// ── Env Vars (writes: ManageEnvVars, PP-B1) ─────────────────────────────────
	mux.Handle("GET /api/v1/env-vars", s.auth.RequireSession(http.HandlerFunc(s.handleListEnvVars)))
	mux.Handle("POST /api/v1/env-vars", s.requirePerm("manageEnvVars", permManageEnvVars)(http.HandlerFunc(s.handleCreateEnvVar)))
	mux.Handle("PUT /api/v1/env-vars/{envVarId}", s.requirePerm("manageEnvVars", permManageEnvVars)(http.HandlerFunc(s.handleUpdateEnvVar)))
	mux.Handle("DELETE /api/v1/env-vars/{envVarId}", s.requirePerm("manageEnvVars", permManageEnvVars)(http.HandlerFunc(s.handleDeleteEnvVar)))
	// Tags (migration 470): operator-authored, SQLite-only labels on a variable —
	// same ManageEnvVars gate as the other env-var writes (settings_tags_mount.go).
	mux.Handle("PUT /api/v1/env-var-tags/{envVarId}", s.requirePerm("manageEnvVars", permManageEnvVars)(http.HandlerFunc(s.updateEnvVarTags)))

	// ── Secrets ───────────────────────────────────────────────────────────────
	// P1.7/D3: secret metadata (keys, scopes, vault refs) is scope-filtered so a
	// scope-restricted session never sees out-of-scope secrets. It stays
	// RequireSession (NOT ManageEnvVars): non-manager operators legitimately read
	// secret-KEY metadata — the Job Composer and Scripts views cross-reference
	// declared references against defined secret keys. Values stay protected (reveal
	// needs ManageEnvVars + scope). A manager-only keys/metadata split is a P1.8
	// follow-up if in-scope key-name visibility must narrow further.
	mux.Handle("GET /api/v1/env-secrets", s.auth.RequireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// L4: fail CLOSED on a missing identity. RequireSession should guarantee one;
		// the read path must not fail open if it doesn't. (Under the A5 fix a zero
		// Identity's grant reads as GLOBAL-only, not unrestricted — but the explicit
		// 401 keeps the contract crisp.)
		id, ok := auth.IdentityFrom(r.Context())
		if !ok {
			httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
			return
		}
		// 2.4.4: and of the agency the request works in (agencyctx).
		list, err := sec.List(r.Context(), func(agency, scope string) bool {
			// Whose it is too (2.5.0 C2): the scope filter lets an
			// agency-wide secret of any agency through.
			return auth.ScopeReadableIn(id, agency, scope) && readsAgency(r, agency) && agencyctx.In(r, agency)
		})
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		if list == nil {
			list = []secrets.Secret{}
		}
		if tagFilter := tagutil.ParseQuery(r.URL.Query()); !tagFilter.Empty() {
			kept := make([]secrets.Secret, 0, len(list))
			for _, sc := range list {
				if tagFilter.Match(sc.Tags) {
					kept = append(kept, sc)
				}
			}
			list = kept
		}
		rows, err := withRowFlags(list, func(sc secrets.Secret) (rowFlags, error) {
			fl, err := s.flagsByOwner(r.Context(), id, auth.PermManageEnvVars, "secrets", sc.ID)
			if err != nil {
				return fl, err
			}
			return s.flagsWithScope(r.Context(), id, fl, "secrets", sc.ID, sc.Scope)
		})
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		httpx.JSON(w, http.StatusOK, rows)
	})))
	mux.Handle("POST /api/v1/env-secrets", s.requirePerm("manageEnvVars", permManageEnvVars)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := auth.IdentityFrom(r.Context())
		if !ok {
			httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
			return
		}
		var inp struct {
			Key         string   `json:"key"`
			Source      string   `json:"source"`
			Scope       *string  `json:"scope"`
			Description *string  `json:"description"`
			Value       string   `json:"value"`
			VaultPath   string   `json:"vaultPath"`
			AgencyIDs   []string `json:"agencyIds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
			return
		}
		if inp.Key == "" || inp.Source == "" {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "key and source required")
			return
		}
		// D3: a scope-restricted manager may not create a secret outside their grants;
		// the global scope (every scope of the owner agency) needs the verb on that
		// agency (auth.RowScopeWritableIn). 403 (not 404) — the actor supplied the
		// scope, so there is no existence to leak.
		// RF-Q2(a): a restricted creator names at least one held agency, so the new
		// secret is born owned — an unmembered secret is RB-Q14 unrestricted-only,
		// which would lock the creator out of the row they just made. RA-9: when they
		// name none and hold the verb on exactly one department, it is inherited
		// rather than refused, so the safe outcome is the default.
		agencyIDs, ok := s.requireCreationAgencies(w, r, id, auth.PermManageEnvVars, inp.AgencyIDs, "secret")
		if !ok {
			return
		}
		// The scope is the new row's owner's scope of that name (I2), so the owner
		// is settled first.
		if !auth.RowScopeWritableIn(id, auth.PermManageEnvVars, ownerAgencyFor(agencyIDs), scopeStrOf(inp.Scope)) {
			s.denyScope(w, r, scopeStrOf(inp.Scope), "cannot create a secret in a scope outside your access")
			return
		}
		// LR-80: a Vault path is named inside the owner agency's prefixes (a
		// global administrator's, unrestricted, for a secret that is Global's).
		if secretNamesVault(inp.Source, inp.VaultPath) &&
			!s.requireVaultPath(w, r, id, auth.PermManageEnvVars, ownerAgencyFor(agencyIDs), inp.VaultPath, "secret") {
			return
		}
		sc, err := sec.Create(r.Context(), secrets.CreateInput{
			Key: inp.Key, Source: inp.Source, Scope: inp.Scope,
			Description: inp.Description, Value: inp.Value, VaultPath: inp.VaultPath,
			// RA-15: born owned by the creator's department when there is exactly one,
			// which is the same set RA-9 inherited. Set at INSERT so the row never
			// exists in a state that could collide with a shared row of the same key.
			OwnerAgency: ownerAgencyFor(agencyIDs),
		}, id.Email)
		if err != nil {
			if refErr, ok := errors.AsType[*envref.Error](err); ok {
				httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", refErr.Error())
				return
			}
			if errors.Is(err, secrets.ErrKeyConflict) {
				httpx.Fail(w, http.StatusConflict, "conflict", "an env var already uses this key in this scope (A13)")
				return
			}
			if strings.Contains(err.Error(), "UNIQUE") {
				httpx.Fail(w, http.StatusConflict, "conflict", "key already exists for this scope")
				return
			}
			httpx.Fail500(w, s.log, "create_failed", err)
			return
		}
		if len(agencyIDs) > 0 {
			// Membership rides the create (RF-Q2(a)); on failure the secret is rolled
			// back — see the SSH-key site for why an orphaned unmembered row is the
			// UNSAFE state rather than the safe one. agencyIDs is the EFFECTIVE set:
			// what the caller sent, or what RA-9 inherited on their behalf.
			if err := settings.SetAgencyMembership(r.Context(), s.db, settings.MemberSecret,
				[]settings.AgencyMembership{{ID: sc.ID, AgencyIDs: agencyIDs}}, id.Email); err != nil {
				if _, derr := sec.Delete(r.Context(), sc.ID); derr != nil {
					s.log.Error("orphaned secret: membership failed and rollback failed",
						"secretId", sc.ID, "membershipError", err, "rollbackError", derr)
				}
				httpx.Fail500(w, s.log, "membership_failed", err)
				return
			}
		}
		s.mountWriteChangeLogID(r, settings.RowAgency(r.Context(), s.db, "secrets", "owner_agency", sc.ID), "Secrets", "created", inp.Key, id.Email, "id="+sc.ID)
		s.raiseSecretAlert(r, notify.TriggerSecretChanged, "Secret", inp.Key, settings.RowAgency(r.Context(), s.db, "secrets", "owner_agency", sc.ID), "created") // SG-17
		httpx.JSON(w, http.StatusCreated, sc)
	})))
	mux.Handle("PUT /api/v1/env-secrets/{secretId}", s.requirePerm("manageEnvVars", permManageEnvVars)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := auth.IdentityFrom(r.Context())
		if !ok {
			httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
			return
		}
		sid := r.PathValue("secretId")
		// RB-32: manageEnvVars is DEPARTMENTAL now (RB-Q2). The route gate above
		// proves the caller holds the verb somewhere; this proves they hold it on the
		// agency that owns THIS secret. Secret material is the highest-consequence
		// case — reveal is gated on manageEnvVars, so a global verb meant anyone
		// trusted with any department's variables could read every department's
		// credentials. The owner, not any agency it lists (2.5.1 SG-42).
		if !s.requireRowOwner(w, r, id, auth.PermManageEnvVars, "secrets", sid, "secret") {
			return
		}
		var inp struct {
			Key         string  `json:"key"`
			Source      string  `json:"source"`
			Scope       *string `json:"scope"`
			Description *string `json:"description"`
			Value       string  `json:"value"`
			VaultPath   string  `json:"vaultPath"`
		}
		if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
			return
		}
		// D3/H3: the actor must be able to WRITE the EXISTING secret (404 out-of-scope,
		// 403 on a global row a restricted actor may not rewrite/capture) AND may not
		// move it into a scope outside their grants (403 on the target).
		existing, ok := s.loadSecretWritable(w, r, sec, sid, id)
		if !ok {
			return
		}
		// LR-80 (GC-8 until 2.3.0, when any Vault path was a global
		// administrator's): the path the row will name must lie inside its owner
		// agency's prefixes. That is the path sent, or the one it already has when
		// the edit leaves the path alone. Turning a Vault-backed row into a stored
		// one names no path and needs nothing here.
		if secretNamesVault(inp.Source, inp.VaultPath) {
			path := inp.VaultPath
			if path == "" && existing.VaultPath != nil {
				path = *existing.VaultPath
			}
			owner, oerr := s.rowOwnerAgency(r.Context(), "secrets", sid)
			if oerr != nil {
				httpx.Fail500(w, s.log, "db_error", oerr)
				return
			}
			cur := ""
			if existing.VaultPath != nil {
				cur = *existing.VaultPath
			}
			if !s.requireVaultPathKeeping(w, r, id, auth.PermManageEnvVars, owner, path, cur, "secret") {
				return
			}
		}
		// The target scope must be writable too (blocks moving it out of reach). A PUT
		// that omits scope globalizes the row, which needs the verb on its owner
		// agency (auth.RowScopeWritableIn).
		rowOwner, rerr := s.rowOwnerAgency(r.Context(), "secrets", sid)
		if rerr != nil {
			httpx.Fail500(w, s.log, "db_error", rerr)
			return
		}
		if !auth.RowScopeWritableIn(id, auth.PermManageEnvVars, rowOwner, scopeStrOf(inp.Scope)) {
			s.denyScope(w, r, scopeStrOf(inp.Scope), "cannot move a secret into a scope outside your access")
			return
		}
		sc, err := sec.Update(r.Context(), sid, secrets.UpdateInput{
			Key: inp.Key, Source: inp.Source, Scope: inp.Scope,
			Description: inp.Description, Value: inp.Value, VaultPath: inp.VaultPath,
		}, id.Email)
		if err != nil {
			if refErr, ok := errors.AsType[*envref.Error](err); ok {
				httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", refErr.Error())
				return
			}
			if errors.Is(err, secrets.ErrKeyConflict) {
				httpx.Fail(w, http.StatusConflict, "conflict", "an env var already uses this key in this scope (A13)")
				return
			}
			httpx.Fail500(w, s.log, "update_failed", err)
			return
		}
		if sc == nil {
			httpx.Fail(w, http.StatusNotFound, "not_found", "secret not found")
			return
		}
		// SG-12: a new value, or a new Vault path that supplies it, is a
		// rotation; anything else (description, scope, source alone) an update.
		action := "updated"
		if inp.Value != "" || inp.VaultPath != "" {
			action = "rotated"
		}
		s.mountWriteChangeLogDetails(r, settings.RowAgency(r.Context(), s.db, "secrets", "owner_agency", sc.ID), "Secrets", action, sc.Key, "id="+sc.ID, id.Email)
		s.raiseSecretAlert(r, notify.TriggerSecretChanged, "Secret", sc.Key, settings.RowAgency(r.Context(), s.db, "secrets", "owner_agency", sc.ID), action) // SG-17
		httpx.JSON(w, http.StatusOK, sc)
	})))
	mux.Handle("DELETE /api/v1/env-secrets/{secretId}", s.requirePerm("manageEnvVars", permManageEnvVars)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := auth.IdentityFrom(r.Context())
		if !ok {
			httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
			return
		}
		sid := r.PathValue("secretId")
		// D3/H3: enforce write-scope before deleting (404 out-of-scope; 403 on a global
		// row — a restricted manager must not delete a secret every scope binds).
		existing, ok := s.loadSecretWritable(w, r, sec, sid, id)
		if !ok {
			return
		}
		// RB-32: and the agency that owns it (RB-Q2/RB-Q14; SG-42).
		if !s.requireRowOwner(w, r, id, auth.PermManageEnvVars, "secrets", sid, "secret") {
			return
		}
		secretAgency := settings.RowAgency(r.Context(), s.db, "secrets", "owner_agency", sid) // read while the row is there
		found, err := sec.Delete(r.Context(), sid)
		if err != nil {
			httpx.Fail500(w, s.log, "delete_failed", err)
			return
		}
		if !found {
			httpx.Fail(w, http.StatusNotFound, "not_found", "secret not found")
			return
		}
		s.mountWriteChangeLogDetails(r, secretAgency, "Secrets", "deleted", existing.Key, "id="+sid, id.Email) // SG-12: by key
		s.raiseSecretAlert(r, notify.TriggerSecretChanged, "Secret", existing.Key, secretAgency, "deleted")    // SG-17
		w.WriteHeader(http.StatusNoContent)
	})))
	// 2.5.1 SG2.4: a secret's Usage — what refers to it, which runs used it,
	// what was done to it and by whom. Read by those who read the secret
	// (its scope and its agency; 404 otherwise). Never a value.
	mux.Handle("GET /api/v1/env-secrets/{secretId}/usage", s.auth.RequireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := auth.IdentityFrom(r.Context())
		if !ok {
			httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
			return
		}
		sid := r.PathValue("secretId")
		var sc *secrets.Secret
		if s.heldByGlobalFor(r, "secrets", "secret_agencies", "secret_id", sid) {
			// SG-16: a member agency's former secret that Global holds.
			got, err := sec.Get(r.Context(), sid)
			if err != nil {
				httpx.Fail500(w, s.log, "db_error", err)
				return
			}
			if got == nil {
				httpx.Fail(w, http.StatusNotFound, "not_found", "secret not found")
				return
			}
			sc = got
		} else {
			got, ok := s.loadSecretInScope(w, r, sec, sid, id)
			if !ok {
				return
			}
			sc = got
		}
		owner, err := s.rowOwnerOrGlobal(r.Context(), "secrets", sid)
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		if !readsAgency(r, owner) && !s.heldByGlobalFor(r, "secrets", "secret_agencies", "secret_id", sid) {
			httpx.Fail(w, http.StatusNotFound, "not_found", "secret not found")
			return
		}
		u, err := s.computeRowUsage(r.Context(), runref.KindSecret, sid, sc.Key, owner)
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		httpx.JSON(w, http.StatusOK, u)
	})))
	// 2.5.1 SG2.11 (SG-19, question 134(b)): an agency makes a stored secret
	// unrevealable. One way: there is no route that undoes it. The same gate as
	// a reveal (manageEnvVars on the secret's OWNER agency, SG-42: a member
	// agency of a row Global holds may not lock Global out of it); the change
	// log and the secret-changed alert record who did it.
	mux.Handle("POST /api/v1/env-secrets/{secretId}/lock-reveal", s.requirePerm("manageEnvVars", permManageEnvVars)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := auth.IdentityFrom(r.Context())
		if !ok {
			httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
			return
		}
		sid := r.PathValue("secretId")
		sc, ok := s.loadSecretInScope(w, r, sec, sid, id)
		if !ok {
			return
		}
		if !s.requireRowOwner(w, r, id, auth.PermManageEnvVars, "secrets", sid, "secret") {
			return
		}
		if sc.RevealLocked {
			httpx.JSON(w, http.StatusOK, sc) // idempotent
			return
		}
		found, err := sec.LockReveal(r.Context(), sid, id.Email)
		if err != nil {
			httpx.Fail500(w, s.log, "lock_failed", err)
			return
		}
		if !found {
			httpx.Fail(w, http.StatusNotFound, "not_found", "secret not found")
			return
		}
		agency := settings.RowAgency(r.Context(), s.db, "secrets", "owner_agency", sid)
		s.mountWriteChangeLogID(r, agency, "Secrets", "reveal-locked", sc.Key, id.Email, "id="+sid)
		s.raiseSecretAlert(r, notify.TriggerSecretChanged, "Secret", sc.Key, agency, "made unrevealable")
		out, err := sec.Get(r.Context(), sid)
		if err != nil || out == nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		httpx.JSON(w, http.StatusOK, out)
	})))
	mux.Handle("POST /api/v1/env-secrets/{secretId}/reveal", s.requirePerm("manageEnvVars", permManageEnvVars)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := auth.IdentityFrom(r.Context())
		if !ok {
			httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
			return
		}
		sid := r.PathValue("secretId")
		sc, ok := s.loadSecretInScope(w, r, sec, sid, id)
		if !ok {
			return
		}
		// RB-32: manageEnvVars is DEPARTMENTAL now (RB-Q2). The route gate above
		// proves the caller holds the verb somewhere; this proves they hold it on the
		// agency that owns THIS secret. Secret material is the highest-consequence
		// case — reveal is gated on manageEnvVars, so a global verb meant anyone
		// trusted with any department's variables could read every department's
		// credentials.
		if !s.requireRowOwner(w, r, id, auth.PermManageEnvVars, "secrets", sid, "secret") {
			return
		}
		// 2.5.1 SG-19: an agency made it unrevealable. Refused before anything
		// is decrypted, for everyone, and no reveal is recorded (none happened).
		if sc.RevealLocked {
			httpx.Fail(w, http.StatusConflict, "reveal_locked", "this secret was made unrevealable by its agency: it is used by runs, and nobody reveals it through Cronomicon")
			return
		}
		if sc.Source == "vault" {
			httpx.Fail(w, http.StatusConflict, "vault_source", "vault-source secrets cannot be revealed through Cronomicon")
			return
		}
		value, err := sec.Reveal(r.Context(), sid)
		if err != nil {
			// L3: the row was deleted between loadSecretInScope and Reveal (TOCTOU) —
			// 404, not a 500 (and never the old 200 {"value":""}).
			if errors.Is(err, secrets.ErrSecretNotFound) {
				httpx.Fail(w, http.StatusNotFound, "not_found", "secret not found")
				return
			}
			httpx.Fail500(w, s.log, "reveal_failed", err)
			return
		}
		// S1 / PP-B4b: the reveal MUST be audited. Write the change_log row BEFORE
		// returning the plaintext and fail closed (500, no value) if the audit
		// write errors — never hand back a secret with no audit trail.
		if auditErr := settings.WriteChangeLog(r.Context(), s.db, settings.RowAgency(r.Context(), s.db, "secrets", "owner_agency", sid), id.Email, "Secrets", "revealed", sc.Key, "id="+sid); auditErr != nil {
			s.log.Error("secret reveal audit write failed — withholding value", "key", sc.Key, "error", auditErr)
			httpx.Fail(w, http.StatusInternalServerError, "audit_failed", "could not record the reveal; value withheld")
			return
		}
		s.raiseSecretAlert(r, notify.TriggerSecretRevealed, "Secret", sc.Key, settings.RowAgency(r.Context(), s.db, "secrets", "owner_agency", sid), "revealed") // SG-17
		httpx.JSON(w, http.StatusOK, map[string]string{"value": value})
	})))
	// Tags (migration 470): operator-authored, SQLite-only labels on a secret —
	// plaintext metadata, never the encrypted envelope; same ManageEnvVars gate.
	mux.Handle("PUT /api/v1/env-secret-tags/{secretId}", s.requirePerm("manageEnvVars", permManageEnvVars)(http.HandlerFunc(s.updateSecretTags)))

	// ── Scopes (writes: ConfigureApp, PP-B1; GET stays session — scope lists
	// feed compose/job dropdowns for all operators) ─────────────────────────────
	mux.Handle("GET /api/v1/scopes", s.auth.RequireSession(http.HandlerFunc(s.handleListScopes)))
	mux.Handle("POST /api/v1/scopes", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handleCreateScope)))
	mux.Handle("GET /api/v1/scopes/{scopeId}", s.auth.RequireSession(http.HandlerFunc(s.handleGetScope)))
	// Inventory detail (raw + parsed host/group vars) is ConfigureApp-gated, not
	// plain session: a git inventory can carry sensitive non-connection vars under
	// arbitrary keys (outside the narrow secret reject-set), so the read surface is
	// kept no broader than the privilege that guards scope mutation / hides git raw.
	mux.Handle("GET /api/v1/scopes/{scopeId}/inventory", s.requirePerm("configureApp", permConfigureApp)(s.requireScopeAgency("scopeId", http.HandlerFunc(s.handleGetScopeInventory))))
	mux.Handle("PUT /api/v1/scopes/{scopeId}/inventory", s.requirePerm("configureApp", permConfigureApp)(s.requireScopeAgency("scopeId", http.HandlerFunc(s.handlePutScopeInventory))))
	mux.Handle("POST /api/v1/scopes/{scopeId}/inventory/import-hosts", s.requirePerm("configureApp", permConfigureApp)(s.requireScopeAgency("scopeId", http.HandlerFunc(s.handleImportScopeHosts))))
	mux.Handle("PATCH /api/v1/scopes/{scopeId}", s.requirePerm("configureApp", permConfigureApp)(s.requireScopeAgency("scopeId", http.HandlerFunc(s.handleUpdateScope))))
	mux.Handle("DELETE /api/v1/scopes/{scopeId}", s.requirePerm("configureApp", permConfigureApp)(s.requireScopeAgency("scopeId", http.HandlerFunc(s.handleDeleteScope))))
	// Operator-owned scope tags (ST band, migration 1160): same permission as every
	// other scope write — see updateScopeTags in settings_tags_mount.go.
	mux.Handle("PUT /api/v1/scope-tags/{scopeId}", s.requirePerm("configureApp", permConfigureApp)(s.requireScopeAgency("scopeId", http.HandlerFunc(s.updateScopeTags))))

	// ── Alerts (writes: ConfigureApp, PP-B1) ────────────────────────────────────
	mux.Handle("GET /api/v1/alerts", s.auth.RequireSession(http.HandlerFunc(s.handleListAlerts)))
	// AL-3 (2.5.0 C4): configureApp on the rule's agency (a global
	// administrator's for Global's), checked in the handlers; they were a
	// global administrator's while rules had no owner.
	mux.Handle("POST /api/v1/alerts", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handleCreateAlert)))
	mux.Handle("PUT /api/v1/alerts/{alertId}", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handleUpdateAlert)))
	mux.Handle("DELETE /api/v1/alerts/{alertId}", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handleDeleteAlert)))
	// Push targets (2.5.0 C4, AL-2): rows with an owner, gated as the rules are.
	mux.Handle("GET /api/v1/alert-targets", s.auth.RequireSession(http.HandlerFunc(s.handleListAlertTargets)))
	mux.Handle("POST /api/v1/alert-targets", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handleCreateAlertTarget)))
	mux.Handle("PUT /api/v1/alert-targets/{targetId}", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handleUpdateAlertTarget)))
	mux.Handle("DELETE /api/v1/alert-targets/{targetId}", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handleDeleteAlertTarget)))

	// ── SSH Hosts (writes + test: ConfigureApp, PP-B1) ──────────────────────────
	mux.Handle("GET /api/v1/ssh/hosts", s.auth.RequireSession(http.HandlerFunc(s.handleListSshHosts)))
	mux.Handle("POST /api/v1/ssh/hosts", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handleCreateSshHost)))
	mux.Handle("PUT /api/v1/ssh/hosts/{hostId}", s.requirePerm("configureApp", permConfigureApp)(s.requireHostOwner("hostId", http.HandlerFunc(s.handleUpdateSshHost))))
	mux.Handle("DELETE /api/v1/ssh/hosts/{hostId}", s.requirePerm("configureApp", permConfigureApp)(s.requireHostOwner("hostId", http.HandlerFunc(s.handleDeleteSshHost))))
	mux.Handle("POST /api/v1/ssh/hosts/{hostId}/test", s.requirePerm("configureApp", permConfigureApp)(s.requireHostOwner("hostId", http.HandlerFunc(s.handleTestSshHost))))

	// ── Bastions (writes + test: ConfigureApp, PP-B1) ───────────────────────────
	mux.Handle("GET /api/v1/ssh/bastions", s.auth.RequireSession(http.HandlerFunc(s.handleListBastions)))
	// LR-69: a bastion belongs to an agency. Its administrators write it; Global's
	// are a global administrator's, as every bastion was until 2.3.0.
	mux.Handle("POST /api/v1/ssh/bastions", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handleCreateBastion)))
	mux.Handle("PUT /api/v1/ssh/bastions/{bastionId}", s.requirePerm("configureApp", permConfigureApp)(s.requireBastionOwner("bastionId", http.HandlerFunc(s.handleUpdateBastion))))
	mux.Handle("DELETE /api/v1/ssh/bastions/{bastionId}", s.requirePerm("configureApp", permConfigureApp)(s.requireBastionOwner("bastionId", http.HandlerFunc(s.handleDeleteBastion))))
	mux.Handle("POST /api/v1/ssh/bastions/{bastionId}/test", s.requirePerm("configureApp", permConfigureApp)(s.requireBastionOwner("bastionId", http.HandlerFunc(s.handleTestBastion))))

	// ── SSH Key Credentials (writes: ConfigureApp, SK-D6; first-class system SSH
	// keys — ssh-keys-update.md SK.8). Private key material is never returned. ────
	mux.Handle("GET /api/v1/ssh/credentials", s.auth.RequireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list, err := keys.List(r.Context())
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		if list == nil {
			list = []sshkeys.Credential{}
		}
		// Whose each key is (2.5.0 C2, CF-1; every agency's were listed to
		// everyone), then the agency the request works in (2.4.4). A key
		// names its owner.
		keyAgencies := s.agencyIDsByName(r.Context())
		list = keepReadable(r, list, func(c sshkeys.Credential) string { return keyAgencies[c.OwnerAgency] })
		if tagFilter := tagutil.ParseQuery(r.URL.Query()); !tagFilter.Empty() {
			kept := make([]sshkeys.Credential, 0, len(list))
			for _, c := range list {
				if tagFilter.Match(c.Tags) {
					kept = append(kept, c)
				}
			}
			list = kept
		}
		id, _ := auth.IdentityFrom(r.Context())
		// canAssign (2.5.7 RK-4) rides the keys list only, beside the row's
		// own fields: no other catalogue has it.
		type keyRow struct {
			sshkeys.Credential
			CanAssign bool `json:"canAssign"`
			// Runners are the names of the runners a key is assigned to (2.5.7
			// RK6; a runner that has gone carries " (gone)"). Always present.
			Runners []string `json:"runners"`
		}
		assigned, aerr := keyRunnerNames(r.Context(), s.db)
		if aerr != nil {
			httpx.Fail500(w, s.log, "db_error", aerr)
			return
		}
		withAssign := make([]keyRow, 0, len(list))
		for _, c := range list {
			can, cerr := s.canAssignKey(r.Context(), id, c.ID)
			if cerr != nil {
				httpx.Fail500(w, s.log, "db_error", cerr)
				return
			}
			names := assigned[c.ID]
			if names == nil {
				names = []string{}
			}
			withAssign = append(withAssign, keyRow{Credential: c, CanAssign: can, Runners: names})
		}
		rows, err := withRowFlags(withAssign, func(c keyRow) (rowFlags, error) {
			return s.flagsByOwner(r.Context(), id, auth.PermConfigureApp, "ssh_credentials", c.ID)
		})
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		httpx.JSON(w, http.StatusOK, rows)
	})))
	mux.Handle("POST /api/v1/ssh/credentials", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := auth.IdentityFrom(r.Context())
		if !ok {
			httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
			return
		}
		inp, agencyIDs, err := decodeCredentialInput(r)
		if err != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
			return
		}
		// RF-1/RF-Q2(a) (the RBAC-fixes plan): the entity gate that sat
		// here in v0.56.6 could only ever evaluate the empty-membership branch —
		// there is no {credentialId} on a create — so it demanded an unrestricted
		// actor for EVERY creation with a misleading denial. Creation is instead
		// governed by the RF-Q2(a) rule: a restricted creator names at least one
		// held agency, so the new key is born owned rather than born global —
		// inherited per RA-9 when they hold configureApp on exactly one department.
		agencyIDs, ok = s.requireCreationAgencies(w, r, id, auth.PermConfigureApp, agencyIDs, "SSH key")
		if !ok {
			return
		}
		inp.OwnerAgency = ownerAgencyFor(agencyIDs) // RA-19 — see the secret create site
		// 2.5.7 RK-2, question 234: the key is born restricted, reaching the
		// runners named here and no other (none named: nobody yet). They are
		// judged BEFORE anything is written, against the owner the key will have.
		inp.RunnerIDs = settings.NormalizeRunnerIDs(inp.RunnerIDs)
		if len(inp.RunnerIDs) > 0 && !s.failKeyRunners(w, settings.CheckKeyRunners(r.Context(), s.db, inp.OwnerAgency, inp.RunnerIDs)) {
			return
		}
		// LR-80: as a Vault-backed secret — what Vault returns for the path is
		// shipped to a runner as key material.
		if credentialNamesVault(inp.Source, inp.VaultRef) &&
			!s.requireVaultPath(w, r, id, auth.PermConfigureApp, inp.OwnerAgency, inp.VaultRef, "SSH key") {
			return
		}
		c, err := keys.Create(r.Context(), *inp, id.Email)
		if err != nil {
			if sshkeys.IsValidationError(err) {
				httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
				return
			}
			if strings.Contains(err.Error(), "UNIQUE") {
				// RA-19: uniqueness is per-OWNER now, so the message has to say where the
				// collision is. "already exists" would send a department hunting through a
				// catalogue for a label that is in fact their own department's.
				httpx.Fail(w, http.StatusConflict, "conflict",
					"an SSH credential with this label already exists in this department")
				return
			}
			httpx.Fail500(w, s.log, "create_failed", err)
			return
		}
		if len(agencyIDs) > 0 {
			// Membership rides the create (RF-Q2(a)), and a failure here must ROLL THE
			// ENTITY BACK rather than leave it behind.
			//
			// An orphaned unmembered row is NOT the safe state, despite being closed on
			// the write axis: AG-Q1(b) makes "no membership" mean "no agency
			// restriction", so runref's dispatch resolver treats it as shared
			// infrastructure and EVERY department's runs can consume it. Leaving one
			// behind would turn a transient DB fault into a cross-department secret
			// with no owner and no way for its creator to fix it (the retry collides
			// on UNIQUE(key, scope)).
			if err := settings.SetAgencyMembership(r.Context(), s.db, settings.MemberSSHCredential,
				[]settings.AgencyMembership{{ID: c.ID, AgencyIDs: agencyIDs}}, id.Email); err != nil {
				if _, derr := keys.Delete(r.Context(), c.ID, true); derr != nil {
					s.log.Error("orphaned SSH key: membership failed and rollback failed",
						"credentialId", c.ID, "membershipError", err, "rollbackError", derr)
				}
				httpx.Fail500(w, s.log, "membership_failed", err)
				return
			}
		}
		if len(inp.RunnerIDs) > 0 {
			// After the membership (a key is assigned to its owner's runners, and
			// the owner is settled now) and before the key is logged as created.
			// A failure rolls the key back, as the membership's does, rather than
			// leave a key nobody may be handed.
			if _, err := settings.SetKeyRunners(r.Context(), s.db, c.ID, inp.RunnerIDs, id.Email); err != nil {
				if _, derr := keys.Delete(r.Context(), c.ID, true); derr != nil {
					s.log.Error("SSH key left without its runners: assignment failed and rollback failed",
						"credentialId", c.ID, "assignError", err, "rollbackError", derr)
				}
				s.failKeyRunners(w, err)
				return
			}
		}
		s.mountWriteChangeLogID(r, settings.RowAgency(r.Context(), s.db, "ssh_credentials", "owner_agency", c.ID), "SSH Keys", "created", c.Label, id.Email, "id="+c.ID)
		s.raiseSecretAlert(r, notify.TriggerSecretChanged, "SSH key", c.Label, settings.RowAgency(r.Context(), s.db, "ssh_credentials", "owner_agency", c.ID), "created") // SG-17
		httpx.JSON(w, http.StatusCreated, c)
	})))
	mux.Handle("GET /api/v1/ssh/credentials/{credentialId}", s.auth.RequireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := keys.Get(r.Context(), r.PathValue("credentialId"))
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		// Whose it is (2.5.0 C2, CF-1: any key, Vault path and all, was every
		// session's); as absent to anyone else (question 72).
		if c == nil || !readsAgency(r, settings.RowAgency(r.Context(), s.db, "ssh_credentials", "owner_agency", r.PathValue("credentialId"))) {
			httpx.Fail(w, http.StatusNotFound, "not_found", "ssh credential not found")
			return
		}
		httpx.JSON(w, http.StatusOK, c)
	})))
	mux.Handle("PUT /api/v1/ssh/credentials/{credentialId}", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := auth.IdentityFrom(r.Context())
		if !ok {
			httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
			return
		}
		// RB-16 (fixed in RF-1): this is the route that REWRITES key material — the
		// exact "Tax admin edits Finance's credentials" hole the plan called the
		// highest-consequence gap. v0.56.6 put the gate on the create route (where
		// {credentialId} is always empty) and left this one open; the misplacement
		// shipped precisely because no test touched ssh_credential_agencies here.
		// A Global-owned key is a global administrator's, whatever agencies it
		// lists (RB-Q14; 2.5.1 SG-42).
		if !s.requireRowOwner(w, r, id, auth.PermConfigureApp, "ssh_credentials", r.PathValue("credentialId"), "SSH key") {
			return
		}
		inp, _, err := decodeCredentialInput(r)
		if err != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
			return
		}
		if credentialNamesVault(inp.Source, inp.VaultRef) {
			cid := r.PathValue("credentialId")
			ref := inp.VaultRef
			var cur sql.NullString
			if qerr := s.db.QueryRowContext(r.Context(), `SELECT vault_ref FROM ssh_credentials WHERE id = ?`, cid).Scan(&cur); qerr != nil && !errors.Is(qerr, sql.ErrNoRows) {
				httpx.Fail500(w, s.log, "db_error", qerr)
				return
			}
			if ref == "" { // the edit leaves the path alone: judge the one it has
				ref = cur.String
			}
			owner, oerr := s.rowOwnerAgency(r.Context(), "ssh_credentials", cid)
			if oerr != nil {
				httpx.Fail500(w, s.log, "db_error", oerr)
				return
			}
			if !s.requireVaultPathKeeping(w, r, id, auth.PermConfigureApp, owner, ref, cur.String, "SSH key") {
				return
			}
		}
		c, err := keys.Update(r.Context(), r.PathValue("credentialId"), *inp, id.Email)
		if err != nil {
			if sshkeys.IsValidationError(err) {
				httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
				return
			}
			httpx.Fail500(w, s.log, "update_failed", err)
			return
		}
		if c == nil {
			httpx.Fail(w, http.StatusNotFound, "not_found", "ssh credential not found")
			return
		}
		// SG-12: new material, or a new Vault path for it, is a rotation.
		keyAction := "updated"
		if inp.Material != "" || inp.VaultRef != "" {
			keyAction = "rotated"
		}
		s.mountWriteChangeLogDetails(r, settings.RowAgency(r.Context(), s.db, "ssh_credentials", "owner_agency", c.ID), "SSH Keys", keyAction, c.Label, "id="+c.ID, id.Email)
		s.raiseSecretAlert(r, notify.TriggerSecretChanged, "SSH key", c.Label, settings.RowAgency(r.Context(), s.db, "ssh_credentials", "owner_agency", c.ID), keyAction) // SG-17
		httpx.JSON(w, http.StatusOK, c)
	})))
	mux.Handle("DELETE /api/v1/ssh/credentials/{credentialId}", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := auth.IdentityFrom(r.Context())
		if !ok {
			httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
			return
		}
		// RB-16: SSH keys have NO scope column at all — isolation is pure agency
		// intersection (AG-Q5). Without this, a Tax admin could manage Finance's
		// credential MATERIAL, which the plan calls the highest-consequence gap in
		// the whole program. A Global-owned key is a global administrator's,
		// whatever agencies it lists (RB-Q14; 2.5.1 SG-42): its delete clears
		// the key from every agency's host records and bastions.
		if !s.requireRowOwner(w, r, id, auth.PermConfigureApp, "ssh_credentials", r.PathValue("credentialId"), "SSH key") {
			return
		}
		cid := r.PathValue("credentialId")
		force := r.URL.Query().Get("force") == "true"
		keyAgency := settings.RowAgency(r.Context(), s.db, "ssh_credentials", "owner_agency", cid) // read while the row is there
		var keyLabel string
		_ = s.db.QueryRowContext(r.Context(), `SELECT label FROM ssh_credentials WHERE id = ?`, cid).Scan(&keyLabel)
		if keyLabel == "" {
			keyLabel = cid
		}
		found, err := keys.Delete(r.Context(), cid, force)
		if err != nil {
			if errors.Is(err, sshkeys.ErrCredentialInUse) {
				// 409 with the usage list so the operator can see what blocks it.
				usage, uerr := keys.Usage(r.Context(), cid)
				if uerr != nil {
					httpx.Fail500(w, s.log, "db_error", uerr)
					return
				}
				httpx.JSON(w, http.StatusConflict, usage)
				return
			}
			httpx.Fail500(w, s.log, "delete_failed", err)
			return
		}
		if !found {
			httpx.Fail(w, http.StatusNotFound, "not_found", "ssh credential not found")
			return
		}
		s.mountWriteChangeLogDetails(r, keyAgency, "SSH Keys", "deleted", keyLabel, "id="+cid+fmt.Sprintf(" force=%t", force), id.Email) // SG-12: by label
		s.raiseSecretAlert(r, notify.TriggerSecretChanged, "SSH key", keyLabel, keyAgency, "deleted")                                    // SG-17
		w.WriteHeader(http.StatusNoContent)
	})))
	mux.Handle("GET /api/v1/ssh/credentials/{credentialId}/usage", s.auth.RequireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cid := r.PathValue("credentialId")
		c, err := keys.Get(r.Context(), cid)
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		// Whose it is (2.5.0 C2): its usage names hosts and bastions. A member
		// agency reads a key Global holds for it (2.5.1 SG-16).
		if c == nil || (!readsAgency(r, settings.RowAgency(r.Context(), s.db, "ssh_credentials", "owner_agency", cid)) &&
			!s.heldByGlobalFor(r, "ssh_credentials", "ssh_credential_agencies", "credential_id", cid)) {
			httpx.Fail(w, http.StatusNotFound, "not_found", "ssh credential not found")
			return
		}
		usage, err := keys.Usage(r.Context(), cid)
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		// 2.5.1 SG2.4: the key's whole Usage, with the hosts and bastions the
		// route has always answered with kept beside it.
		owner, err := s.rowOwnerOrGlobal(r.Context(), "ssh_credentials", cid)
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		u, err := s.computeRowUsage(r.Context(), runref.KindKey, cid, c.Label, owner)
		if err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		u.Hosts, u.Bastions = usage.Hosts, usage.Bastions
		if err := s.keepReadableRecords(r, u); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return
		}
		httpx.JSON(w, http.StatusOK, u)
	})))
	// Tags (migration 470): operator-authored, SQLite-only labels on an SSH key
	// credential — plaintext metadata beside the sealed key; ConfigureApp gate to
	// match the other credential writes (settings_tags_mount.go).
	mux.Handle("PUT /api/v1/ssh-credential-tags/{credentialId}", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.updateCredentialTags)))

	// ── Settings (writes: ConfigureApp, PP-B1) ──────────────────────────────────
	// GET /settings/general stays session (the SPA TZ-mismatch banner reads
	// serverTimezone for all operators). GET gitlab/vault are gated (Q2 — they
	// expose connection config); other GETs stay session.
	mux.Handle("GET /api/v1/settings/general", s.auth.RequireSession(http.HandlerFunc(s.handleGetGeneralSettings)))
	mux.Handle("PUT /api/v1/settings/general", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleUpdateGeneralSettings)))
	// 2.5.6 ON-6: the agencies' repositories a list of allowed hosts would stop
	// syncing, for the card to say before it is saved or turned on. Their URLs
	// are every agency's, so a global administrator's, as the list is.
	mux.Handle("GET /api/v1/settings/git-allowed-hosts/outside", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleGitAllowedHostsOutside)))
	mux.Handle("GET /api/v1/settings/notifications", s.auth.RequireSession(http.HandlerFunc(s.handleGetNotifications)))
	mux.Handle("PUT /api/v1/settings/notifications", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleUpdateNotifications)))
	// K-5: a test send. ConfigureApp because it delivers to real people using the
	// stored SMTP/Apprise config — the same permission that set that config.
	mux.Handle("POST /api/v1/settings/notifications/test", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleTestNotification)))
	mux.Handle("GET /api/v1/settings/audit-compliance", s.auth.RequireSession(http.HandlerFunc(s.handleGetAuditCompliance)))
	mux.Handle("PUT /api/v1/settings/audit-compliance", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleUpdateAuditCompliance)))
	// /settings/gitlab* (Global's repository before a repository was a row) were
	// removed in 2.5.0 (question 60): /agencies/global/git-repo is the same.
	mux.Handle("GET /api/v1/settings/vault", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleGetVaultSettings)))
	mux.Handle("PUT /api/v1/settings/vault", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleUpdateVaultSettings)))
	// A global administrator's (2.5.0 C2, question 71: the S3 endpoint, bucket
	// and access key id were every session's; only Installation settings read it).
	mux.Handle("GET /api/v1/settings/log-storage", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleGetLogStorageSettings)))
	mux.Handle("PUT /api/v1/settings/log-storage", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleUpdateLogStorageSettings)))
	// SL-2 / SL-Q8: Sync now is configureApp, the same permission that set the
	// bucket. 202 with the archive status; 409 while a tick runs; 422 on local.
	mux.Handle("POST /api/v1/settings/log-storage/sync", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleLogStorageSyncNow)))
	mux.Handle("GET /api/v1/settings/observability", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleGetObservabilitySettings))) // question 71
	mux.Handle("PUT /api/v1/settings/observability", s.requireGlobal(auth.PermConfigureApp)(http.HandlerFunc(s.handleUpdateObservabilitySettings)))

	// ── Audit Export (ConfigureApp — full change/audit history, Q2/PP-B1) ────────
	// 2.5.0 C1 (CF-5): an agency's administrator exports their agencies' rows; a
	// global administrator everything, authentication events included.
	mux.Handle("GET /api/v1/audit/export", s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.handleAuditExport)))
}

// mountWriteChangeLog writes a change_log row for mutations audited at the API layer
// (secret reveals and vault migrations, which have no settings-package equivalent).
func (s *Server) mountWriteChangeLog(r *http.Request, agency, category, action, target, actor string) {
	_ = settings.WriteChangeLog(r.Context(), s.db, agency, actor, category, action, target, "")
}

// mountWriteChangeLogID is mountWriteChangeLog naming the row's id in details
// ("id=<id>"), which a secret's or key's Usage view matches its rows by (2.5.1
// SG2.4): a key or label is unique only within an agency and a scope.
func (s *Server) mountWriteChangeLogID(r *http.Request, agency, category, action, target, actor, idDetail string) {
	_ = settings.WriteChangeLog(r.Context(), s.db, agency, actor, category, action, target, idDetail)
}

// mountWriteChangeLogDetails is mountWriteChangeLog with details (an id, a
// flag): never a value.
func (s *Server) mountWriteChangeLogDetails(r *http.Request, agency, category, action, target, details, actor string) {
	_ = settings.WriteChangeLog(r.Context(), s.db, agency, actor, category, action, target, details)
}

// loadSecretInScope loads a secret by id and enforces the actor's scope grants
// (P1.7 / D3). On a DB error it writes 500; on missing OR out-of-scope it writes
// 404 and returns false — deliberately NOT 403, so a scope-restricted operator can
// never use this endpoint as an oracle for the existence of secrets they can't
// reach. Callers use the returned secret only after ok==true.
func (s *Server) loadSecretInScope(w http.ResponseWriter, r *http.Request, sec *secrets.Service, sid string, actor auth.Identity) (*secrets.Secret, bool) {
	sc, err := sec.Get(r.Context(), sid)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return nil, false
	}
	scopeStr := ""
	if sc != nil && sc.Scope != nil {
		scopeStr = *sc.Scope
	}
	owner, oerr := s.rowOwnerAgency(r.Context(), "secrets", sid) // whose scope it is (I2)
	if oerr != nil {
		httpx.Fail500(w, s.log, "db_error", oerr)
		return nil, false
	}
	if sc == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "secret not found")
		return nil, false
	}
	// Its agency's too, not its scope alone (2.5.1 question 140): an unscoped
	// secret of another agency passed the scope check, and the gates after it
	// answered 403 naming whose it was. A member agency reads a secret Global
	// holds for it (SG-16).
	if !(auth.ScopeReadableIn(actor, owner, scopeStr) && readsAgency(r, owner)) &&
		!s.heldByGlobalFor(r, "secrets", "secret_agencies", "secret_id", sid) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "secret not found")
		return nil, false
	}
	return sc, true
}

// loadSecretWritable loads a secret AND enforces that the actor may WRITE its
// EXISTING scope — the guard the delete/update/migrate/tag paths need on top of
// loadSecretInScope (H3). loadSecretInScope only checks the READ predicate
// (auth.ScopeReadable), which returns true for a GLOBAL (scope "") row, so a
// scope-restricted manager could otherwise delete, re-scope (capture), migrate, or
// label a global secret that injects into every scope. This adds
// auth.RowScopeWritableIn(existing.Scope): a global row is refused to anyone
// without the verb on its owner agency (another agency's, Global's, an unowned
// one). Ordering matters — loadSecretInScope has already returned 404 for a
// genuinely out-of-scope non-global row (no existence oracle), so the only row
// that reaches the writability gate and fails it is a global one, for which 403 is
// correct (global existence is not scope-secret; it mirrors the create-side 403).
// requireVaultPath gates every write that names a Vault path (LR-80; GC-8 and
// its SSH-key half until 2.3.0).
//
// An agency without a Vault of its own uses the installation's, so a
// Vault-backed secret or key can name any path that connection's credential
// can read, another agency's included, and migrate-to-Vault can write to any
// path it can write. From 2.2.2 that made every Vault path a global
// administrator's to name, which closed the hole and left an agency unable to
// manage its own Vault-backed secrets. Now the path is judged against the
// OWNER of the row:
//
//   - a row that is Global's: a global administrator, any path, as before;
//   - a row of an agency with no Vault of its own: a path inside one of the
//     prefixes a global administrator assigned to that agency
//     (internal/vaultpath: whole segments, no "..", nothing a URL could decode
//     into one). An agency with no prefix can name no path. This binds a
//     global administrator too — the rule is about where an agency's secret
//     may point, not about who is typing;
//   - a row of an agency with a Vault of its own (2.5.1, SG-26): any path when
//     it has no prefixes, else a path inside them. The row resolves in that
//     agency's Vault only (secrets.VaultForOwner).
//
// It also asks for the permission on the OWNER agency itself, before the path
// is judged or the agency's prefixes are named in a refusal. The surrounding
// gates are not enough for that: they pass a caller who administers ANY agency
// the row is in, and a row from before 2.3.0 may be owned by one agency and
// shared with another. Without this, the sharing agency's administrator could
// re-point the owner's Vault-backed key anywhere in the owner's Vault subtree,
// or migrate a secret into it, and would be told the owner's prefixes by the
// refusal. Reading, revealing and consuming an existing Vault-backed row are
// unchanged, and a path is NOT re-checked when a run resolves it (LR-81).
func (s *Server) requireVaultPath(w http.ResponseWriter, r *http.Request, id auth.Identity, perm, ownerAgencyID, ref, label string) bool {
	return s.requireVaultPathKeeping(w, r, id, perm, ownerAgencyID, ref, "", label)
}

// requireVaultPathKeeping is requireVaultPath for a row that already names
// current: where nothing but the grammar would be checked (an agency with its
// own store and no prefixes), a reference left as it was is not judged
// again. Before 2.5.5 that branch stored any string, and an edit that leaves
// the path alone must keep working for such a row (the grammar check is for
// what is written now, SM-1).
func (s *Server) requireVaultPathKeeping(w http.ResponseWriter, r *http.Request, id auth.Identity, perm, ownerAgencyID, ref, current, label string) bool {
	if ownerAgencyID == agencyid.Global || ownerAgencyID == "" {
		if id.GlobalAdmin(perm) {
			return true
		}
		s.denyEntityAgency(w, r, id, perm, auth.AllScopes,
			"a Vault-backed "+label+" of "+agencyid.CurrentGlobalName(r.Context(), s.db)+"'s may name any path on the installation's one Vault "+
				"connection, so only a global administrator may create, edit or migrate one")
		return false
	}
	if !id.CanAgency(perm, ownerAgencyID) {
		s.denyEntityAgency(w, r, id, perm, ownerAgencyID,
			"this "+label+" is owned by another agency: only that agency's administrators may say which Vault path it names")
		return false
	}
	v, err := settings.JudgeStoreRef(r.Context(), s.db, ownerAgencyID, ref, current, label)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return false
	}
	if !v.OK {
		httpx.Fail(w, http.StatusUnprocessableEntity, v.Code, v.Reason)
		return false
	}
	return true
}

// rowOwnerAgency reads the owner_agency of a secret or an SSH credential. A row
// that does not exist reads as Global's, which is the stricter answer; the
// handler's own 404 follows.
func (s *Server) rowOwnerAgency(ctx context.Context, table, id string) (string, error) {
	var owner string
	err := s.db.QueryRowContext(ctx, `SELECT owner_agency FROM `+table+` WHERE id = ?`, id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return agencyid.Global, nil
	}
	return owner, err
}

// secretNamesVault reports whether a secret write would produce a vault-source
// row. The store treats every source that is not exactly "stored" as Vault —
// an omitted source and a misspelled one included — so the gate must ask the
// same question, not look for the literal "vault": a PUT that left `source`
// out and sent a `vaultPath` walked straight past an equality check. A path on
// a stored write is refused too; it has no business being there.
func secretNamesVault(source, vaultPath string) bool {
	return source != "stored" || vaultPath != ""
}

// credentialNamesVault is secretNamesVault for an SSH credential. The key store
// asks the opposite question from the secret store — a source that is exactly
// "vault" is Vault, anything else is stored material — and the gate asks the
// store's question, plus the one way to smuggle a reference past it: a
// vaultRef on a write that says it is stored.
func credentialNamesVault(source, vaultRef string) bool {
	return source == "vault" || vaultRef != ""
}

func (s *Server) loadSecretWritable(w http.ResponseWriter, r *http.Request, sec *secrets.Service, sid string, actor auth.Identity) (*secrets.Secret, bool) {
	sc, ok := s.loadSecretInScope(w, r, sec, sid, actor)
	if !ok {
		return nil, false
	}
	owner, oerr := s.rowOwnerAgency(r.Context(), "secrets", sid)
	if oerr != nil {
		httpx.Fail500(w, s.log, "db_error", oerr)
		return nil, false
	}
	if !auth.RowScopeWritableIn(actor, auth.PermManageEnvVars, owner, scopeStrOf(sc.Scope)) {
		s.denyScope(w, r, scopeStrOf(sc.Scope), "cannot modify a secret in a scope outside your access")
		return nil, false
	}
	return sc, true
}

// loadEnvVarWritable loads an env var and enforces that the actor may WRITE its
// EXISTING scope (M4) — the variable analogue of loadSecretWritable. Env-var
// writes were wholly unscoped, which the resolver's scope-exact-beats-global
// ordering turns into an INTEGRITY hole (a restricted manager POSTing
// {key:"DB_HOST", scope:"prod"} makes a prod run's CRONOMICON_VAR_DB_HOST resolve the
// attacker's value over the global row). 404 on a row out of read scope (no
// existence oracle), 403 on a global row of an agency the actor does not manage.
func (s *Server) loadEnvVarWritable(w http.ResponseWriter, r *http.Request, evID string, actor auth.Identity) (*settings.EnvVar, bool) {
	ev, err := settings.GetEnvVar(r.Context(), s.db, evID)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return nil, false
	}
	scopeStr := ""
	if ev != nil && ev.Scope != nil {
		scopeStr = *ev.Scope
	}
	owner, oerr := s.rowOwnerAgency(r.Context(), "env_vars", evID) // whose scope it is (I2)
	if oerr != nil {
		httpx.Fail500(w, s.log, "db_error", oerr)
		return nil, false
	}
	if ev == nil || !auth.ScopeReadableIn(actor, owner, scopeStr) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "env var not found")
		return nil, false
	}
	if !auth.RowScopeWritableIn(actor, auth.PermManageEnvVars, owner, scopeStr) {
		s.denyScope(w, r, scopeStr, "cannot modify an env var in a scope outside your access")
		return nil, false
	}
	return ev, true
}

// scopeStrOf coalesces an optional scope pointer to the "" global convention.
func scopeStrOf(scope *string) string {
	if scope == nil {
		return ""
	}
	return *scope
}

// ── Env Var handlers ────────────────────────────────────────────────────────

func (s *Server) handleListEnvVars(w http.ResponseWriter, r *http.Request) {
	// L4: fail CLOSED on a missing identity — a zero Identity ⇒ nil AllowedScopes ⇒
	// the scope filter below reads it as unrestricted (leaks every scope's values).
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	list, err := settings.ListEnvVars(r.Context(), s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	// D3 (P1.7): variables carry PLAINTEXT values, so a cross-scope leak here is a
	// value leak, not just metadata. Scope-filter to the actor's grants (global
	// always visible; empty grants ⇒ admin sees all). Endpoint stays RequireSession
	// — variables are lower-risk than secrets, whose LIST additionally needs
	// ManageEnvVars; management-scope enforcement on variable writes is a follow-up.
	tagFilter := tagutil.ParseQuery(r.URL.Query())
	filtered := make([]settings.EnvVar, 0, len(list))
	agencyIDs := s.agencyIDsByName(r.Context()) // a row names its owner (I2: whose scope it is)
	for _, ev := range list {
		// 2.4.4: and in the agency the request works in (agencyctx).
		// Whose it is too (2.5.0 C2): the scope filter let an agency-wide
		// variable of any agency, its plaintext value with it, through.
		if auth.ScopeReadableIn(id, agencyIDs[ev.OwnerAgency], scopeStrOf(ev.Scope)) && tagFilter.Match(ev.Tags) &&
			readsAgency(r, agencyIDs[ev.OwnerAgency]) && agencyctx.In(r, agencyIDs[ev.OwnerAgency]) {
			filtered = append(filtered, ev)
		}
	}
	rows, err := withRowFlags(filtered, func(ev settings.EnvVar) (rowFlags, error) {
		fl, err := s.flagsByMembership(r.Context(), id, auth.PermManageEnvVars, "env_var_agencies", "env_var_id", ev.ID)
		if err != nil {
			return fl, err
		}
		return s.flagsWithScope(r.Context(), id, fl, "env_vars", ev.ID, ev.Scope)
	})
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, rows)
}

func (s *Server) handleCreateEnvVar(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	var inp struct {
		Key         string   `json:"key"`
		Value       string   `json:"value"`
		Scope       *string  `json:"scope"`
		Description *string  `json:"description"`
		AgencyIDs   []string `json:"agencyIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	if inp.Key == "" || inp.Value == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "key and value required")
		return
	}
	// M4: a restricted manager may not create a variable outside their grants; the
	// global scope (every scope of the owner agency) needs the verb on that agency,
	// as for secrets. 403 (not 404): the actor supplied the scope, so there is nothing to leak.
	// RF-Q2(a): same creation rule as secrets — the new variable is born owned by
	// at least one of the restricted creator's agencies (RB-Q14 otherwise makes it
	// unrestricted-only the moment it exists), inherited per RA-9 when unambiguous.
	agencyIDs, ok := s.requireCreationAgencies(w, r, id, auth.PermManageEnvVars, inp.AgencyIDs, "variable")
	if !ok {
		return
	}
	// The scope is the new row's owner's scope of that name (I2).
	if !auth.RowScopeWritableIn(id, auth.PermManageEnvVars, ownerAgencyFor(agencyIDs), scopeStrOf(inp.Scope)) {
		s.denyScope(w, r, scopeStrOf(inp.Scope), "cannot create an env var in a scope outside your access")
		return
	}
	ev, err := settings.CreateEnvVar(r.Context(), s.db, settings.EnvVarInput{
		Key: inp.Key, Value: inp.Value, Scope: inp.Scope, Description: inp.Description,
		OwnerAgency: ownerAgencyFor(agencyIDs), // RA-15 — see the secret create site
	}, id.Email)
	if err != nil {
		if refErr, ok := errors.AsType[*envref.Error](err); ok {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", refErr.Error())
			return
		}
		if errors.Is(err, settings.ErrKeyConflict) {
			httpx.Fail(w, http.StatusConflict, "conflict", "a secret already uses this key in this scope (A13)")
			return
		}
		if strings.Contains(err.Error(), "UNIQUE") {
			httpx.Fail(w, http.StatusConflict, "conflict", "key already exists for this scope")
			return
		}
		httpx.Fail500(w, s.log, "create_failed", err)
		return
	}
	if len(agencyIDs) > 0 {
		// Membership rides the create (RF-Q2(a)); on failure the variable is rolled
		// back — an orphaned unmembered row is consumable by every department's
		// runs (AG-Q1(b)), which is the opposite of a safe failure.
		if err := settings.SetAgencyMembership(r.Context(), s.db, settings.MemberEnvVar,
			[]settings.AgencyMembership{{ID: ev.ID, AgencyIDs: agencyIDs}}, id.Email); err != nil {
			if _, derr := settings.DeleteEnvVar(r.Context(), s.db, ev.ID, id.Email); derr != nil {
				s.log.Error("orphaned variable: membership failed and rollback failed",
					"envVarId", ev.ID, "membershipError", err, "rollbackError", derr)
			}
			httpx.Fail500(w, s.log, "membership_failed", err)
			return
		}
	}
	httpx.JSON(w, http.StatusCreated, ev)
}

func (s *Server) handleUpdateEnvVar(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	evID := r.PathValue("envVarId")
	var inp struct {
		Key         string  `json:"key"`
		Value       string  `json:"value"`
		Scope       *string `json:"scope"`
		Description *string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	// M4: the actor must be able to WRITE the EXISTING variable (404 out-of-scope,
	// 403 on a global row of an agency they do not manage) AND may not move it into
	// a scope outside their grants.
	if _, ok := s.loadEnvVarWritable(w, r, evID, id); !ok {
		return
	}
	// RB-32 (fixed in RF-3): variables were named alongside secrets in the plan's
	// "manageEnvVars becomes departmental" resolution but never got the agency
	// gate. Same rule as the secret PUT above: hold the verb on the agency that
	// owns THIS variable; an unmembered variable is unrestricted-only (RB-Q14).
	if !s.requireEntityAgency(w, r, id, auth.PermManageEnvVars, "env_var_agencies", "env_var_id", evID, "variable") {
		return
	}
	rowOwner, rerr := s.rowOwnerAgency(r.Context(), "env_vars", evID)
	if rerr != nil {
		httpx.Fail500(w, s.log, "db_error", rerr)
		return
	}
	if !auth.RowScopeWritableIn(id, auth.PermManageEnvVars, rowOwner, scopeStrOf(inp.Scope)) {
		s.denyScope(w, r, scopeStrOf(inp.Scope), "cannot move an env var into a scope outside your access")
		return
	}
	ev, err := settings.UpdateEnvVar(r.Context(), s.db, evID, settings.EnvVarInput{
		Key: inp.Key, Value: inp.Value, Scope: inp.Scope, Description: inp.Description,
	}, id.Email)
	if err != nil {
		if refErr, ok := errors.AsType[*envref.Error](err); ok {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", refErr.Error())
			return
		}
		if errors.Is(err, settings.ErrKeyConflict) {
			httpx.Fail(w, http.StatusConflict, "conflict", "a secret already uses this key in this scope (A13)")
			return
		}
		if strings.Contains(err.Error(), "UNIQUE") {
			httpx.Fail(w, http.StatusConflict, "conflict", "key already exists for this scope")
			return
		}
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	if ev == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "env var not found")
		return
	}
	httpx.JSON(w, http.StatusOK, ev)
}

func (s *Server) handleDeleteEnvVar(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	evID := r.PathValue("envVarId")
	// M4: enforce write-scope before deleting (404 out-of-scope; 403 on a global row —
	// deleting a global var fail-closes/alters every scope's runs that bind it).
	if _, ok := s.loadEnvVarWritable(w, r, evID, id); !ok {
		return
	}
	// RB-32 (RF-3): departmental ownership — see handleUpdateEnvVar.
	if !s.requireEntityAgency(w, r, id, auth.PermManageEnvVars, "env_var_agencies", "env_var_id", evID, "variable") {
		return
	}
	found, err := settings.DeleteEnvVar(r.Context(), s.db, evID, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "delete_failed", err)
		return
	}
	if !found {
		httpx.Fail(w, http.StatusNotFound, "not_found", "env var not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ── Scope handlers ──────────────────────────────────────────────────────────

func (s *Server) handleListScopes(w http.ResponseWriter, r *http.Request) {
	src := r.URL.Query().Get("source")
	list, err := settings.ListScopes(r.Context(), s.db, src)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if list == nil {
		list = []settings.Scope{}
	}
	// Whose each scope is (2.5.0 C2, CF-1; every agency's, hosts and all,
	// were listed to everyone), then the agency the request works in (2.4.4).
	// A scope's owner is its one agency, Global's for one several share (1410).
	list = keepReadable(r, list, func(sc settings.Scope) string {
		if len(sc.Agencies) == 1 {
			return sc.Agencies[0].ID
		}
		return ""
	})
	id, _ := auth.IdentityFrom(r.Context())
	rows, err := withRowFlags(list, func(sc settings.Scope) (rowFlags, error) {
		fl, err := s.flagsByMembership(r.Context(), id, auth.PermConfigureApp, "scope_agencies", "scope_id", sc.ID)
		if err != nil {
			return fl, err
		}
		configure := fl.CanEdit
		fl.CanConfigure = &configure
		if sc.Source != "git" {
			return fl, nil
		}
		// A scope from Git is edited and deleted in its repository: the routes
		// answer 409 for anything but a scope built in the app. It belongs to
		// its repository's agency and is not repaired into another (GR-18,
		// scope_agency_fixed; Global's repository's too since 2.4.3, question
		// 58: another agency gets its hosts by a clone). The flags say what the
		// routes answer (2.4.2, question 55).
		fl.CanEdit, fl.CanDelete, fl.CanRepair = false, false, false
		return fl, nil
	})
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, rows)
}

func (s *Server) handleCreateScope(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	var inp struct {
		Scope        string   `json:"scope"`
		Description  *string  `json:"description"`
		Hosts        []string `json:"hosts"`
		RawInventory *string  `json:"rawInventory"`
		// AgencyIDs places the new scope (GC-6). Optional for a global
		// administrator, who may create a scope no agency owns; a departmental
		// creator inherits their one agency or must name one they hold.
		AgencyIDs []string `json:"agencyIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	// Trimmed, as sync's names are (2.4.2: " web" and "web" were two scopes,
	// and a job naming "web" did not find the first).
	inp.Scope = strings.TrimSpace(inp.Scope)
	if inp.Scope == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "scope name is required")
		return
	}
	// GC-6: a scope created by a departmental administrator must land in an
	// agency they hold. Before this it landed in NO agency — visible to nobody
	// but a global administrator, its creator included — and the route asked
	// only for configureApp somewhere.
	agencyIDs, ok := s.requireCreationAgencies(w, r, id, auth.PermConfigureApp, inp.AgencyIDs, "scope")
	if !ok {
		return
	}
	target := agencyid.Global
	if len(agencyIDs) == 1 {
		target = agencyIDs[0]
	}
	// Created in its agency (I2: a scope's name is unique there), so a name
	// another agency uses is no obstacle and one this agency uses is refused by
	// the key (409 conflict, below).
	sc, err := settings.CreateScope(r.Context(), s.db, settings.LocalScopeInput{
		Scope: inp.Scope, Description: inp.Description, Hosts: inp.Hosts, RawInventory: inp.RawInventory,
		OwnerAgency: target,
	}, id.Email)
	if err != nil {
		if validationErr, ok := errors.AsType[settings.InventoryValidationError](err); ok {
			httpx.JSON(w, http.StatusUnprocessableEntity, struct {
				Code    string               `json:"code"`
				Message string               `json:"message"`
				Errors  []settings.LineError `json:"errors"`
			}{"inventory_secret_rejected", "the inventory contains inline secret values; use env-var-NAME indirection", validationErr.Errors})
			return
		}
		if strings.Contains(err.Error(), "UNIQUE") {
			httpx.Fail(w, http.StatusConflict, "conflict", "scope name already exists")
			return
		}
		httpx.Fail500(w, s.log, "create_failed", err)
		return
	}
	if len(agencyIDs) > 0 {
		if err := settings.SetAgencyMembership(r.Context(), s.db, settings.MemberScope,
			[]settings.AgencyMembership{{ID: sc.ID, AgencyIDs: agencyIDs}}, id.Email); err != nil {
			// An unplaced scope is exactly the row this gate exists to prevent, so
			// take it back rather than leave it for a global administrator to find.
			_, _ = settings.DeleteScope(r.Context(), s.db, sc.ID, id.Email)
			if errors.Is(err, settings.ErrScopeNameTaken) {
				httpx.Fail(w, http.StatusConflict, "conflict", "scope name already exists")
				return
			}
			httpx.Fail500(w, s.log, "create_failed", err)
			return
		}
		// The creator can use the scope on their next request, and so can everyone
		// else their agency's grants reach: SetAgencyMembership told the grant
		// snapshot (LR-78). Nobody is signed out (LR-79).
		if placed, err := settings.GetScope(r.Context(), s.db, sc.ID); err == nil && placed != nil {
			sc = placed
		}
	}
	httpx.JSON(w, http.StatusCreated, sc)
}

func (s *Server) handleGetScope(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("scopeId")
	sc, err := settings.GetScope(r.Context(), s.db, sid)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	// Whose it is (2.5.0 C2, CF-1; it was every session's, hosts and all):
	// as absent to anyone else (question 72).
	if sc == nil || !readsAgency(r, settings.RowAgency(r.Context(), s.db, "scopes", "owner_agency", sid)) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "scope not found")
		return
	}
	httpx.JSON(w, http.StatusOK, sc)
}

func (s *Server) handleGetScopeInventory(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("scopeId")
	doc, err := settings.GetScopeInventory(r.Context(), s.db, sid)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if doc == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "scope not found")
		return
	}
	httpx.JSON(w, http.StatusOK, doc)
}

func (s *Server) handlePutScopeInventory(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	sid := r.PathValue("scopeId")
	var inp struct {
		Raw    string `json:"raw"`
		Format string `json:"format"`
	}
	if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	doc, lineErrs, err := settings.PutScopeInventory(r.Context(), s.db, sid, inp.Raw, inp.Format, id.Email)
	if err != nil {
		switch {
		case errors.Is(err, settings.ErrInventoryGitReadOnly):
			httpx.Fail(w, http.StatusConflict, "conflict", err.Error())
		case errors.Is(err, settings.ErrInventoryUnsupportedFormat):
			httpx.Fail(w, http.StatusUnprocessableEntity, "unsupported_format", err.Error())
		default:
			httpx.Fail500(w, s.log, "inventory_write_failed", err)
		}
		return
	}
	if len(lineErrs) > 0 {
		// Path A reject — line-numbered secret findings (the scope is unchanged).
		httpx.JSON(w, http.StatusUnprocessableEntity, struct {
			Code    string               `json:"code"`
			Message string               `json:"message"`
			Errors  []settings.LineError `json:"errors"`
		}{"inventory_secret_rejected", "the inventory contains inline secret values; use env-var-NAME indirection", lineErrs})
		return
	}
	if doc == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "scope not found")
		return
	}
	httpx.JSON(w, http.StatusOK, doc)
}

func (s *Server) handleImportScopeHosts(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	sid := r.PathValue("scopeId")
	var inp struct {
		Hosts     []string `json:"hosts"`
		Overwrite bool     `json:"overwrite"`
	}
	if err := json.NewDecoder(r.Body).Decode(&inp); err != nil && err != io.EOF {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	res, err := settings.ImportScopeHosts(r.Context(), s.db, sid, inp.Hosts, inp.Overwrite, id.Email)
	if err != nil {
		switch {
		case errors.Is(err, settings.ErrInventoryGitReadOnly):
			httpx.Fail(w, http.StatusConflict, "conflict", err.Error())
		case errors.Is(err, settings.ErrNoInventory), errors.Is(err, settings.ErrProjectionDegraded):
			httpx.Fail(w, http.StatusConflict, "conflict", err.Error())
		default:
			httpx.Fail500(w, s.log, "import_failed", err)
		}
		return
	}
	if res == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "scope not found")
		return
	}
	httpx.JSON(w, http.StatusOK, res)
}

func (s *Server) handleUpdateScope(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	sid := r.PathValue("scopeId")
	// SU-5: a scope RENAME cascades scope_restrictions (settings.UpdateScope), so it
	// is an RBAC change — capture the old name to bump the session epoch iff it changes.
	var oldScopeName string
	_ = s.db.QueryRowContext(r.Context(), `SELECT name FROM scopes WHERE id=?`, sid).Scan(&oldScopeName)
	var inp struct {
		Scope        string   `json:"scope"`
		Description  *string  `json:"description"`
		Hosts        []string `json:"hosts"`
		RawInventory *string  `json:"rawInventory"`
	}
	if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	// A rename takes a name in the scope's own agency only (I2): another
	// agency's jobs that name it find their own agency's scope, so there is
	// nothing of theirs to take (until then 409 scope_name_in_use, present
	// defect 51). A name the agency already uses is refused by the key.
	sc, broken, err := settings.UpdateScope(r.Context(), s.db, sid, settings.LocalScopeInput{
		Scope: inp.Scope, Description: inp.Description, Hosts: inp.Hosts, RawInventory: inp.RawInventory,
	}, id.Email)
	if err != nil {
		if validationErr, ok := errors.AsType[settings.InventoryValidationError](err); ok {
			httpx.JSON(w, http.StatusUnprocessableEntity, struct {
				Code    string               `json:"code"`
				Message string               `json:"message"`
				Errors  []settings.LineError `json:"errors"`
			}{"inventory_secret_rejected", "the inventory contains inline secret values; use env-var-NAME indirection", validationErr.Errors})
			return
		}
		if busy, ok := errors.AsType[*settings.ErrBoundScopeBusy](err); ok {
			httpx.Fail(w, http.StatusConflict, "scope_bound_busy", busy.Error())
			return
		}
		if strings.Contains(err.Error(), "only cronomicon-source") {
			httpx.Fail(w, http.StatusConflict, "conflict", err.Error())
			return
		}
		if strings.Contains(err.Error(), "UNIQUE") {
			httpx.Fail(w, http.StatusConflict, "conflict", "scope name already exists")
			return
		}
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	if sc == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "scope not found")
		return
	}
	// Merge brokenReferences into response (S9).
	type updateResp struct {
		settings.Scope
		BrokenReferences []settings.BrokenReference `json:"brokenReferences"`
	}
	if broken == nil {
		broken = []settings.BrokenReference{}
	}
	// A rename needs no session work since LR-78: no session holds a scope name.
	// UpdateScope told the grant snapshot, so the new name is what every grant on
	// this scope's agency covers from the next request, and the old one covers
	// nothing — the name-reuse vector SU-5 closed with a sign-out stays closed.
	httpx.JSON(w, http.StatusOK, updateResp{Scope: *sc, BrokenReferences: broken})
}

func (s *Server) handleDeleteScope(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	sid := r.PathValue("scopeId")
	found, err := settings.DeleteScope(r.Context(), s.db, sid, id.Email)
	if err != nil {
		if busy, ok := errors.AsType[*settings.ErrBoundScopeBusy](err); ok {
			httpx.Fail(w, http.StatusConflict, "scope_bound_busy", busy.Error())
			return
		}
		if strings.Contains(err.Error(), "only cronomicon-source") || strings.Contains(err.Error(), "referenced by") {
			httpx.Fail(w, http.StatusConflict, "conflict", err.Error())
			return
		}
		httpx.Fail500(w, s.log, "delete_failed", err)
		return
	}
	if !found {
		httpx.Fail(w, http.StatusNotFound, "not_found", "scope not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ── Alert handlers ──────────────────────────────────────────────────────────

func (s *Server) handleListAlerts(w http.ResponseWriter, r *http.Request) {
	list, err := settings.ListAlertRules(r.Context(), s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	// Whose each rule is (2.5.0 C4, AL-1; CF-1): every rule, recipients and
	// all, was every session's.
	list = keepReadable(r, list, func(a settings.AlertRule) string { return a.OwnerAgency })
	httpx.JSON(w, http.StatusOK, list)
}

// alertRuleFor is the rule the route names, if the caller may change it
// (AL-3): 404 to one who may not read it (question 72), 403 to one who reads
// it but holds no configureApp on its agency.
func (s *Server) alertRuleFor(w http.ResponseWriter, r *http.Request, id auth.Identity) (*settings.AlertRule, bool) {
	ar, err := settings.GetAlertRule(r.Context(), s.db, r.PathValue("alertId"))
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return nil, false
	}
	if ar == nil || !readsAgency(r, ar.OwnerAgency) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "alert rule not found")
		return nil, false
	}
	if !id.CanAgency(auth.PermConfigureApp, agencyOrGlobal(ar.OwnerAgency)) {
		httpx.Fail(w, http.StatusForbidden, "forbidden", "configureApp on the rule's agency is required")
		return nil, false
	}
	return ar, true
}

// alertTargetsInAgency refuses a rule that names a push target not of its own
// agency (2.5.0 C4, AL-2; question 79, IN-6): an agency's rule sends to its
// agency's targets, a Global rule to Global's. One the caller cannot read is
// refused the same way as one that does not exist.
func (s *Server) alertTargetsInAgency(w http.ResponseWriter, r *http.Request, inp settings.AlertRuleInput, owner string) bool {
	if len(inp.TargetIDs) == 0 {
		return true
	}
	bad, err := settings.AlertTargetsOutsideAgency(r.Context(), s.db, inp.TargetIDs, owner)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return false
	}
	if len(bad) > 0 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "unknown_target",
			"the rule's agency has no push target "+strings.Join(bad, ", ")+": a rule sends to its own agency's targets")
		return false
	}
	return true
}

// alertTargetView is a push target as this caller may see it (question 81):
// its URL is often the credential itself, and only one who may change the
// target (configureApp on its agency) reads it; others see that one is set.
func alertTargetView(id auth.Identity, t settings.AlertTarget) settings.AlertTarget {
	if !id.CanAgency(auth.PermConfigureApp, agencyOrGlobal(t.OwnerAgency)) {
		t.URL = ""
	}
	return t
}

func (s *Server) handleListAlertTargets(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	list, err := settings.ListAlertTargets(r.Context(), s.db, s.cfg)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	list = keepReadable(r, list, func(t settings.AlertTarget) string { return t.OwnerAgency })
	for i := range list {
		list[i] = alertTargetView(id, list[i])
	}
	httpx.JSON(w, http.StatusOK, list)
}

// alertTargetFor is the target the route names, if the caller may change it:
// 404 to one who may not read it (question 72), 403 to one who reads it but
// holds no configureApp on its agency (AL-3).
func (s *Server) alertTargetFor(w http.ResponseWriter, r *http.Request, id auth.Identity) (*settings.AlertTarget, bool) {
	t, err := settings.GetAlertTarget(r.Context(), s.db, s.cfg, r.PathValue("targetId"))
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return nil, false
	}
	if t == nil || !readsAgency(r, t.OwnerAgency) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "push target not found")
		return nil, false
	}
	if !id.CanAgency(auth.PermConfigureApp, agencyOrGlobal(t.OwnerAgency)) {
		httpx.Fail(w, http.StatusForbidden, "forbidden", "configureApp on the target's agency is required")
		return nil, false
	}
	return t, true
}

func decodeAlertTargetInput(w http.ResponseWriter, r *http.Request) (*settings.AlertTargetInput, bool) {
	var body struct {
		Label       string `json:"label"`
		Service     string `json:"service"`
		URL         string `json:"url"`
		Enabled     *bool  `json:"enabled"`
		OwnerAgency string `json:"ownerAgency"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return nil, false
	}
	inp := &settings.AlertTargetInput{
		Label: strings.TrimSpace(body.Label), Service: strings.TrimSpace(body.Service),
		URL: strings.TrimSpace(body.URL), Enabled: body.Enabled == nil || *body.Enabled,
		OwnerAgency: strings.TrimSpace(body.OwnerAgency),
	}
	if inp.URL == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "url_required", "a push target needs its Apprise URL")
		return nil, false
	}
	return inp, true
}

// genericPushScheme finds Apprise's generic webhook schemes (json, xml, form) and
// its relay (apprise: a second Apprise server, which reaches as far): each sends
// a request to any host its URL names, with headers its URL chooses
// (`+Header=value`), and the installation's Apprise gateway makes it, past the
// server's egress rules (question 117 added the relay, option A).
//
// They are found the way Apprise finds a URL in a target's text, not by
// splitting it: Apprise's URL_DETECTION_RE takes a scheme wherever a run of
// letters and digits stands before "://", whatever precedes it, and splits at
// separators Go's unicode.IsSpace does not know (U+001C–U+001F). So a scheme
// is refused anywhere it starts the string or follows a character that is not
// a letter or digit ("/json://…", "[json://…", "ntfy://x\x1cjson://…"); one
// preceded by a letter or digit is another scheme to Apprise ("xjson").
var genericPushScheme = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])((?:json|xml|form|apprise)s?)://`)

// pushTargetSchemeAllowed refuses an agency's push target that names a generic
// webhook unless a global administrator writes it (2.5.0 C12, present defect 95,
// question 112): an agency administrator could aim one at an internal address
// (a cloud metadata service, Vault on the loopback), which GR-10 refuses them
// for a repository. Global's targets are a global administrator's anyway. The
// services Apprise addresses by their own hosts, and the self-hosted ones
// (ntfy, Gotify, Mattermost), stay an agency's to name.
func pushTargetSchemeAllowed(w http.ResponseWriter, id auth.Identity, owner, raw string) bool {
	if agencyOrGlobal(owner) == agencyid.Global || id.GlobalAdmin(auth.PermConfigureApp) {
		return true
	}
	if m := genericPushScheme.FindStringSubmatch(raw); m != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "target_scheme_not_allowed",
			"an agency's push target may not use Apprise's generic webhooks or its relay ("+strings.ToLower(m[1])+"://): they reach "+
				"any address the server can. A global administrator can add one in this agency")
		return false
	}
	return true
}

func (s *Server) handleCreateAlertTarget(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	inp, ok := decodeAlertTargetInput(w, r)
	if !ok {
		return
	}
	owner, ok := s.requireRecordOwnerChoice(w, r, id, inp.OwnerAgency, "push target")
	if !ok {
		return
	}
	inp.OwnerAgency = owner
	if !pushTargetSchemeAllowed(w, id, owner, inp.URL) {
		return
	}
	t, err := settings.CreateAlertTarget(r.Context(), s.db, s.cfg, *inp, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "create_failed", err)
		return
	}
	httpx.JSON(w, http.StatusCreated, alertTargetView(id, *t))
}

func (s *Server) handleUpdateAlertTarget(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	stored, ok := s.alertTargetFor(w, r, id)
	if !ok {
		return
	}
	inp, ok := decodeAlertTargetInput(w, r)
	if !ok {
		return
	}
	// The URL a global administrator gave it may be kept by the agency's own
	// administrator (a label or the switch changed); a new one is judged.
	if inp.URL != stored.URL && !pushTargetSchemeAllowed(w, id, stored.OwnerAgency, inp.URL) {
		return
	}
	t, err := settings.UpdateAlertTarget(r.Context(), s.db, s.cfg, r.PathValue("targetId"), *inp, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	if t == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "push target not found")
		return
	}
	httpx.JSON(w, http.StatusOK, alertTargetView(id, *t))
}

func (s *Server) handleDeleteAlertTarget(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	if _, ok := s.alertTargetFor(w, r, id); !ok {
		return
	}
	found, err := settings.DeleteAlertTarget(r.Context(), s.db, r.PathValue("targetId"), id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "delete_failed", err)
		return
	}
	if !found {
		httpx.Fail(w, http.StatusNotFound, "not_found", "push target not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// alertJobInAgency refuses an agency's rule that names a job its agency does
// not have (2.5.0 C4, AL-1): it could match nothing of its own.
func (s *Server) alertJobInAgency(w http.ResponseWriter, r *http.Request, inp settings.AlertRuleInput, owner string) bool {
	if owner == agencyid.Global || inp.JobName == nil || *inp.JobName == "" {
		return true
	}
	ok, err := settings.AlertJobInAgency(r.Context(), s.db, *inp.JobName, owner)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return false
	}
	if !ok {
		httpx.Fail(w, http.StatusUnprocessableEntity, "unknown_job", "the rule's agency has no job named "+*inp.JobName)
		return false
	}
	return true
}

func (s *Server) handleCreateAlert(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	inp, err := decodeAlertRuleInput(r)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	if code, msg := validateAlertRuleInput(*inp); code != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, code, msg)
		return
	}
	// Whose: the agency the request works in, or one named that the caller
	// administers; Global only for a global administrator (AL-1, AL-3).
	owner, ok := s.requireRecordOwnerChoice(w, r, id, inp.OwnerAgency, "alert rule")
	if !ok {
		return
	}
	inp.OwnerAgency = owner
	if !alertTriggerFitsOwner(w, *inp, owner) || !s.alertJobInAgency(w, r, *inp, owner) || !s.alertTargetsInAgency(w, r, *inp, owner) {
		return
	}
	ar, err := settings.CreateAlertRule(r.Context(), s.db, *inp, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "create_failed", err)
		return
	}
	httpx.JSON(w, http.StatusCreated, ar)
}

func (s *Server) handleUpdateAlert(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	aid := r.PathValue("alertId")
	cur, ok := s.alertRuleFor(w, r, id)
	if !ok {
		return
	}
	inp, err := decodeAlertRuleInput(r)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	if code, msg := validateAlertRuleInput(*inp); code != "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, code, msg)
		return
	}
	if !alertTriggerFitsOwner(w, *inp, cur.OwnerAgency) || !s.alertJobInAgency(w, r, *inp, agencyOrGlobal(cur.OwnerAgency)) ||
		!s.alertTargetsInAgency(w, r, *inp, agencyOrGlobal(cur.OwnerAgency)) {
		return
	}
	ar, err := settings.UpdateAlertRule(r.Context(), s.db, aid, *inp, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	if ar == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "alert rule not found")
		return
	}
	httpx.JSON(w, http.StatusOK, ar)
}

func (s *Server) handleDeleteAlert(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	aid := r.PathValue("alertId")
	if _, ok := s.alertRuleFor(w, r, id); !ok {
		return
	}
	found, err := settings.DeleteAlertRule(r.Context(), s.db, aid, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "delete_failed", err)
		return
	}
	if !found {
		httpx.Fail(w, http.StatusNotFound, "not_found", "alert rule not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func decodeAlertRuleInput(r *http.Request) (*settings.AlertRuleInput, error) {
	var body struct {
		TargetMode string   `json:"targetMode"`
		JobName    *string  `json:"jobName"`
		Trigger    string   `json:"trigger"`
		Channels   []string `json:"channels"`
		Recipients *string  `json:"recipients"`
		Owner      *string  `json:"owner"`
		Enabled    bool     `json:"enabled"`
		// OwnerAgency is whose a new rule is (C4); an edit keeps the rule's.
		OwnerAgency string `json:"ownerAgency"`
		// TargetIDs: absent keeps an edited rule's targets (AL-2).
		TargetIDs *[]string `json:"targetIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	inp := &settings.AlertRuleInput{
		TargetMode: body.TargetMode, JobName: body.JobName,
		Trigger: body.Trigger, Channels: body.Channels, Recipients: body.Recipients,
		Owner: body.Owner, Enabled: body.Enabled, OwnerAgency: body.OwnerAgency,
	}
	if body.TargetIDs != nil {
		inp.TargetIDs = append([]string{}, *body.TargetIDs...)
	}
	return inp, nil
}

// validateAlertRuleInput refuses a rule that could never fire (VF-15 / J-3).
// Until v0.52.23 the API accepted `tag` targeting, an `n-failures-window`
// trigger, and slack/webhook/in-app channels — all of which the dispatcher has
// no branch for, so the rule persisted, displayed, and did nothing. The
// vocabulary lives in internal/notify beside the code that acts on it; see
// TestAlertEnumsAreHonoured for the guard that keeps the two in step.
//
// Returns an httpx error code and a message naming the field, or "" if valid.
func validateAlertRuleInput(inp settings.AlertRuleInput) (code, msg string) {
	if !notify.TargetModeHonoured(inp.TargetMode) {
		return "invalid_target_mode", fmt.Sprintf(
			"targetMode %q is not supported — use \"job\" or \"all\". A rule with any other target matches no run.", inp.TargetMode)
	}
	if !notify.TriggerHonoured(inp.Trigger) {
		return "invalid_trigger", fmt.Sprintf(
			"trigger %q is not supported — it is matched against the run's terminal status (success, failure, warning, killed, skipped) or \"any\".", inp.Trigger)
	}
	for _, ch := range inp.Channels {
		if !notify.ChannelHonoured(ch) {
			return "invalid_channel", fmt.Sprintf(
				"channel %q has no delivery transport — use \"email\" or \"apprise\". Apprise fans out to Slack, Discord and webhooks.", ch)
		}
	}
	// 2.5.1 SG-17: a secret's or the backup keys' event is no job's, so a rule
	// aimed at a job would never hear it.
	if notJobTrigger(inp.Trigger) && strings.EqualFold(inp.TargetMode, "job") {
		return "invalid_target_mode", fmt.Sprintf("trigger %q is not about a job: its rule's target must be \"all\"", inp.Trigger)
	}
	return "", ""
}

// notJobTrigger reports whether trigger names an event that is no job's
// (2.5.1 SG-17).
func notJobTrigger(trigger string) bool {
	switch strings.ToLower(trigger) {
	case notify.TriggerSecretRevealed, notify.TriggerSecretChanged, notify.TriggerBackupKeyChanged,
		notify.TriggerCalendarUpdateAvailable, notify.TriggerCalendarUpdated, // 2.5.3 CA-28
		notify.TriggerFreezeOverridden: // 2.5.9 FO-7, question 270: every run, no job named
		return true
	}
	return false
}

// alertTriggerFitsOwner refuses a rule that could never fire because of
// whose it is: the backup keys are the installation's, so only a Global
// rule hears backup-key-changed (2.5.1 SG-17).
func alertTriggerFitsOwner(w http.ResponseWriter, inp settings.AlertRuleInput, owner string) bool {
	if strings.EqualFold(inp.Trigger, notify.TriggerBackupKeyChanged) && agencyOrGlobal(owner) != agencyid.Global {
		httpx.Fail(w, http.StatusUnprocessableEntity, "trigger_global_only",
			"backup-key-changed is about the installation's backup keys: only a rule of the built-in administration agency hears it")
		return false
	}
	return true
}

// ── SSH Host handlers ────────────────────────────────────────────────────────

func (s *Server) handleListSshHosts(w http.ResponseWriter, r *http.Request) {
	list, err := settings.ListSshHosts(r.Context(), s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if list == nil {
		list = []settings.SshHost{}
	}
	// Whose each record is (2.5.0 C2, CF-1), then the agency the request
	// works in (2.4.4).
	list = keepReadable(r, list, func(h settings.SshHost) string { return h.OwnerAgency })
	id, _ := auth.IdentityFrom(r.Context())
	rows, err := withRowFlags(list, func(h settings.SshHost) (rowFlags, error) { return s.hostRecordFlags(r.Context(), id, h.ID) })
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, rows)
}

func (s *Server) handleCreateSshHost(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	inp, _, err := decodeSshHostInput(r)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	// LR-69: a hand-written record is born in an agency its author administers —
	// the one named, their only one, or Global for a global administrator who
	// names none — and names only a key that agency may use (LR-72).
	owner, ok := s.requireRecordOwnerChoice(w, r, id, inp.OwnerAgency, "host record")
	if !ok {
		return
	}
	inp.OwnerAgency = owner
	if !s.requireKeyUsableBy(w, r, inp.AuthCredentialID, []string{owner}, "host record") {
		return
	}
	h, err := settings.CreateSshHost(r.Context(), s.db, *inp, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "create_failed", err)
		return
	}
	httpx.JSON(w, http.StatusCreated, h)
}

func (s *Server) handleUpdateSshHost(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	hid := r.PathValue("hostId")
	inp, rep, err := decodeSshHostInput(r)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	repaired, ok := s.requireHostWriteAllowed(w, r, id, hid, inp, rep)
	if !ok {
		return
	}
	h, err := settings.UpdateSshHost(r.Context(), s.db, hid, *inp, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	if h == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "host not found")
		return
	}
	if repaired {
		s.auditRepair(r.Context(), settings.RowAgency(r.Context(), s.db, "ssh_hosts", "owner_agency", hid), id.Email, "host record "+hid, "owner set to "+inp.OwnerAgency, rep)
	}
	httpx.JSON(w, http.StatusOK, h)
}

// requireHostWriteAllowed is the in-handler half of a host-record update, after
// requireHostOwner has established that the caller administers the record as it
// stands. Two things remain (LR-69, LR-72):
//
//   - Giving a hand-written record to ANOTHER agency is a repair (2.4.0 Phase
//     I4; IN-7; question 42): a global administrator's, with a reason; until
//     then an administrator of both agencies could. It reports whether the
//     write is one, for the handler's audit row. An imported record's owner is
//     its scope's and cannot be set here.
//   - The SSH key the record names must be one its owner may use: the owner's
//     own, or Global's. Credential ids are listed to every session, so without
//     this an administrator could point their host at another agency's key.
//     Checked when the key or the owner CHANGES; a record whose key was already
//     set is not refused over it on an unrelated edit (an upgraded installation
//     may hold such records, and the connect-time check is what stops them).
//
// The key a host names by NAME, in its scope's inventory, cannot be judged here
// — a name resolves at connect time — so the control that closes the hole is the
// same check made when the key is loaded (sshexec.keyGuard).
func (s *Server) requireHostWriteAllowed(w http.ResponseWriter, r *http.Request, id auth.Identity, hostID string, inp *settings.SshHostInput, rep repairInput) (repaired, ok bool) {
	// Read only what the decision needs: the record's scope, owner and key.
	var cur struct {
		ScopeID, AuthCredentialID *string
		OwnerAgency               string
	}
	err := s.db.QueryRowContext(r.Context(),
		`SELECT scope_id, owner_agency, auth_credential_id FROM ssh_hosts WHERE id = ?`, hostID).
		Scan(&cur.ScopeID, &cur.OwnerAgency, &cur.AuthCredentialID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, true // the handler's 404
	}
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return false, false
	}
	if cur.ScopeID != nil && *cur.ScopeID == "" {
		cur.ScopeID = nil
	}
	owner, ownerChanged := cur.OwnerAgency, false
	if cur.ScopeID != nil {
		inp.OwnerAgency = "" // the scope decides
	} else if inp.OwnerAgency != "" && inp.OwnerAgency != cur.OwnerAgency {
		if !s.requireKnownAgency(w, r, inp.OwnerAgency) {
			return false, false
		}
		if !s.requireRepair(w, r, id, rep, "this host record") {
			return false, false
		}
		owner, ownerChanged = inp.OwnerAgency, true
	}
	keyChanged := derefStr(inp.AuthCredentialID) != derefStr(cur.AuthCredentialID)
	if !keyChanged && !ownerChanged {
		return false, true
	}
	// An imported record of a scope in several agencies (the state from before
	// 2.3.0) may use a key of any of them, as its runs may.
	owners := []string{owner}
	if cur.ScopeID != nil {
		if owners, err = s.scopeAgencyIDs(r.Context(), *cur.ScopeID); err != nil {
			httpx.Fail500(w, s.log, "db_error", err)
			return false, false
		}
	}
	return ownerChanged, s.requireKeyUsableBy(w, r, inp.AuthCredentialID, owners, "host record")
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// scopeAgencyIDs returns the ids of the agencies a scope (by id) belongs to.
func (s *Server) scopeAgencyIDs(ctx context.Context, scopeID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT agency_id FROM scope_agencies WHERE scope_id = ? ORDER BY agency_id`, scopeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// requireKnownAgency answers 422 unknown_agency for an id that names no agency.
func (s *Server) requireKnownAgency(w http.ResponseWriter, r *http.Request, agencyID string) bool {
	var n int
	if err := s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM agencies WHERE id = ?`, agencyID).Scan(&n); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return false
	}
	if n == 0 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "unknown_agency", "agency "+agencyID+" does not exist")
		return false
	}
	return true
}

// requireRecordOwnerChoice settles the owner of a NEW host record or bastion
// (LR-69), by the rule every creation follows: the agency named if the caller
// administers it; with none named, the caller's only agency; and Global for a
// global administrator who names none.
func (s *Server) requireRecordOwnerChoice(w http.ResponseWriter, r *http.Request, id auth.Identity, requested, label string) (string, bool) {
	var named []string
	if requested != "" {
		named = []string{requested}
	}
	ids, ok := s.requireCreationAgencies(w, r, id, auth.PermConfigureApp, named, label)
	if !ok {
		return "", false
	}
	return ids[0], true
}

// requireKeyUsableBy refuses a record that names an SSH credential its owner
// may not use (LR-72): the key must belong to one of ownerIDs, or to Global.
// One answer for "no such key" and "another agency's key" — the refusal must
// not confirm which keys another agency holds. It binds a global administrator
// too: a Global record that named an agency's key would work for that agency's
// runs and fail for every other's, which is not what a Global record is.
func (s *Server) requireKeyUsableBy(w http.ResponseWriter, r *http.Request, credentialID *string, ownerIDs []string, label string) bool {
	if credentialID == nil || *credentialID == "" {
		return true
	}
	names, err := s.agencyNames(r.Context())
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return false
	}
	var owners []string
	for _, o := range ownerIDs {
		if n := names[o]; n != "" {
			owners = append(owners, n)
		}
	}
	usable, err := runref.KeyIDUsable(r.Context(), s.db, *credentialID, owners)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return false
	}
	if !usable {
		httpx.Fail(w, http.StatusUnprocessableEntity, "unknown_credential",
			"no SSH key with that id is usable by this "+label+"'s agency — choose a key of its own agency")
		return false
	}
	return true
}

func (s *Server) handleDeleteSshHost(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	hid := r.PathValue("hostId")
	found, err := settings.DeleteSshHost(r.Context(), s.db, hid, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "delete_failed", err)
		return
	}
	if !found {
		httpx.Fail(w, http.StatusNotFound, "not_found", "host not found")
		return
	}
	_ = id
	w.WriteHeader(http.StatusNoContent)
}

// decodeSshHostInput also returns the repair fields (I4): an update that
// gives the record another owner is a repair.
func decodeSshHostInput(r *http.Request) (*settings.SshHostInput, repairInput, error) {
	var body struct {
		Hostname         string  `json:"hostname"`
		Address          *string `json:"address"`
		Port             int     `json:"port"`
		OS               *string `json:"os"`
		Via              *string `json:"via"`
		AuthKeyEnvVar    *string `json:"authKeyEnvVar"`
		AuthCredentialID *string `json:"authCredentialId"`
		User             *string `json:"user"`
		OwnerAgency      string  `json:"ownerAgency"`
		repairInput
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, repairInput{}, err
	}
	return &settings.SshHostInput{
		OwnerAgency: strings.TrimSpace(body.OwnerAgency),
		Hostname:    body.Hostname, Address: body.Address, Port: body.Port,
		OS: body.OS, Via: body.Via, AuthKeyEnvVar: body.AuthKeyEnvVar,
		AuthCredentialID: body.AuthCredentialID, User: body.User,
	}, body.repairInput, nil
}

// handleTestSshHost runs a synchronous SSH connection test against a host,
// persists the outcome, audits it, and returns the result (ssh-update.md TC.4).
// A probe that ran but failed to authenticate/connect is still HTTP 200 — the
// test ran and its outcome is data; 4xx/5xx is reserved for "couldn't run it".
func (s *Server) handleTestSshHost(w http.ResponseWriter, r *http.Request) {
	idn, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	hid := r.PathValue("hostId")
	res, err := s.sshProbe.ProbeHost(r.Context(), hid)
	if err != nil {
		failProbe(w, s.log, err, "host")
		return
	}
	if err := settings.SetSshHostStatus(r.Context(), s.db, hid, res.Status, res.CheckedAt); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	name := hid
	out := sshTestResult{ProbeResult: res}
	if h, _ := settings.GetSshHost(r.Context(), s.db, hid); h != nil {
		name = h.Hostname
		// Surface the fingerprint the probe just pinned (FU-1) so the UI can show
		// "here's what we saw" for out-of-band comparison.
		out.HostKeyFingerprint = h.HostKeyFingerprint
		out.HostKeyType = h.HostKeyType
	}
	_ = settings.WriteChangeLog(r.Context(), s.db, settings.RowAgency(r.Context(), s.db, "ssh_hosts", "owner_agency", hid), idn.Email, "SSH Hosts", "tested", name, res.Status)
	// Additive (V1.1-2): also record the test as a History/Executions run with the
	// probe output as its Log Output. Best-effort — never fails the test request.
	s.recordSSHTestRun(r.Context(), settings.RowAgency(r.Context(), s.db, "ssh_hosts", "owner_agency", hid), name, res, idn.Email)
	s.log.Info("ssh host connection test", "host", name, "status", res.Status, "latencyMs", res.LatencyMs)
	httpx.JSON(w, http.StatusOK, out)
}

// sshTestResult is the "Test connection" wire response: the probe outcome plus
// the (non-secret) fingerprint of the host key pinned by the test (FU-1). The
// embedded ProbeResult flattens status/message/latencyMs/checkedAt.
type sshTestResult struct {
	sshexec.ProbeResult
	HostKeyFingerprint string `json:"hostKeyFingerprint,omitempty"`
	HostKeyType        string `json:"hostKeyType,omitempty"`
}

// failProbe maps the "couldn't run the test" sentinels to HTTP status codes.
func failProbe(w http.ResponseWriter, log *slog.Logger, err error, kind string) {
	switch {
	case errors.Is(err, sshexec.ErrProbeNotFound):
		httpx.Fail(w, http.StatusNotFound, "not_found", kind+" not found")
	case errors.Is(err, sshexec.ErrProbeInFlight):
		httpx.Fail(w, http.StatusConflict, "conflict", "a connection test is already in progress")
	default:
		httpx.Fail500(w, log, "probe_failed", err)
	}
}

// ── Bastion handlers ─────────────────────────────────────────────────────────

func (s *Server) handleListBastions(w http.ResponseWriter, r *http.Request) {
	list, err := settings.ListBastions(r.Context(), s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if list == nil {
		list = []settings.SshBastion{}
	}
	// Whose each bastion is (2.5.0 C2, CF-1), then the agency the request
	// works in (2.4.4).
	list = keepReadable(r, list, func(b settings.SshBastion) string { return b.OwnerAgency })
	id, _ := auth.IdentityFrom(r.Context())
	rows, err := withRowFlags(list, func(b settings.SshBastion) (rowFlags, error) { return s.bastionFlags(r.Context(), id, b.ID) })
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, rows)
}

func (s *Server) handleCreateBastion(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	inp, _, err := decodeBastionInput(r)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	owner, ok := s.requireRecordOwnerChoice(w, r, id, inp.OwnerAgency, "bastion")
	if !ok {
		return
	}
	inp.OwnerAgency = owner
	if !s.requireKeyUsableBy(w, r, inp.AuthCredentialID, []string{owner}, "bastion") {
		return
	}
	b, err := settings.CreateBastion(r.Context(), s.db, *inp, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "create_failed", err)
		return
	}
	httpx.JSON(w, http.StatusCreated, b)
}

func (s *Server) handleUpdateBastion(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	bid := r.PathValue("bastionId")
	inp, rep, err := decodeBastionInput(r)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	// requireBastionOwner let the caller in on the bastion as it stands. Giving
	// it to another agency is a repair (I4; IN-7; question 42), and its key must
	// be one its (new) owner may use — checked when either changes (LR-72).
	var cur struct {
		OwnerAgency      string
		AuthCredentialID *string
	}
	gerr := s.db.QueryRowContext(r.Context(),
		`SELECT owner_agency, auth_credential_id FROM bastions WHERE id = ?`, bid).Scan(&cur.OwnerAgency, &cur.AuthCredentialID)
	if gerr != nil && !errors.Is(gerr, sql.ErrNoRows) {
		httpx.Fail500(w, s.log, "db_error", gerr)
		return
	}
	repaired := false
	if gerr == nil {
		owner, ownerChanged := cur.OwnerAgency, false
		if inp.OwnerAgency != "" && inp.OwnerAgency != cur.OwnerAgency {
			if !s.requireKnownAgency(w, r, inp.OwnerAgency) {
				return
			}
			if !s.requireRepair(w, r, id, rep, "this bastion") {
				return
			}
			owner, ownerChanged, repaired = inp.OwnerAgency, true, true
		}
		if ownerChanged || derefStr(inp.AuthCredentialID) != derefStr(cur.AuthCredentialID) {
			if !s.requireKeyUsableBy(w, r, inp.AuthCredentialID, []string{owner}, "bastion") {
				return
			}
		}
	}
	b, err := settings.UpdateBastion(r.Context(), s.db, bid, *inp, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	if b == nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "bastion not found")
		return
	}
	if repaired {
		s.auditRepair(r.Context(), settings.RowAgency(r.Context(), s.db, "bastions", "owner_agency", bid), id.Email, "bastion "+bid, "owner set to "+inp.OwnerAgency, rep)
	}
	httpx.JSON(w, http.StatusOK, b)
}

func (s *Server) handleDeleteBastion(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	bid := r.PathValue("bastionId")
	found, err := settings.DeleteBastion(r.Context(), s.db, bid, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "delete_failed", err)
		return
	}
	if !found {
		httpx.Fail(w, http.StatusNotFound, "not_found", "bastion not found")
		return
	}
	_ = id
	w.WriteHeader(http.StatusNoContent)
}

// decodeBastionInput also returns the repair fields (I4): an update that
// gives the bastion another owner is a repair.
func decodeBastionInput(r *http.Request) (*settings.SshBastionInput, repairInput, error) {
	var body struct {
		Name             string  `json:"name"`
		Address          string  `json:"address"`
		Port             int     `json:"port"`
		Username         *string `json:"username"`
		AuthKeyEnvVar    *string `json:"authKeyEnvVar"`
		AuthCredentialID *string `json:"authCredentialId"`
		Zone             *string `json:"zone"`
		OwnerAgency      string  `json:"ownerAgency"`
		repairInput
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, repairInput{}, err
	}
	return &settings.SshBastionInput{
		OwnerAgency: strings.TrimSpace(body.OwnerAgency),
		Name:        body.Name, Address: body.Address, Port: body.Port,
		Username: body.Username, AuthKeyEnvVar: body.AuthKeyEnvVar,
		AuthCredentialID: body.AuthCredentialID, Zone: body.Zone,
	}, body.repairInput, nil
}

// decodeCredentialInput parses an SSH key credential create/update body. material
// (the private key) is write-only and never echoed back.
// decodeCredentialInput also returns the agencyIds the caller asked to place a
// NEW credential in (RF-Q2(a)); the update route ignores them — membership edits
// stay on PUT /ssh-credential-agencies.
func decodeCredentialInput(r *http.Request) (*sshkeys.CreateInput, []string, error) {
	var body struct {
		Label       string   `json:"label"`
		Description *string  `json:"description"`
		Source      string   `json:"source"`
		Material    string   `json:"material"`
		VaultRef    string   `json:"vaultRef"`
		AgencyIDs   []string `json:"agencyIds"`
		RunnerIDs   []string `json:"runnerIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, nil, err
	}
	if body.Source == "" {
		body.Source = "stored"
	}
	return &sshkeys.CreateInput{
		Label: body.Label, Description: body.Description, Source: body.Source,
		Material: body.Material, VaultRef: body.VaultRef, RunnerIDs: body.RunnerIDs,
	}, body.AgencyIDs, nil
}

// handleTestBastion runs a synchronous SSH connection test against a bastion,
// authenticating with the bastion's own username + key (ssh-update.md TC.4).
func (s *Server) handleTestBastion(w http.ResponseWriter, r *http.Request) {
	idn, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	bid := r.PathValue("bastionId")
	res, err := s.sshProbe.ProbeBastion(r.Context(), bid)
	if err != nil {
		failProbe(w, s.log, err, "bastion")
		return
	}
	if err := settings.SetBastionStatus(r.Context(), s.db, bid, res.Status, res.CheckedAt); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	name := bid
	out := sshTestResult{ProbeResult: res}
	if b, _ := settings.GetBastion(r.Context(), s.db, bid); b != nil {
		name = b.Name
		out.HostKeyFingerprint = b.HostKeyFingerprint
		out.HostKeyType = b.HostKeyType
	}
	_ = settings.WriteChangeLog(r.Context(), s.db, settings.RowAgency(r.Context(), s.db, "bastions", "owner_agency", bid), idn.Email, "Bastions", "tested", name, res.Status)
	// Additive (V1.1-2): also record the test as a History/Executions run with the
	// probe output as its Log Output. Best-effort — never fails the test request.
	s.recordSSHTestRun(r.Context(), settings.RowAgency(r.Context(), s.db, "bastions", "owner_agency", bid), name, res, idn.Email)
	s.log.Info("ssh bastion connection test", "bastion", name, "status", res.Status, "latencyMs", res.LatencyMs)
	httpx.JSON(w, http.StatusOK, out)
}

// ── Global Settings handlers ─────────────────────────────────────────────────

// handleGitAllowedHostsOutside answers which connected repositories the list
// in `host` (repeated; none is the empty list) would not allow: what turning
// the list on, or saving it, stops syncing (2.5.6 ON-6). It judges the list
// it is given, not the stored one, so the card can say it about what is on
// the screen.
func (s *Server) handleGitAllowedHostsOutside(w http.ResponseWriter, r *http.Request) {
	out, err := settings.ReposOutsideHosts(r.Context(), s.db, r.URL.Query()["host"])
	if errors.Is(err, settings.ErrValidation) {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
		return
	}
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, struct {
		Items []settings.RepoOutsideHosts `json:"items"`
	}{out})
}

func (s *Server) handleGetGeneralSettings(w http.ResponseWriter, r *http.Request) {
	gs, err := settings.GetGlobalSettings(r.Context(), s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	// Surface the server's OS timezone — where cron schedules actually evaluate
	// (time.Local) — so the Settings view can warn when the operator's browser
	// zone differs (review decision 3). This is distinct from gs.Timezone, which
	// is an advisory display preference and does not affect scheduling.
	zoneName, offsetSec := time.Now().Zone()
	tz := time.Local.String()
	if tz == "" || tz == "Local" {
		tz = zoneName
	}
	// appTimezone is the resolved, validated zone the app actually schedules AND
	// displays in (gs.Timezone if loadable, else time.Local — the TZ fallback).
	// It is what the SPA formats timestamps in (timezone-update §5.1).
	httpx.JSON(w, http.StatusOK, struct {
		*settings.GlobalSettings
		ServerTimezone         string `json:"serverTimezone"`
		ServerUTCOffsetMinutes int    `json:"serverUtcOffsetMinutes"`
		AppTimezone            string `json:"appTimezone"`
	}{
		GlobalSettings:         gs,
		ServerTimezone:         tz,
		ServerUTCOffsetMinutes: offsetSec / 60,
		AppTimezone:            settings.ResolveEffectiveTimezone(gs).String(),
	})
}

func (s *Server) handleUpdateGeneralSettings(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	var inp settings.GlobalSettings
	if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	// Whether SSH certificates were on before this save: turning them off
	// cancels the certificate setup runs still waiting ("Answers" row 32).
	certsWereOn, err := settings.SSHCertificatesEnabled(r.Context(), s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	gs, err := settings.UpdateGlobalSettings(r.Context(), s.db, inp, id.Email)
	if err != nil {
		// A bad input value (an invalid timezone) is a 422, not a
		// 500 — the operator can fix it (timezone-update §6).
		if errors.Is(err, settings.ErrValidation) {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
			return
		}
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	// If the effective app zone changed, rebuild the cron engine in the new zone
	// (robfig/cron can't re-zone in place) AND refresh the cached zone the schedule
	// projections read — keeping scheduling and display in agreement (timezone-update
	// §4.2/§4.4). Order matters: rebuild the scheduler FIRST so it adopts the new
	// zone, THEN point the display cache at the same zone. The scheduler adopts the
	// zone unconditionally (the engine is rebuilt + started in it; entries self-heal
	// via the backstop if the immediate reload errored), so the cache is updated even
	// when the reschedule reports an error — never leaving display in a zone the
	// scheduler isn't using.
	newLoc := settings.ResolveEffectiveTimezone(gs)
	if newLoc.String() != s.appLocation().String() {
		if s.scheduleTimezoneReload != nil {
			if rerr := s.scheduleTimezoneReload(r.Context(), newLoc); rerr != nil {
				// The save succeeded and the engine adopted the zone; a failed entry
				// reload is logged, not fatal — the backstop converges it.
				s.log.Error("settings: timezone reschedule reload failed", "zone", newLoc.String(), "err", rerr)
			}
		}
		s.appLoc.Store(newLoc)
	}
	out := generalSettingsAnswer{GlobalSettings: gs}
	if certsWereOn && inp.SSHCertificatesEnabled != nil && !*inp.SSHCertificatesEnabled {
		// Not cut short by the client going away: the switch is saved.
		n, cerr := s.cancelCertificateSetupRuns(context.WithoutCancel(r.Context()), id.Email)
		if cerr != nil {
			// The switch is saved, and the claim takes no certificate run
			// while it is off: a run left waiting is the old behaviour, logged.
			s.log.Error("settings: cancel the waiting certificate setup runs", "err", cerr)
		}
		out.CancelledSetupRuns = &n
	}
	httpx.JSON(w, http.StatusOK, out)
}

// generalSettingsAnswer is PUT /settings/general's answer: the settings, and
// when the save turned SSH certificates off, how many waiting certificate
// setup runs it cancelled.
type generalSettingsAnswer struct {
	*settings.GlobalSettings
	CancelledSetupRuns *int `json:"cancelledSetupRuns,omitempty"`
}

// cancelCertificateSetupRuns ends every setup run still waiting for a runner
// that would log in with a certificate ("Answers" row 32, the review of
// 2.5.8): turning certificates off would otherwise leave it waiting, with no
// expiry, to start unannounced when they came back on. Each is ended as a
// person's stop of a queued run is (stopRun, held to runs still queued), by
// the person who turned them off. A run already running is not stopped (its
// next signature is refused), and Prepare new hosts, which logs in with a
// key, is not a certificate run. The set is exactly the claim's certificate
// runs among the setup runs (execspec.RunScopeIsCertificateSQL), so a keyed
// run whose scope switched to certificates while it waited is one too. The
// setting is written before this runs, so the claim takes none of these
// meanwhile.
func (s *Server) cancelCertificateSetupRuns(ctx context.Context, actor string) (int, error) {
	type waiting struct{ id, job, scope, agency string }
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.job_name, COALESCE(r.scope, ''), COALESCE(r.owner_agency, '')
		  FROM runs r
		 WHERE r.status = 'queued' AND r.setup_action IS NOT NULL
		   AND `+execspec.RunScopeIsCertificateSQL("r")+`
		 ORDER BY r.created_at, r.id`)
	if err != nil {
		return 0, err
	}
	var runs []waiting
	for rows.Next() {
		var w waiting
		if err := rows.Scan(&w.id, &w.job, &w.scope, &w.agency); err != nil {
			rows.Close()
			return 0, err
		}
		runs = append(runs, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	const why = "SSH certificates were turned off"
	n := 0
	for _, w := range runs {
		stopped, err := s.stopRun(ctx, runStop{
			TraceID: w.id, JobName: w.job, Scope: w.scope, Agency: w.agency,
			Actor: actor, Disposition: "killed", Why: why, OnlyQueued: true,
		})
		if err != nil {
			return n, err
		}
		if !stopped {
			continue // taken or ended meanwhile
		}
		n++
		// The run's own reason, which History and the scope's panel show.
		if _, err := s.db.ExecContext(ctx, `UPDATE runs SET queued_reason = ? WHERE id = ? AND status = 'killed' AND killed_by = ?`,
			"Cancelled: "+why+" (by "+actor+") before a runner took it", w.id, actor); err != nil {
			return n, err
		}
	}
	return n, nil
}

// handleCapabilities reports which optional integrations are configured AND the
// caller's effective authz permissions so the SPA can gate features without a
// failed write (PP-B1). Session-gated; leaks no secrets, only booleans.
func (s *Server) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	// P2.1: reflect ResolveVaultRuntime (env-OR-DB), not env-only. L7: report vault
	// capable only when a REAL client is actually WIRED, not merely when config is
	// present — a bad CA bundle leaves the stub, and reporting vault=true then would
	// have the SPA offer a vault option whose every reveal fails "unavailable". Wire a
	// client (process-singleton, cheap) and ask whether it is a real one.
	capSec := secrets.New(s.db, s.cfg, s.log)
	settings.WireVaultClient(r.Context(), s.db, s.cfg, capSec, s.log)
	vaultOK := capSec.VaultConfigured()
	// compose = the caller may author cronomicon-source jobs and workflows (A11). Was
	// HasRole("admin") until AF-2 made it a grantable, agency-bound permission; it
	// is now a flat-union flag like its siblings — "may you compose SOMEWHERE" —
	// and like them it is for nav gating only. Per-object truth is the server's
	// requireComposeScope, which a departmental composer will still fail for a job
	// outside their agencies.
	var perms rolePermissions
	var unrestricted bool
	var composeUnbound bool
	// GC-15 — the "…Global" flags answer "may this caller do this to the
	// INSTALLATION", which is what requireGlobal asks. The flat flags above them
	// answer "somewhere" and are true for an administrator of one agency, who
	// since v2.2.2 is refused by every install-wide route; the SPA reads these
	// to say so on the control instead of teaching the rule by 403.
	var globalConfigureApp, globalManageRoles, globalManageEnvVars, globalPublish, globalManageFreezes, composeAdmin bool
	if id, ok := auth.IdentityFrom(r.Context()); ok {
		perms = permsForRoles(id.Roles)
		unrestricted = id.Unrestricted()
		globalConfigureApp = id.GlobalAdmin(auth.PermConfigureApp)
		globalManageRoles = id.GlobalAdmin(auth.PermManageRoles)
		globalManageEnvVars = id.GlobalAdmin(auth.PermManageEnvVars)
		globalPublish = id.GlobalAdmin(auth.PermPublishSchedule)
		globalManageFreezes = id.GlobalAdmin(auth.PermManageFreezes)
		composeAdmin = isComposeAdmin(id)
		// AF-2 — may this caller author an ALL-scoped (unscoped) definition? Only
		// an unrestricted compose grant may, because a scheduled fire of an unbound
		// job runs scope-unchecked (RB-30). The composer reads this to withhold the
		// "All agencies (global)" option rather than teaching the rule by 403.
		composeUnbound = id.CanUnbound(auth.PermCompose)
	}
	compose := perms.Compose
	// triggerJobs/killJobs are FLAT UNION semantics — "may this actor do this
	// SOMEWHERE" (RB-3). They are for coarse nav gating only and must never gate a
	// route: an operator on Finance reports triggerJobs=true and still cannot
	// trigger a Tax job. Per-row truth is RB-24 (canRun/canKill on list rows).
	//
	// Deliberately NOT emitted: viewDashboard and editSchedules, which RB-Q9/RB-Q13
	// delete outright in Phase 1 — a permission that cannot be enforced should not
	// be advertised as if it were.
	httpx.JSON(w, http.StatusOK, map[string]bool{
		"vault":           vaultOK,
		"apprise":         s.cfg.AppriseURL != "",
		"compose":         compose,
		"manageRoles":     perms.ManageRoles,
		"configureApp":    perms.ConfigureApp,
		"manageEnvVars":   perms.ManageEnvVars,
		"publishSchedule": perms.PublishSchedule,
		"triggerJobs":     perms.TriggerJobs,
		"killJobs":        perms.KillJobs,
		// 2.5.9 FO-10: "somewhere", for the nav; the calendars' row flags and a
		// refusal's overridable are the per-object answers.
		"manageFreezes":         perms.ManageFreezes,
		"composeUnbound":        composeUnbound,
		"configureAppGlobal":    globalConfigureApp,
		"manageRolesGlobal":     globalManageRoles,
		"manageEnvVarsGlobal":   globalManageEnvVars,
		"publishScheduleGlobal": globalPublish,
		// 2.5.9 FO-10: the installation freeze's (Settings → Freezes, which has
		// no row to carry a flag).
		"manageFreezesGlobal": globalManageFreezes,
		// Reusable schedules, calendars, reactions, revisions and the recycle
		// bin — see requireComposeAdmin.
		"composeAdmin": composeAdmin,
		// RB-29: not a permission — a fact about scope REACH. The Run dialog needs it
		// to offer a compliance path for RB-26: an unscoped job must be bound to a
		// scope by a restricted caller, while an unrestricted one may deliberately run
		// it unbound (the system-global case). Without this the UI cannot tell those
		// two callers apart and would have to let both discover the rule via a 403.
		"unrestricted": unrestricted,
	})
}

func (s *Server) handleGetNotifications(w http.ResponseWriter, r *http.Request) {
	nc, err := settings.GetNotificationConfig(r.Context(), s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	// The gateway's address is the administrator's to read (GC-14). The push
	// targets, whose URLs are their credentials, are no longer here (2.5.0 C7,
	// question 99): /alert-targets serves them, by its own rule (question 81).
	if nc != nil && nc.Apprise != nil && !isGlobal(r, auth.PermConfigureApp) {
		masked := *nc.Apprise
		masked.APIURL = ""
		nc.Apprise = &masked
	}
	// The relay's address, account and recipients likewise (2.5.0 C2, question
	// 70: they were every session's); whether email is set up still shows.
	if nc != nil && nc.SMTP != nil && !isGlobal(r, auth.PermConfigureApp) {
		masked := *nc.SMTP
		masked.Host, masked.Username, masked.Recipients = "", "", []string{}
		nc.SMTP = &masked
	}
	httpx.JSON(w, http.StatusOK, nc)
}

func (s *Server) handleGetAuditCompliance(w http.ResponseWriter, r *http.Request) {
	ac, err := settings.GetAuditCompliance(r.Context(), s.db)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, ac)
}

func (s *Server) handleUpdateAuditCompliance(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	var inp settings.AuditCompliance
	if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	ac, err := settings.UpdateAuditCompliance(r.Context(), s.db, inp, id.Email)
	if err != nil {
		// These knobs drive the nightly sweep since LU-2, so a bad value is now
		// destructive rather than merely stored — surface the rejection as a 422
		// the form can render instead of an opaque 500.
		if ve, ok := errors.AsType[*settings.ValidationError](err); ok {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", ve.Error())
			return
		}
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	// The sweeper re-reads this blob at the top of each run (LU-2), so the change
	// lands on the next nightly sweep with no restart.
	s.log.Info("retention settings updated", "actor", id.Email,
		"runs_days", ac.RetentionDays.Runs, "log_files_days", ac.RetentionDays.LogFiles)
	httpx.JSON(w, http.StatusOK, ac)
}

func (s *Server) handleUpdateNotifications(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	var inp settings.NotificationConfig
	if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	nc, err := settings.UpdateNotificationConfig(r.Context(), s.db, s.cfg, inp, id.Email)
	if err != nil {
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	httpx.JSON(w, http.StatusOK, nc)
}

// handleTestNotification sends a test message over every configured transport
// (K-5). It closes the gap Phase K exposed: the per-transport "last sent" line
// only filled in after a real run failed, so an operator configuring
// notifications could not answer "can this reach anyone?" without waiting for
// something to break.
//
// Takes no body on purpose — every address, gateway and target comes from stored
// config, so this cannot be used to mail an arbitrary recipient.
//
// Always 200 when the send was attempted, with per-transport outcomes in the
// body: a refused SMTP connection is a true answer to the operator's question,
// not a server error. Only a failure to READ the config is a 500.
func (s *Server) handleTestNotification(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	report, err := notify.New(s.db, s.cfg, s.log).SendTest(r.Context())
	if err != nil {
		httpx.Fail500(w, s.log, "test_failed", err)
		return
	}
	// Audited because it delivers to real inboxes: "who sent the 3am test mail"
	// is a question someone will ask.
	outcome := "no transport sent"
	if report.AnySent() {
		outcome = "sent"
	}
	settings.Audit(r.Context(), s.db, agencyid.Global, id.Email, "Notifications", "test", outcome, detailForTest(report))
	httpx.JSON(w, http.StatusOK, report)
}

// detailForTest renders the per-transport outcomes for the audit row.
func detailForTest(report notify.TestReport) string {
	parts := make([]string, 0, len(report.Results))
	for _, res := range report.Results {
		state := "failed"
		switch {
		case res.Sent:
			state = "sent"
		case res.Skipped:
			state = "skipped"
		}
		parts = append(parts, fmt.Sprintf("%s: %s (%s)", res.Transport, state, res.Detail))
	}
	return strings.Join(parts, "; ")
}

// ── Audit Export handler ─────────────────────────────────────────────────────

func (s *Server) handleAuditExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from := q.Get("from")
	to := q.Get("to")
	format := q.Get("format")
	if format == "" {
		format = "json"
	}
	if format != "csv" && format != "json" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "format must be csv or json")
		return
	}
	var eventTypes []string
	if raw := q.Get("eventTypes"); raw != "" {
		eventTypes = strings.Split(raw, ",")
	}

	contentType := "application/json"
	if format == "csv" {
		contentType = "text/csv"
	}
	filename := fmt.Sprintf("cronomicon-audit.%s", format)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", "attachment; filename="+filename)
	w.WriteHeader(http.StatusOK)

	// Streamed row-by-row (CC.10) so a full-table export stays flat on memory.
	// Headers + 200 are already sent, so a mid-stream failure can only be logged;
	// the truncated body signals it to the operator.
	if err := settings.ExportAudit(r.Context(), s.db, w, from, to, eventTypes, format, auditExportScope(r)); err != nil {
		s.log.Error("audit export stream failed", "error", err)
	}
}

// rotateWebhookSecret rotates one repository's webhook secret and answers with
// the new one. The caller has decided who may (a global administrator for
// Global's; configureApp on the agency for an agency's, GR-9).
func (s *Server) rotateWebhookSecret(w http.ResponseWriter, r *http.Request, repoID, actor string) {
	var inp struct {
		UpdateGitlab   *bool `json:"updateGitlab"`
		OverlapMinutes *int  `json:"overlapMinutes"`
	}

	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
			return
		}
	}

	updateGitlab := true
	if inp.UpdateGitlab != nil {
		updateGitlab = *inp.UpdateGitlab
	}

	overlapMinutes := 5
	if inp.OverlapMinutes != nil {
		overlapMinutes = *inp.OverlapMinutes
		if overlapMinutes < 5 {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "overlapMinutes must be at least 5")
			return
		}
	}

	secret, gitlabUpdated, overlapUntil, err := settings.RotateWebhookSecret(r.Context(), s.db, s.cfg, repoID, updateGitlab, overlapMinutes, actor)
	if err != nil {
		switch {
		case errors.Is(err, settings.ErrWebhookSecretEnvPinned):
			httpx.Fail(w, http.StatusConflict, "env_pinned", err.Error())
		case errors.Is(err, settings.ErrRepoNotFound):
			httpx.Fail(w, http.StatusNotFound, "not_connected", "this agency has no repository connected")
		case errors.Is(err, settings.ErrRepoURLNotAllowed):
			httpx.Fail(w, http.StatusUnprocessableEntity, "repo_url_not_allowed", err.Error())
		case errors.Is(err, settings.ErrRotateNotConfigured):
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
		case errors.Is(err, settings.ErrGitlabUnreachable):
			httpx.Fail(w, http.StatusServiceUnavailable, "service_unavailable", err.Error())
		default:
			httpx.Fail500(w, s.log, "rotation_failed", err)
		}
		return
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"secret":        secret,
		"gitlabUpdated": gitlabUpdated,
		"overlapUntil":  overlapUntil.Format(time.RFC3339),
	})
}

func (s *Server) handleGetVaultSettings(w http.ResponseWriter, r *http.Request) {
	cfg, err := settings.GetVaultConfig(r.Context(), s.db, s.cfg)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, cfg)
}

func (s *Server) handleUpdateVaultSettings(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	var inp settings.VaultConfig
	if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	cfg, err := settings.UpdateVaultConfig(r.Context(), s.db, s.cfg, inp, id.Email)
	if err != nil {
		if ve, ok := errors.AsType[*settings.ValidationError](err); ok {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", ve.Error())
			return
		}
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	// The vault client is wired once at startup (E.5).
	s.log.Warn("vault settings updated — connection changes take effect on restart", "actor", id.Email)
	httpx.JSON(w, http.StatusOK, cfg)
}

func (s *Server) handleGetLogStorageSettings(w http.ResponseWriter, r *http.Request) {
	cfg, err := settings.GetLogStorageConfig(r.Context(), s.db, s.cfg)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	s.overlayArchiveProgress(cfg)
	httpx.JSON(w, http.StatusOK, cfg)
}

// overlayArchiveProgress fills Archive.InProgress from the live sweep — the
// one archive-status field that is process state rather than a stored column.
func (s *Server) overlayArchiveProgress(cfg *settings.LogStorageConfig) {
	if cfg != nil && cfg.Archive != nil && s.logArchiveSync != nil {
		cfg.Archive.InProgress = s.logArchiveSync.InProgress()
	}
}

// handleLogStorageSyncNow runs one archive tick on demand (SL-2, SL-Q8).
// POST /settings/log-storage/sync[?reconcile=1]
//
// The tick runs in the background under the sweep's single-flight lock and the
// response is 202 with the status as of now — a tick may take up to its budget
// (10 min), far past any sensible request timeout. Refreshing the settings card
// shows progress via lastSync*/pending.
func (s *Server) handleLogStorageSyncNow(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	if s.logArchiveSync == nil {
		httpx.Fail(w, http.StatusServiceUnavailable, "log_archive_unavailable", "the log archive sync is not running in this process")
		return
	}
	if s.LogArchive() == nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "select the S3 archive backend and save first")
		return
	}
	if s.logArchiveSync.InProgress() {
		httpx.Fail(w, http.StatusConflict, "sync_in_progress", "a log archive sync is already running")
		return
	}
	reconcile := r.URL.Query().Get("reconcile") == "1" || r.URL.Query().Get("reconcile") == "true"
	actor := id.Email
	s.log.Info("log archive: sync requested", "actor", actor, "reconcile", reconcile)
	if s.shutdownWG != nil {
		s.shutdownWG.Add(1)
	}
	go func() {
		if s.shutdownWG != nil {
			defer s.shutdownWG.Done()
		}
		// Detached from the request: the tick must outlive the response.
		if err := s.logArchiveSync.Sync(s.runCtx, reconcile, actor); err != nil {
			s.log.Warn("log archive: on-demand sync ended with error", "actor", actor, "error", err)
		}
	}()
	cfg, err := settings.GetLogStorageConfig(r.Context(), s.db, s.cfg)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	if cfg.Archive == nil {
		cfg.Archive = &settings.LogArchiveStatus{}
	}
	cfg.Archive.InProgress = true
	httpx.JSON(w, http.StatusAccepted, cfg)
}

func (s *Server) handleUpdateLogStorageSettings(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	var inp settings.LogStorageConfig
	if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	cfg, err := settings.UpdateLogStorageConfig(r.Context(), s.db, s.cfg, inp, id.Email)
	if err != nil {
		if ve, ok := errors.AsType[*settings.ValidationError](err); ok {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", ve.Error())
			return
		}
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	// LU-5: re-point every run-log writer now rather than warning that a restart
	// is needed. Fired after the successful save, so the in-process value can
	// never get ahead of what's stored.
	if cfg.Local != nil && cfg.Local.Path != "" {
		s.applyLogDir(r.Context(), cfg.Local.Path)
		s.log.Info("log storage settings updated", "actor", id.Email, "log_dir", cfg.Local.Path, "backend", cfg.Backend)
	}
	// SL-1: same contract for the archive tier — the client the sweep and the
	// reader use is the one just saved, no restart.
	s.applyLogArchive(r.Context())
	s.overlayArchiveProgress(cfg)
	httpx.JSON(w, http.StatusOK, cfg)
}

func (s *Server) handleGetObservabilitySettings(w http.ResponseWriter, r *http.Request) {
	cfg, err := settings.GetObservabilityConfig(r.Context(), s.db, s.cfg)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	httpx.JSON(w, http.StatusOK, cfg)
}

func (s *Server) handleUpdateObservabilitySettings(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFrom(r.Context())
	if !ok {
		httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
		return
	}
	var inp settings.ObservabilityConfig
	if err := json.NewDecoder(r.Body).Decode(&inp); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "invalid_json", err.Error())
		return
	}
	cfg, err := settings.UpdateObservabilityConfig(r.Context(), s.db, s.cfg, inp, id.Email)
	if err != nil {
		if ve, ok := errors.AsType[*settings.ValidationError](err); ok {
			httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", ve.Error())
			return
		}
		httpx.Fail500(w, s.log, "update_failed", err)
		return
	}
	httpx.JSON(w, http.StatusOK, cfg)
}
