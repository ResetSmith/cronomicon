package runref

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"log/slog"
	"slices"

	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/internal/sshkeys"
)

// KeyMaterial is a resolved SSH-key reference: the decrypted private-key PEM plus
// its derived CRONOMICON_KEY_<name> reference. The executor writes it to a
// memfd/tmpfs file (0600) at dispatch (P1.4/D8) and points CRONOMICON_KEY_<name> at
// the path; the resolver only surfaces material and never touches the filesystem.
//
// RA-5: Reference carries the ALIAS when the binding declared one (it is the env
// key a job body reads), while Name stays the credential's own label — the agent
// keys its key-map by Name so a delivered key still resolves for the runner's own
// signer lookup. The two deliberately differ for an aliased key binding.
type KeyMaterial struct {
	Reference string
	Name      string
	Material  string
}

// FileMaterial is a resolved secret bound for FILE delivery (RA-12): its derived
// reference (alias-aware), its bare row name, and the value the executor writes to
// a 0600 file off the run tree. The resolver never touches the filesystem — it only
// surfaces the bytes, exactly as it does for key material.
type FileMaterial struct {
	Reference string
	Name      string
	Value     string
}

// Resolved is the output of a resolve pass: injectable values plus the redaction
// dictionary the run's log sinks must mask.
type Resolved struct {
	// Env maps a derived reference key (CRONOMICON_SECRET_x / CRONOMICON_VAR_x) to its
	// value, injected verbatim into the run child env at the executor seam.
	Env map[string]string
	// Keys are resolved SSH key materials (CRONOMICON_KEY_* references).
	Keys []KeyMaterial
	// Files are resolved secrets the executor must deliver as FILES rather than as
	// environment values (RA-12): the reference resolves to a path. Same delivery
	// shape as Keys — 0600, off the run tree, wiped at run end.
	Files []FileMaterial
	// Redact lists every SENSITIVE value resolved (secret values + key material)
	// for the run's log-redaction dictionary. Variable values are log-safe (D7)
	// and are NOT included.
	Redact []string
	// RedactNames says what each of those values is called (2.7.0): the stored
	// secret's key or the SSH key's label, with its owner agency's id. The run's
	// log masks a value under its name. It is beside Redact, never in its
	// place: every fail-closed check counts and reads Redact. A secret read
	// from an external store is in no stored dictionary, so this is the only
	// place its name comes from.
	RedactNames []secrets.NamedValue
	// Refs is audit metadata for every reference actually injected (P1.6): kind,
	// bare name, and backing source — NEVER values. The dispatch audit records
	// WHICH references a run received, not their contents.
	Refs []ResolvedRef
}

// ResolvedRef is dispatch-audit metadata for one injected reference: its kind, bare
// name, the alias it was injected under (RA-7; empty when injected under its own
// name), and backing source ("stored"|"vault"). It carries NO value.
//
// BOTH names are recorded, not just the destination: with aliasing, several
// departments' rows land on one key, so an audit that said only
// "BECOME_PASSWORD was injected" could not answer whose credential actually ran.
type ResolvedRef struct {
	Kind   Kind
	Name   string
	As     string
	Source string
	// RowID and Owner are the secret's or key's row and its owner agency id,
	// and Origin how the run came to carry it (2.5.1 SG2.2): what secret_uses
	// records. Empty for a variable.
	RowID  string
	Owner  string
	Origin string
}

// ErrOutOfScope is returned when a binding names a row that exists but is not
// visible from the run's scope (least-privilege violation). Dispatch fails closed.
var ErrOutOfScope = errors.New("reference is not in the run's scope")

// ErrMissingReference is returned when a binding names a row that does not exist.
var ErrMissingReference = errors.New("referenced Env Vars row not found")

// ErrAmbiguousReference is returned when a bare name resolves to MORE THAN ONE
// row the run is entitled to (RA-17, Phase E): two departments in the run's agency
// snapshot each own a row of that key in that scope.
//
// There is no defensible silent pick. A run's agency snapshot is a SET — a scope
// can belong to several agencies — so whichever row an ORDER BY happened to put
// first, the run would escalate with SOMEBODY's credential and the dispatch audit
// would record an intent that never existed. Fail closed; the escape hatch is a
// per-run reference addition naming the row explicitly, or an alias (Phase A).
var ErrAmbiguousReference = errors.New("reference resolves to more than one row")

// ReferenceError is a fail-closed resolution error for a single binding. It wraps
// ErrOutOfScope or ErrMissingReference (so errors.Is still classifies it) and
// carries the reference's display name. Its Error() is PRECISE (for server logs);
// OperatorMessage is deliberately GENERIC — identical for out-of-scope and missing
// — so an operator cannot use a run as a cross-scope existence oracle (M2): the
// precise "exists only outside run scope" vs "not found" distinction defeated
// P1.7's 404-not-403 design, letting an actor probe any name one run at a time.
type ReferenceError struct {
	Ref string // the CRONOMICON_* display name (Kind.Reference(Name)), which the operator already declared
	err error  // wraps ErrOutOfScope or ErrMissingReference plus the precise detail
}

func (e *ReferenceError) Error() string { return e.err.Error() }
func (e *ReferenceError) Unwrap() error { return e.err }

// OperatorMessage returns the generic, oracle-safe message for a resolution error
// destined for an operator-visible surface (SSH run log, runner 409 body). For a
// ReferenceError it collapses out-of-scope and missing into one message naming
// only the reference the operator already declared; any other error passes through
// verbatim (those carry no cross-scope existence signal).
func OperatorMessage(err error) string {
	if re, ok := errors.AsType[*ReferenceError](err); ok {
		// RA-17: ambiguity gets its OWN operator sentence rather than collapsing into
		// "unavailable". Both are oracle-safe — neither names anything the caller did
		// not declare — but sending someone hunting for a MISSING row when the problem
		// is TWO rows is a diagnosis they cannot recover from. Which two departments
		// own it is deliberately withheld here and reported by the authoring-time
		// validator instead, where precision is already bounded by caller visibility.
		if errors.Is(re, ErrAmbiguousReference) {
			return fmt.Sprintf("reference %s is ambiguous for this run: more than one "+
				"department in this run's scope owns a row with that name — select one "+
				"explicitly as a per-run reference, or bind it under an alias", re.Ref)
		}
		return fmt.Sprintf("reference %s is unavailable for this run", re.Ref)
	}
	return err.Error()
}

// Resolver resolves a run's declared reference bindings into injectable values. It
// routes secret rows through secrets.Service.Reveal (stored OR vault, source-
// transparent), variable rows through the plaintext env_vars table, and key rows
// through sshkeys material resolution.
type Resolver struct {
	db  *sql.DB
	cfg *config.Config
	sec *secrets.Service
	log *slog.Logger
}

// KeyMaterialByID is a stored or external key's private material, by row
// (2.5.7 RK-8, a connection test's key, chosen by id rather than resolved by
// label), through the same secrets service a run's keys are read with.
func (r *Resolver) KeyMaterialByID(ctx context.Context, id string) (string, error) {
	m, found, err := sshkeys.ResolveMaterialByID(ctx, r.db, r.cfg, r.sec.Vault(), id)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("ssh credential %q not found", id)
	}
	return m, nil
}

// NewResolver builds a Resolver. sec must be the app's secrets.Service (already
// wired with a real Vault client when Vault is configured) so vault-source rows
// resolve through the same seam.
func NewResolver(database *sql.DB, cfg *config.Config, sec *secrets.Service, log *slog.Logger) *Resolver {
	if log == nil {
		log = slog.Default()
	}
	return &Resolver{db: database, cfg: cfg, sec: sec, log: log}
}

// Resolve resolves `bindings` for a run in runScope owned by an actor whose
// resolved scope grants are actorScopes (empty ⇒ unrestricted — the admin/dev
// convention shared with the execution handlers). It fails closed on the first
// out-of-scope, missing, or un-revealable binding. When the injection kill-switch
// is off it returns an empty (non-nil) Resolved so callers need no special-casing.
func (r *Resolver) Resolve(ctx context.Context, actorScopes []string, runScope string, runAgencies []string, bindings []Binding) (*Resolved, error) {
	out := &Resolved{Env: map[string]string{}}
	if !r.cfg.SecretsInjectionEnabled {
		return out, nil
	}
	// Actor-scope gate (mirrors execution_mount's scope checks): a restricted actor
	// may not run — hence inject — into a scope outside their grants. Empty
	// actorScopes ⇒ unrestricted; a global run (runScope=="") is always allowed.
	if len(actorScopes) > 0 && runScope != "" && !slices.Contains(actorScopes, runScope) {
		return nil, fmt.Errorf("%w: run scope %q not in the actor's allowed scopes", ErrOutOfScope, runScope)
	}
	// RA-Q2, and THE authoritative check: this is the only place the run's full
	// binding set exists — the job's declared bindings, its script's, the operator's
	// per-run additions and (on the runner path) the implicit connect-as key, unioned.
	// The trigger route rejects a collision inside the per-run additions, but it
	// cannot see a job binding aliased to the same key. Fail before resolving
	// anything: a run must not escalate with whichever of two credentials the map
	// write happened to reach last.
	if err := CheckAliasCollisions(bindings); err != nil {
		return nil, err
	}
	for _, b := range bindings {
		var err error
		switch b.Kind {
		case KindSecret:
			err = r.resolveSecret(ctx, runScope, runAgencies, b, out)
		case KindVar:
			err = r.resolveVar(ctx, runScope, runAgencies, b, out)
		case KindKey:
			err = r.resolveKey(ctx, runAgencies, b, out)
		default:
			err = fmt.Errorf("invalid reference kind %q", b.Kind)
		}
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (r *Resolver) resolveSecret(ctx context.Context, runScope string, runAgencies []string, b Binding, out *Resolved) error {
	id, found, err := lookupScopedID(ctx, r.db, "secrets", b.Name, runScope, runAgencies)
	if err != nil {
		return ambiguityOrErr(b, err)
	}
	if !found {
		return scopeOrMissing(ctx, r.db, "secrets", b, runScope)
	}
	val, err := r.sec.Reveal(ctx, id)
	if err != nil {
		// L3: the row lookupScopedID just found was deleted before Reveal (TOCTOU) —
		// treat it as a missing reference (fail-closed, non-oracle operator message)
		// rather than surfacing a raw reveal error.
		if errors.Is(err, secrets.ErrSecretNotFound) {
			return &ReferenceError{Ref: b.Kind.Reference(b.Name),
				err: fmt.Errorf("%w: %s %q", ErrMissingReference, b.Kind, b.Name)}
		}
		return fmt.Errorf("reveal secret %q: %w", b.Name, err)
	}
	if val == "" {
		// A TOCTOU delete now fails closed above (L3: Reveal returns ErrSecretNotFound),
		// so an empty value here is a legitimately-empty stored secret. Inject it (a
		// bare "" is harmless and NOT added to Redact — an empty redaction token would
		// corrupt masking) but flag it: an empty secret is almost always a misconfig.
		r.log.Warn("resolved secret reference is empty", "reference", b.Kind.Reference(b.Name), "scope", runScope)
	}
	// RA-5: the alias is applied HERE and nowhere earlier — the row was selected by
	// b.Name under the unchanged predicate above, and all the alias does is choose
	// the key the value lands on. Redact is keyed by VALUE, so masking follows the
	// alias for free (RA-8 fences that with a test rather than trusting it).
	//
	// RA-12: a file-mode binding takes the SAME resolved value down a different
	// delivery path — the executor writes it to a 0600 file and the reference holds
	// the path. It is deliberately NOT also placed in Env: shipping both would leave
	// the value in the environment, which is the exposure file delivery exists to
	// avoid. Redaction is unchanged either way, because it is keyed by value.
	if b.File {
		out.Files = append(out.Files, FileMaterial{Reference: b.InjectReference(), Name: b.Name, Value: val})
	} else {
		out.Env[b.InjectReference()] = val
	}
	if val != "" {
		out.Redact = append(out.Redact, val)
	}
	// Audit metadata (P1.6): record the backing source (stored|vault) so the
	// dispatch audit shows provenance. Names/source only — never the value. A
	// deleted-between-queries row (ErrNoRows) correctly keeps the "stored" default;
	// any OTHER error is logged so a mislabel isn't fully silent (matters once
	// vault-source rows exist — a transient fault must not quietly record a vault
	// secret as stored). Resolution itself is unaffected by this read.
	source, owner := "stored", ""
	if serr := r.db.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(source,''),'stored'), COALESCE(owner_agency, '') FROM secrets WHERE id = ?`, id).Scan(&source, &owner); serr != nil && !errors.Is(serr, sql.ErrNoRows) {
		r.log.Warn("audit: could not read secret source; recording as 'stored'", "reference", b.Kind.Reference(b.Name), "error", serr)
		source = "stored"
	}
	if val != "" {
		out.RedactNames = append(out.RedactNames, secrets.NamedValue{Value: val, Kind: secrets.NamedSecret, Name: b.Name, Owner: owner})
	}
	out.Refs = append(out.Refs, ResolvedRef{Kind: KindSecret, Name: b.Name, As: b.As, Source: source, RowID: id, Owner: owner, Origin: b.Origin})
	return nil
}

func (r *Resolver) resolveVar(ctx context.Context, runScope string, runAgencies []string, b Binding, out *Resolved) error {
	// Variables are plaintext and log-safe; the value comes straight from the row.
	// Resolved through lookupScoped so the AG-Q1(b) predicate is applied from ONE
	// place — an inlined copy of the query here is exactly how the agency clause
	// would come to be enforced on secrets but silently not on variables.
	id, _, found, err := lookupScoped(ctx, r.db, "env_vars", b.Name, runScope, runAgencies)
	if err != nil {
		return ambiguityOrErr(b, err)
	}
	if !found {
		return scopeOrMissing(ctx, r.db, "env_vars", b, runScope)
	}
	var value string
	if err := r.db.QueryRowContext(ctx, `SELECT value FROM env_vars WHERE id = ?`, id).Scan(&value); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// TOCTOU: the row lookupScoped just found was deleted before this read.
			// Fail closed as a missing reference, like the secret path (L3).
			return &ReferenceError{Ref: b.Kind.Reference(b.Name),
				err: fmt.Errorf("%w: %s %q", ErrMissingReference, b.Kind, b.Name)}
		}
		return fmt.Errorf("resolve variable %q: %w", b.Name, err)
	}
	out.Env[b.InjectReference()] = value // RA-6 parity: same alias rule as a secret
	// Variables are always plaintext rows in env_vars (D7 log-safe); their source
	// is "stored" for the dispatch audit. Value is never recorded.
	out.Refs = append(out.Refs, ResolvedRef{Kind: KindVar, Name: b.Name, As: b.As, Source: "stored"})
	return nil
}

func (r *Resolver) resolveKey(ctx context.Context, runAgencies []string, b Binding, out *Resolved) error {
	// AG-Q5 (Phase 3) closes the §8 hole this comment used to describe. SSH keys had
	// NO isolation at all: any job could bind any key, which was documented and
	// accepted but is a real least-privilege gap — and it made the whole model less
	// legible, not more (three entity types, three different answers).
	//
	// Keys get AGENCY membership only, not scope (AG-Q5a): the FK-based access story
	// (host record) already provides a narrowing signal, and a scope column on
	// ssh_credentials would be a bigger migration with a new UNIQUE question.
	//
	// **THIS IS A TIGHTENING.** A job binding an out-of-agency key that works today
	// stops working. The graded part — and what keeps it from being a cliff on
	// upgrade — is that an EMPTY membership set means "no agency restriction", the
	// same convention secrets and variables use. Migration 670 deliberately
	// backfills NO key membership, so nothing breaks until an operator assigns some,
	// and GET /agency-preflight (T2.12) reports exactly which bindings each
	// assignment would break, one release ahead.
	//
	// Scope is still NOT applied to keys: ssh_credentials has no scope column, so a
	// job in 'dev' binding a key its agency owns still gets it regardless of scope.
	// RA-19 (Phase E): labels are per-owner unique now, so the row must be SELECTED
	// through the owner-aware predicate — resolving by label with LIMIT 1 would pick
	// one of two departments' same-labelled keys at random, which for key material is
	// the same class of mistake as picking one of two become passwords. One predicate,
	// three tables, or the kinds drift.
	id, found, err := lookupKeyID(ctx, r.db, b.Name, runAgencies)
	if errors.Is(err, ErrAmbiguousReference) {
		return &ReferenceError{Ref: b.Kind.Reference(b.Name),
			err: fmt.Errorf("%w: key %q is owned by more than one of this run's agencies", ErrAmbiguousReference, b.Name)}
	}
	if err != nil {
		return err
	}
	if !found {
		// Same generic operator surface as an out-of-scope secret (M2): the run must
		// not become an existence oracle for key labels either. A label that exists but
		// belongs to another department and one that exists nowhere collapse here.
		return &ReferenceError{Ref: b.Kind.Reference(b.Name),
			err: fmt.Errorf("%w: key %q is not in this run's agencies", ErrOutOfScope, b.Name)}
	}
	// Pass the resolver's configured Vault client so a vault-source key credential
	// resolves through the same client as vault secrets (P2.4/D8).
	material, found, err := sshkeys.ResolveMaterialByID(ctx, r.db, r.cfg, r.sec.Vault(), id)
	if err != nil {
		return fmt.Errorf("resolve key %q: %w", b.Name, err)
	}
	if !found {
		return fmt.Errorf("%w: key %q", ErrMissingReference, b.Name)
	}
	// RA-5: Reference is the ENV KEY the delivered path is exposed under, so it
	// takes the alias. Name stays the row's own label — the agent keys its key-map
	// by it (materializeKeys → resolveKeyPath), so aliasing it would break the
	// runner's own credential lookup for a delivered key.
	out.Keys = append(out.Keys, KeyMaterial{Reference: b.InjectReference(), Name: b.Name, Material: material})
	if material != "" {
		out.Redact = append(out.Redact, material)
	}
	// D8: delivered key material IS now audited, in lockstep with delivery — a key
	// that ships to a runner must leave a dispatch-audit trail exactly like a secret.
	// Best-effort backing source (stored|vault) from ssh_credentials for provenance;
	// never the material. A legacy/fallback-resolved key with no credential row keeps
	// the "stored" default.
	source, owner := "stored", ""
	if serr := r.db.QueryRowContext(ctx,
		`SELECT COALESCE(NULLIF(source,''),'stored'), COALESCE(owner_agency, '') FROM ssh_credentials WHERE id = ?`, id).Scan(&source, &owner); serr != nil && !errors.Is(serr, sql.ErrNoRows) {
		r.log.Warn("audit: could not read key source; recording as 'stored'", "reference", b.Kind.Reference(b.Name), "error", serr)
		source = "stored"
	}
	if material != "" {
		out.RedactNames = append(out.RedactNames, secrets.NamedValue{Value: material, Kind: secrets.NamedKey, Name: b.Name, Owner: owner})
	}
	out.Refs = append(out.Refs, ResolvedRef{Kind: KindKey, Name: b.Name, As: b.As, Source: source, RowID: id, Owner: owner, Origin: b.Origin})
	return nil
}

// lookupScopedID finds the best row id in `table` for a bare key visible from
// runScope: a row whose scope is global (NULL/”) or equals runScope, preferring
// the scope-exact row over the global fallback. found=false means no in-scope row
// (the caller distinguishes missing-vs-out-of-scope via scopeOrMissing). `table`
// is always a compile-time constant, never user input.
func lookupScopedID(ctx context.Context, database *sql.DB, table, key, runScope string, runAgencies []string) (id string, found bool, err error) {
	id, _, found, err = lookupScoped(ctx, database, table, key, runScope, runAgencies)
	return id, found, err
}

// lookupScoped is THE visibility predicate for a bare Env Vars name — the single
// query dispatch resolution and the authoring-time validator (validate.go) both
// run, so the two can never drift into disagreeing about what a run can see. It
// additionally returns the WINNING row's scope ("" = global), which the validator
// reports and dispatch ignores. `table` is a compile-time constant.
//
// AG-Q1(b), Phase 3: the predicate is now BOTH clauses, agency AND scope —
//
//	(row has no agency membership OR row.agencies ∩ run.agencies ≠ ∅)
//	AND (row.scope IS NULL/'' OR row.scope = run.scope)
//
// The scope half is unchanged, so nobody loses a control they had. The agency half
// narrows only rows an operator has explicitly given membership: an EMPTY
// membership set means "no agency restriction", which is what keeps every global
// row global and what made migration 670's backfill behavior-preserving. Option
// (a) — agency-only — was rejected because it is a LOOSENING (every job in an
// agency would reach every secret in it) and because it would force
// UNIQUE(key, scope) to be reworked, a migration that can fail on real data.
//
// runAgencies is the RUN'S SNAPSHOT, never live membership (AG-Q8): a run's
// injectable set is determined by the world as it was when the run was authorized,
// so re-homing a scope mid-flight cannot change what an in-flight run can reach.
// RA-17 (Phase E) adds ONE preference tier above the scope rule, and one refusal:
//
//  1. rows whose owner_agency ∈ run.agencies   — "your department's row"
//  2. rows with no owner_agency                — today's shared/global rows
//     (a row owned by an agency NOT in the run's snapshot is already excluded by
//     the visibility clause — owner ⇒ member ⇒ filtered — and is dropped here
//     again as defence in depth, in case ownership and membership ever drift)
//     within a tier: scope-exact over global, exactly as before
//     > 1 row surviving in tier 1 ⇒ ErrAmbiguousReference, never a silent pick
//
// The tiering is applied in Go rather than as a bigger ORDER BY because the query
// must be able to SEE the ambiguity: `LIMIT 1` cannot tell "one candidate" from
// "two candidates and I picked one", and that distinction is the entire safety
// property. Every row this returns is one the old query could also have returned.
func lookupScoped(ctx context.Context, database *sql.DB, table, key, runScope string, runAgencies []string) (id, scope string, found bool, err error) {
	g := agencyid.CurrentGlobalName(ctx, database) // the built-in agency's name now (2.5.2 GR)
	// The membership table for this row type. Compile-time constant, never input.
	memberTable := "secret_agencies"
	memberCol := "secret_id"
	if table == "env_vars" {
		memberTable, memberCol = "env_var_agencies", "env_var_id"
	}
	agencyJSON := marshalNames(runAgencies, g)
	rows, qerr := database.QueryContext(ctx,
		`SELECT t.id, COALESCE(t.scope,''), `+ownerNameSQL("t")+` FROM `+table+` t
		 LEFT JOIN agencies ag ON ag.id = t.owner_agency
		 WHERE t.key = ?
		   -- a scoped row is its scope's (I2, a scope's name is unique within
		   -- an agency only): owned by the run's scope owner, or by one of the
		   -- run's agencies (a scope several share, from before 2.3, is
		   -- Global's, and its rows are its members')
		   AND (COALESCE(t.scope,'') = ''
		        OR (COALESCE(t.scope,'') = ? AND (t.owner_agency = `+agencyid.RunScopeOwnerSQL("?")+` OR `+ownerInRunSQL("t")+`)))
		   AND `+usableByRunSQL(memberTable, memberCol, "t.id")+`
		 ORDER BY (COALESCE(t.scope,'') = ?) DESC, t.id`,
		key, runScope, agencyJSON, agencyJSON, agencyJSON, agencyJSON, runScope)
	if qerr != nil {
		return "", "", false, fmt.Errorf("lookup %s %q: %w", table, key, qerr)
	}
	defer rows.Close()
	var cands []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.scope, &c.owner); err != nil {
			return "", "", false, fmt.Errorf("lookup %s %q: %w", table, key, err)
		}
		cands = append(cands, c)
	}
	if err := rows.Err(); err != nil {
		return "", "", false, fmt.Errorf("lookup %s %q: %w", table, key, err)
	}
	win, ambiguous := pickOwned(cands, runAgencies, runScope, g)
	if ambiguous {
		return "", "", false, ErrAmbiguousReference
	}
	if win == nil {
		return "", "", false, nil
	}
	return win.id, win.scope, true, nil
}

// candidate is one row surviving the visibility predicate: its id, its scope ("" =
// global) and its owning agency's NAME ("" = unowned/shared). The name rather than
// the id because a run's frozen snapshot is a set of agency NAMES — and because
// agencies can be renamed, which is why the COLUMN stores the id and this join
// resolves it fresh.
type candidate struct{ id, scope, owner string }

// pickOwned applies RA-17's tiers to the visible candidates. Returns the winner, or
// ambiguous=true when the winning tier holds more than one row at the same scope
// precedence. A nil winner with ambiguous=false means nothing resolved.
func pickOwned(cands []candidate, runAgencies []string, runScope, globalName string) (win *candidate, ambiguous bool) {
	// A row of Global's ("" here) is a run of Global's own, and no other run's
	// (§0a, IN-6). Until then it was every run's "shared" tier, under the run's
	// own agency's rows. usableByRunSQL already keeps it from another agency's
	// run; this is the same rule again, as for a drifted owner below.
	// globalName is the built-in agency's name now (2.5.2 GR: it may be renamed).
	globalRun := len(runAgencies) == 0 || slices.Contains(runAgencies, globalName)
	var owned, shared []candidate
	for _, c := range cands {
		switch {
		case c.owner == "" && globalRun:
			owned = append(owned, c)
		case c.owner == "":
			// Global's, for a run of another agency: not usable.
		case slices.Contains(runAgencies, c.owner):
			owned = append(owned, c)
		default:
			// Owned by a department this run is not in. Unreachable while ownership
			// implies membership (the write path enrolls the owner), but dropping it
			// explicitly means a drifted row can never be injected into a run whose
			// department does not own it — the failure that would matter most.
		}
	}
	tier := owned
	if len(tier) == 0 {
		tier = shared
	}
	if len(tier) == 0 {
		return nil, false
	}
	// Scope-exact beats global WITHIN the tier — the pre-Phase-E rule, unchanged.
	var exact []candidate
	for _, c := range tier {
		if runScope != "" && c.scope == runScope {
			exact = append(exact, c)
		}
	}
	if len(exact) > 0 {
		tier = exact
	}
	if len(tier) > 1 {
		return nil, true
	}
	return &tier[0], false
}

// LookupEntityID resolves a bare Env Vars name to the row DISPATCH would inject,
// under the run's scope and agency snapshot. Exported so the API's per-run attach
// gate authorizes the SAME row the injector will pick.
//
// ⚠️ This exists to kill a duplicated predicate. The attach gate used to carry its
// own hand-copied SQL "mirroring runref.lookupScoped exactly" — which is a promise
// no comment can keep, and which Phase E would have broken silently: the copy had
// no owner tier, so with two departments' rows present the gate would authorize one
// row while dispatch injected another. One function, one answer.
//
// found=false means nothing resolved. An ambiguity is returned as
// ErrAmbiguousReference so the caller can fail closed rather than authorize a row
// dispatch will refuse.
func LookupEntityID(ctx context.Context, database *sql.DB, kind Kind, name, runScope string, runAgencies []string) (id string, found bool, err error) {
	switch kind {
	case KindSecret:
		return lookupScopedID(ctx, database, "secrets", name, runScope, runAgencies)
	case KindVar:
		return lookupScopedID(ctx, database, "env_vars", name, runScope, runAgencies)
	case KindKey:
		return lookupKeyID(ctx, database, name, runAgencies)
	}
	return "", false, nil
}

// usableByRunSQL is THE visibility rule for a secret, a variable or an SSH key,
// as one SQL fragment with one bound parameter (the run's agency names, JSON):
// the row is in one of the run's agencies. A row of Global's is usable by a run
// of Global's, and by no other (§0a, IN-6: until then it was usable by every
// agency's run, LR-23; a secret two agencies need is a common Vault path).
//
// It replaced "the row has no membership rows, OR its membership intersects the
// run's" when Global became a row (migration 1220). The first arm was the shared
// tier spelled as an absence; it is a membership like any other now, and a row
// with NO membership at all — which the database no longer lets exist — matches
// nothing. Every reader goes through this function so the rule has one spelling.
func usableByRunSQL(memberTable, memberCol, idExpr string) string {
	return `EXISTS (
		SELECT 1 FROM ` + memberTable + ` m
		  JOIN agencies a ON a.id = m.agency_id
		 WHERE m.` + memberCol + ` = ` + idExpr + `
		   AND a.name IN (SELECT value FROM json_each(?)))`
}

// ownerNameSQL renders a row's owner for pickOwned: the owning agency's NAME, or
// ” for a row Global owns — the shared tier. (The tier was "owner_agency = ”"
// until migration 1220 gave Global an id; keeping ” as its spelling HERE means
// the tier logic below did not have to change with it.) The query must
// LEFT JOIN agencies AS ag on the owner.
//
// An owner that names no agency — the agency is gone and the row is not — is
// NOT the shared tier. It renders as danglingOwner, which is no run's agency, so
// pickOwned drops the row: nobody's secret is nobody's to use, where reading it
// as Global's would hand a deleted department's secret to every agency.
func ownerNameSQL(alias string) string {
	return `CASE WHEN ` + alias + `.owner_agency = '` + agencyid.Global + `' THEN ''
	             ELSE COALESCE(ag.name, '` + danglingOwner + `') END`
}

// ownerInRunSQL is "the row's OWNER is one of the run's agencies" (one bound
// parameter, the run's agency names as JSON): pickOwned's rule for a caller
// that asks of one row by id or label. A row Global owns whose membership
// shares it into an agency is Global's, and usable by Global's runs only
// (§0a, IN-6; found by the review of I1: these two checks said yes).
func ownerInRunSQL(alias string) string {
	return `COALESCE((SELECT name FROM agencies WHERE id = ` + alias + `.owner_agency), '') IN (SELECT value FROM json_each(?))`
}

// danglingOwner cannot be an agency's name: names are trimmed on write and this
// begins with a space.
const danglingOwner = " (no such agency)"

// marshalNames renders an agency set for the json_each parameter above. Always a
// well-formed array — an empty run set is the built-in agency's (a run with no
// snapshot is: the trigger runs_born_global), and matches only its rows, by
// globalName, its name now (2.5.2 GR).
func marshalNames(names []string, globalName string) string {
	if len(names) == 0 {
		b, _ := json.Marshal([]string{globalName})
		return string(b)
	}
	b, err := json.Marshal(names)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// ambiguityOrErr wraps RA-17's ambiguity in a ReferenceError so it reaches the
// operator through OperatorMessage's own ambiguity sentence, and passes anything
// else (a real DB fault) through untouched — a query failure must not be dressed up
// as a resolution verdict.
func ambiguityOrErr(b Binding, err error) error {
	if errors.Is(err, ErrAmbiguousReference) {
		return &ReferenceError{Ref: b.Kind.Reference(b.Name),
			err: fmt.Errorf("%w: %s %q is owned by more than one of this run's agencies", ErrAmbiguousReference, b.Kind, b.Name)}
	}
	return err
}

// scopeOrMissing produces the precise fail-closed error when lookupScopedID found
// no in-scope row: ErrOutOfScope if a row with that key exists in some OTHER
// scope, ErrMissingReference if the key exists nowhere. `table` is a compile-time
// constant.
func scopeOrMissing(ctx context.Context, database *sql.DB, table string, b Binding, runScope string) error {
	var n int
	if err := database.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM `+table+` WHERE key = ?`, b.Name).Scan(&n); err != nil {
		// A failed count must not masquerade as "missing" — surface it so dispatch
		// fails on the real cause rather than a misleading not-found.
		return fmt.Errorf("classify %s %q: %w", table, b.Name, err)
	} else if n > 0 {
		// Precise for logs; ReferenceError.OperatorMessage collapses it with the
		// missing case so the operator surface is a non-oracle (M2).
		return &ReferenceError{Ref: b.Kind.Reference(b.Name),
			err: fmt.Errorf("%w: %s %q exists only outside run scope %q", ErrOutOfScope, b.Kind, b.Name, runScope)}
	}
	return &ReferenceError{Ref: b.Kind.Reference(b.Name),
		err: fmt.Errorf("%w: %s %q", ErrMissingReference, b.Kind, b.Name)}
}

// keyInAgencies applies the AG-Q5 clause to an SSH-key label: reachable when the
// credential has NO agency membership (unrestricted — the state migration 670
// leaves every existing key in) or when its membership intersects the run's
// snapshot. A label with no credential row at all returns true so the caller's
// existing not-found path produces the missing-reference error rather than this
// one — the two are different facts and collapse to the same operator message
// anyway.
// lookupKeyID is the KEY half of THE predicate (RA-19): the AG-Q5 membership clause,
// plus RA-17's owned-beats-shared tier and its fail-closed ambiguity, applied to an
// SSH-credential label.
//
// Labels carry no scope dimension, so per-owner uniqueness here is (label, owner) and
// there is no scope tiebreak — which makes the ambiguity slightly EASIER to hit than
// for secrets: two departments in a run's snapshot owning `deploy_key` collide
// outright, with no scope to separate them.
//
// found=false covers both "no such label" and "exists, but belongs to a department
// this run is not in": the two are different facts that must collapse to one operator
// message (M2), and the caller does exactly that.
func lookupKeyID(ctx context.Context, database *sql.DB, label string, runAgencies []string) (id string, found bool, err error) {
	return LookupKeyIDIn(ctx, database, label, runAgencies)
}

// KeyQuerier is what LookupKeyIDIn reads through: a *sql.DB or a *sql.Tx.
type KeyQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// LookupKeyIDIn is lookupKeyID read through q, so a caller holding a write
// transaction asks the resolver's own question of what that transaction sees
// (2.7.1 SR: a key's rename moves exactly the references that resolve to it).
func LookupKeyIDIn(ctx context.Context, q KeyQuerier, label string, runAgencies []string) (id string, found bool, err error) {
	g := agencyid.CurrentGlobalName(ctx, q) // the built-in agency's name now (2.5.2 GR)
	rows, qerr := q.QueryContext(ctx, `
		SELECT c.id, `+ownerNameSQL("c")+`
		FROM ssh_credentials c
		LEFT JOIN agencies ag ON ag.id = c.owner_agency
		WHERE c.label = ?
		  AND `+usableByRunSQL("ssh_credential_agencies", "credential_id", "c.id")+`
		ORDER BY c.id`, label, marshalNames(runAgencies, g))
	if qerr != nil {
		return "", false, fmt.Errorf("resolve key agencies %q: %w", label, qerr)
	}
	defer rows.Close()
	var cands []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.owner); err != nil {
			return "", false, fmt.Errorf("resolve key agencies %q: %w", label, err)
		}
		cands = append(cands, c)
	}
	if err := rows.Err(); err != nil {
		return "", false, fmt.Errorf("resolve key agencies %q: %w", label, err)
	}
	// runScope "" — keys have no scope axis, so the scope tiebreak is a no-op here
	// and the tier decides alone.
	win, ambiguous := pickOwned(cands, runAgencies, "", g)
	if ambiguous {
		return "", false, ErrAmbiguousReference
	}
	if win == nil {
		return "", false, nil
	}
	return win.id, true, nil
}

// KeyIDUsable reports whether a run in the given agencies may use the SSH
// credential with this id: the key belongs to no agency (it is shared), or to
// one of the run's. It is lookupKeyID's membership clause for a caller that
// already holds an id — a host record names its key by id, and an id says
// nothing about whose key it is.
//
// A credential id that matches no row reports false: there is nothing to use.
func KeyIDUsable(ctx context.Context, database *sql.DB, credentialID string, runAgencies []string) (bool, error) {
	g := agencyid.CurrentGlobalName(ctx, database) // the built-in agency's name now (2.5.2 GR)
	var n int
	err := database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM ssh_credentials c
		WHERE c.id = ?
		  AND `+usableByRunSQL("ssh_credential_agencies", "credential_id", "c.id")+`
		  AND `+ownerInRunSQL("c"),
		credentialID, marshalNames(runAgencies, g), marshalNames(runAgencies, g)).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("resolve key agencies %q: %w", credentialID, err)
	}
	return n > 0, nil
}

func keyInAgencies(ctx context.Context, database *sql.DB, label string, runAgencies []string) (bool, error) {
	g := agencyid.CurrentGlobalName(ctx, database) // the built-in agency's name now (2.5.2 GR)
	var hit int
	err := database.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM ssh_credentials c
		WHERE c.label = ?
		  AND `+usableByRunSQL("ssh_credential_agencies", "credential_id", "c.id")+`
		  AND `+ownerInRunSQL("c"),
		label, marshalNames(runAgencies, g), marshalNames(runAgencies, g)).Scan(&hit)
	if err != nil {
		return false, fmt.Errorf("resolve key agencies %q: %w", label, err)
	}
	return hit > 0, nil
}
