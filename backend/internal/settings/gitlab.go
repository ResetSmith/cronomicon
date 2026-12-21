package settings

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/config"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/repoid"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// Sentinel errors for webhook-secret rotation, so the handler can map them to
// the right HTTP status instead of string-matching error text.
var (
	// ErrGitlabUnreachable → 503: GitLab could not be reached/answered; the
	// secret was NOT rotated (per the spec's 503 semantics).
	ErrGitlabUnreachable = errors.New("gitlab unreachable")
	// ErrRotateNotConfigured → 422: rotation with updateGitlab=true needs a
	// repo URL and PAT.
	ErrRotateNotConfigured = errors.New("rotation not configured")
	// ErrWebhookSecretEnvPinned → 409: CRONOMICON_GITLAB_WEBHOOK_SECRET is set, so
	// webhook validation only accepts the env value — rotating the DB secret
	// (and updating the GitLab hook) would break every webhook delivery.
	ErrWebhookSecretEnvPinned = errors.New("webhook secret is pinned by CRONOMICON_GITLAB_WEBHOOK_SECRET; unset it to rotate via the API")
	// ErrRepoNotFound: no repository has that id. Global's always exists
	// (migration 1310 writes its row on every installation), so this is only
	// ever an agency's repository that was never connected or has been
	// disconnected.
	ErrRepoNotFound = errors.New("no such repository")
)

// Every function in this file takes the id of the repository it means (2.4.0,
// GR-1): a row of git_repos, where until migration 1310 there was the one row
// of gitlab_config. The routes that existed before 2.4.0 pass repoid.Global.
//
// The CRONOMICON_GITLAB_* environment overrides were scalar, so they applied
// to Global's repository and to no other (GR-21). The built-in agency has no
// repository since 2.5.3 (CA-6), so they apply to nothing (question 207): a
// set one is named at start and in a notice (EnvSettingsIgnored). These answer
// "" for every repository and are kept so the readers stay one shape.

func envURL(*config.Config, string) string { return "" }

func envToken(string) string { return "" }

// EnvWebhookSecret is the webhook secret pinned by the environment for this
// repository: none since 2.5.3 (CRONOMICON_GITLAB_WEBHOOK_SECRET pinned
// Global's).
func EnvWebhookSecret(string) string { return "" }

// EnvBranch is the branch pinned by the environment for this repository: none
// since 2.5.3 (CRONOMICON_GITLAB_WRITE_BRANCH pinned Global's).
func EnvBranch(*config.Config, string) string { return "" }

// EnvSettingsIgnored names the environment settings that are set and that
// 2.5.3 no longer reads (question 207): the four CRONOMICON_GITLAB_* that
// configured Global's repository, and CRONOMICON_RUNNER_BOOTSTRAP_TOKEN, which
// enrolled agents as Global's. Sorted; empty when none is set.
func EnvSettingsIgnored(appCfg *config.Config) []string {
	var out []string
	if appCfg != nil {
		if appCfg.RunnerBootstrapToken != "" {
			out = append(out, "CRONOMICON_RUNNER_BOOTSTRAP_TOKEN")
		}
		if appCfg.WebhookSecret != "" {
			out = append(out, "CRONOMICON_GITLAB_WEBHOOK_SECRET")
		}
		if appCfg.GitLabWriteBranch != "" {
			out = append(out, "CRONOMICON_GITLAB_WRITE_BRANCH")
		}
	}
	// Read here and nowhere else: no field of config.Config holds them.
	for _, name := range []string{"CRONOMICON_GITLAB_BASE_URL", "CRONOMICON_GITLAB_TOKEN"} {
		if os.Getenv(name) != "" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

type GitlabConfig struct {
	Pat                   string        `json:"pat,omitempty"`
	PatSet                bool          `json:"patSet"`
	WriteBranch           string        `json:"writeBranch"`
	RepoUrl               string        `json:"repoUrl"`
	// Kind is whose the repository is, "gitlab" or "github" (2.6.1 HO-17,
	// question 298): it decides the webhook route that takes its deliveries,
	// whether a rotation updates the hook at GitLab, and its file links. A
	// write that leaves it out keeps the stored kind, or on a repository's
	// first write takes the one its address names (RepoKindFromURL).
	//
	// (botName and botEmail were who a publish committed as. Nothing commits
	// since 2.6.0, and 2.6.1 dropped them: a write that sends them has the
	// keys ignored, question 293.)
	Kind                  string        `json:"kind"`
	TokenExpiryNotifyDays int           `json:"tokenExpiryNotifyDays"`
	WebhookEnabled        bool          `json:"webhookEnabled"`
	WebhookEvents         WebhookEvents `json:"webhookEvents"`
	// WebhookSecretEnvPinned is read-only (LB7): true when the webhook secret is
	// pinned by the CRONOMICON_GITLAB_WEBHOOK_SECRET env var, in which case API/UI
	// rotation is rejected (ErrWebhookSecretEnvPinned). Set on read; ignored on write.
	WebhookSecretEnvPinned bool   `json:"webhookSecretEnvPinned"`
	// WebhookSecretSet is read-only (2.6.1): whether the repository has a
	// webhook secret. Connecting a repository makes none, and until one is
	// made (Rotate secret) every delivery to its webhook is refused; the
	// repository's form says so. Set on read; ignored on write.
	WebhookSecretSet bool `json:"webhookSecretSet"`
	LastModifiedBy         string `json:"lastModifiedBy,omitempty"`
	LastModifiedAt         string `json:"lastModifiedAt,omitempty"`
}

type WebhookEvents struct {
	Push bool `json:"push"`
	Mr   bool `json:"mr"`
	Tag  bool `json:"tag"`
}

// WebhookPolicy is the delivery half of the GitLab webhook settings, read on the
// unauthenticated webhook path (F2-3). It is deliberately NOT GetGitlabConfig:
// that one decrypts the PAT, applies env overrides and needs *config.Config,
// none of which a delivery decision should depend on — and the webhook handler
// must not fail because a PAT will not decrypt.
type WebhookPolicy struct {
	Enabled bool
	Events  WebhookEvents
}

// Accepts reports whether a delivery of the given X-Gitlab-Event should trigger
// a sync. An EMPTY header means yes (subject to the push flag): GitLab always
// sends one, so a bare POST is our own tooling or a curl smoke-test, and today
// that syncs. An event we have no flag for — Issue Hook, Pipeline Hook, a
// wildcard hook someone pointed at us — is ignored rather than resynced: the
// three flags enumerate what this integration reacts to.
func (p WebhookPolicy) Accepts(event string) bool {
	switch event {
	case "", "Push Hook":
		return p.Events.Push
	case "Tag Push Hook":
		return p.Events.Tag
	case "Merge Request Hook":
		return p.Events.Mr
	default:
		return false
	}
}

// GetWebhookPolicy reads the four webhook columns of a repository's row.
//
// It FAILS OPEN — no row, no table, any read error → enabled with every event
// on. That is not laziness about errors: these flags were stored but never read
// until F2-3, so every install's *effective* policy has always been "on", and a
// transient DB error must not be the thing that silently stops a repo syncing.
// Migration 730 back-filled existing rows to that same effective policy, and
// since 1310 the columns default to on, so a row written without naming them
// (the first rotation of a webhook secret) no longer turns the webhook off.
func GetWebhookPolicy(ctx context.Context, database *sql.DB, repoID string) WebhookPolicy {
	open := WebhookPolicy{Enabled: true, Events: WebhookEvents{Push: true, Mr: true, Tag: true}}

	var enabled, push, mr, tag sql.NullInt64
	err := database.QueryRowContext(ctx, `
		SELECT webhook_enabled, webhook_events_push, webhook_events_mr, webhook_events_tag
		FROM git_repos WHERE id=?`, repoID).Scan(&enabled, &push, &mr, &tag)
	if err != nil {
		return open
	}
	return WebhookPolicy{
		Enabled: enabled.Int64 == 1,
		Events: WebhookEvents{
			Push: push.Int64 == 1,
			Mr:   mr.Int64 == 1,
			Tag:  tag.Int64 == 1,
		},
	}
}

// maskPrefix is what every masked secret begins with.
const maskPrefix = "••••"

func maskSecret(val string) string {
	if val == "" {
		return ""
	}
	if len(val) <= 4 {
		return maskPrefix
	}
	return maskPrefix + val[len(val)-4:]
}

// isMaskedSecret reports whether a value handed to a write AS a secret is in
// fact a mask: what a read returned in the secret's place (maskSecret), sent
// back by a form that kept what it was given. A write treats it as it treats
// an empty value, "keep the stored one".
//
// Until 2.4.0 a write encrypted whatever non-empty value it was handed. The
// settings form holds the masked token the read returned and sends the whole
// form back, so saving it without typing a new token replaced the stored token
// with its own mask, and nothing showed it: the mask of the mask is the mask.
// The API's contract was always "omit the field to keep the stored value"; this
// makes the server hold to it against a client that does not.
//
// The test is the prefix, not equality with the stored secret's mask: a mask of
// a token set by the environment, or of a token since rotated, is no more a
// token than the current one's is. No real token begins with four bullets.
func isMaskedSecret(val string) bool {
	return strings.HasPrefix(val, maskPrefix)
}

// GetGitlabConfig reads a repository's connection. Global's reads as the
// defaults when it has no row; any other repository without a row is
// ErrRepoNotFound.
func GetGitlabConfig(ctx context.Context, database *sql.DB, appCfg *config.Config, repoID string) (*GitlabConfig, error) {
	row := database.QueryRowContext(ctx, `
		SELECT token_enc, branch, url, kind, token_expiry_notify_days,
		       webhook_enabled, webhook_events_push, webhook_events_mr, webhook_events_tag,
		       last_modified_by, last_modified_at, COALESCE(webhook_secret_enc, '') <> ''
		FROM git_repos WHERE id=?`, repoID)
	var patEnc, writeBranch, repoUrl, kind, lastModBy, lastModAt sql.NullString
	var secretSet bool
	var tokenExpiryNotifyDays, webhookEnabled, push, mr, tag sql.NullInt64

	var dbExists = true
	if err := row.Scan(&patEnc, &writeBranch, &repoUrl, &kind, &tokenExpiryNotifyDays,
		&webhookEnabled, &push, &mr, &tag, &lastModBy, &lastModAt, &secretSet); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("read git_repos: %w", err)
		}
		if repoID != repoid.Global {
			return nil, ErrRepoNotFound
		}
		dbExists = false
	}

	cfg := &GitlabConfig{
		WriteBranch:           "main",
		Kind:                  RepoKindGitLab,
		TokenExpiryNotifyDays: 7,
	}

	if dbExists {
		cfg.WriteBranch = kvStrOr(writeBranch.String, "main")
		cfg.RepoUrl = repoUrl.String
		cfg.Kind = kvStrOr(kind.String, RepoKindGitLab)
		cfg.TokenExpiryNotifyDays = int(tokenExpiryNotifyDays.Int64)
		cfg.WebhookEnabled = webhookEnabled.Int64 == 1
		cfg.WebhookEvents = WebhookEvents{
			Push: push.Int64 == 1,
			Mr:   mr.Int64 == 1,
			Tag:  tag.Int64 == 1,
		}
		cfg.LastModifiedBy = lastModBy.String
		cfg.LastModifiedAt = lastModAt.String

		if patEnc.Valid && patEnc.String != "" {
			cfg.PatSet = true
			decrypted, err := secrets.DecryptSetting(appCfg, secrets.SettingsBinding(secrets.LabelGitToken, repoID), patEnc.String)
			if err == nil {
				cfg.Pat = maskSecret(decrypted)
			}
		}
	}

	// Apply environment overrides if set (E.3). Global's repository only (GR-21).
	if u := envURL(appCfg, repoID); u != "" {
		cfg.RepoUrl = u
	}
	if tok := envToken(repoID); tok != "" {
		cfg.PatSet = true
		cfg.Pat = maskSecret(tok)
	}

	// LB7: surface whether the webhook secret is env-pinned so the UI can disable
	// rotation (which would otherwise 409 with ErrWebhookSecretEnvPinned).
	cfg.WebhookSecretEnvPinned = EnvWebhookSecret(repoID) != ""
	cfg.WebhookSecretSet = secretSet || cfg.WebhookSecretEnvPinned

	return cfg, nil
}

// UpdateGitlabConfig writes a repository's connection. It does not CREATE a
// repository: one other than Global's that has no row is ErrRepoNotFound
// (connecting a repository is a route of its own, Phase R6). Global's row is
// written if it is somehow missing.
func UpdateGitlabConfig(ctx context.Context, database *sql.DB, appCfg *config.Config, repoID string, inp GitlabConfig, actor string) (*GitlabConfig, error) {
	now := timetext.Now()

	var patEnc *string
	if inp.Pat != "" && !isMaskedSecret(inp.Pat) {
		token, err := secrets.EncryptSetting(appCfg, secrets.SettingsBinding(secrets.LabelGitToken, repoID), inp.Pat)
		if err != nil {
			return nil, fmt.Errorf("encrypt PAT: %w", err)
		}
		patEnc = &token
	} else {
		var existing sql.NullString
		err := database.QueryRowContext(ctx, `SELECT token_enc FROM git_repos WHERE id=?`, repoID).Scan(&existing)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("read existing pat: %w", err)
		}
		if existing.Valid && existing.String != "" {
			patEnc = &existing.String
		}
	}

	// The kind: as sent, else as stored, else as the address names it.
	inp.Kind = strings.TrimSpace(inp.Kind)
	if inp.Kind == "" {
		var stored sql.NullString
		if err := database.QueryRowContext(ctx, `SELECT kind FROM git_repos WHERE id=?`, repoID).Scan(&stored); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("read the repository's kind: %w", err)
		}
		inp.Kind = stored.String
		if inp.Kind == "" {
			inp.Kind = RepoKindFromURL(inp.RepoUrl)
		}
	}
	if !ValidRepoKind(inp.Kind) {
		return nil, fmt.Errorf("%w: kind must be %q or %q", ErrValidation, RepoKindGitLab, RepoKindGitHub)
	}

	webhookEnabledVal := 0
	if inp.WebhookEnabled {
		webhookEnabledVal = 1
	}
	pushVal := 0
	if inp.WebhookEvents.Push {
		pushVal = 1
	}
	mrVal := 0
	if inp.WebhookEvents.Mr {
		mrVal = 1
	}
	tagVal := 0
	if inp.WebhookEvents.Tag {
		tagVal = 1
	}

	res, err := database.ExecContext(ctx, `
		UPDATE git_repos SET
		  token_enc=?, branch=?, url=?, kind=?, token_expiry_notify_days=?,
		  webhook_enabled=?, webhook_events_push=?, webhook_events_mr=?, webhook_events_tag=?,
		  last_modified_by=?, last_modified_at=?
		WHERE id=?`,
		patEnc, inp.WriteBranch, inp.RepoUrl, inp.Kind, inp.TokenExpiryNotifyDays,
		webhookEnabledVal, pushVal, mrVal, tagVal, actor, now, repoID,
	)
	if err != nil {
		return nil, fmt.Errorf("update git_repos: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Global's row was made again here when it was missing, until 2.5.3:
		// the built-in agency has no repository now (CA-6).
		return nil, ErrRepoNotFound
	}

	secrets.RedactionSourceChanged() // AM-4b
	// The repository's agency's row, naming the repository (D8): the same row
	// is written for an agency's repository and Global's.
	_ = WriteChangeLog(ctx, database, RowAgency(ctx, database, "git_repos", "agency_id", repoID), actor,
		"Settings", "updated", "GitLab Connection", "repository "+repoID)
	return GetGitlabConfig(ctx, database, appCfg, repoID)
}

// RotateWebhookSecret rotates a repository's webhook secret.
func RotateWebhookSecret(ctx context.Context, database *sql.DB, appCfg *config.Config, repoID string, updateGitlab bool, overlapMinutes int, actor string) (string, bool, time.Time, error) {
	// Rotation is meaningless while the env override pins validation to a
	// single value — and worse, updating the GitLab hook to the new secret
	// would break every webhook delivery.
	if EnvWebhookSecret(repoID) != "" {
		return "", false, time.Time{}, ErrWebhookSecretEnvPinned
	}

	newSecretBytes := make([]byte, 32)
	if _, err := rand.Read(newSecretBytes); err != nil {
		return "", false, time.Time{}, fmt.Errorf("generate random webhook secret: %w", err)
	}
	newSecret := hex.EncodeToString(newSecretBytes)

	newSecretEnc, err := secrets.EncryptSetting(appCfg, secrets.SettingsBinding(secrets.LabelGitWebhookSecret, repoID), newSecret)
	if err != nil {
		return "", false, time.Time{}, fmt.Errorf("encrypt webhook secret: %w", err)
	}

	var currentEnc, kind sql.NullString
	err = database.QueryRowContext(ctx, `SELECT webhook_secret_enc, kind FROM git_repos WHERE id=?`, repoID).Scan(&currentEnc, &kind)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", false, time.Time{}, fmt.Errorf("read current webhook secret: %w", err)
	}
	if errors.Is(err, sql.ErrNoRows) && repoID != repoid.Global {
		return "", false, time.Time{}, ErrRepoNotFound
	}
	// A GitHub repository's hook is never updated from here (2.6.1 HO-17): the
	// API below is GitLab's, and GitHub's form takes the secret as typed. The
	// new secret is answered once, for the person to type it there.
	if kind.String == RepoKindGitHub {
		updateGitlab = false
	}

	overlapUntil := time.Now().UTC().Add(time.Duration(overlapMinutes) * time.Minute)
	overlapUntilStr := overlapUntil.Format(time.RFC3339)

	var prevEnc *string
	if currentEnc.Valid && currentEnc.String != "" {
		prevEnc = &currentEnc.String
	}

	gitlabUpdated := false
	if updateGitlab {
		gitlabCfg, err := GetGitlabConfig(ctx, database, appCfg, repoID)
		if err != nil {
			return "", false, time.Time{}, fmt.Errorf("get gitlab config: %w", err)
		}

		if gitlabCfg.RepoUrl == "" {
			return "", false, time.Time{}, fmt.Errorf("%w: repo URL not set", ErrRotateNotConfigured)
		}
		// GR-10: the hook is updated by a request to the repository's host,
		// carrying the repository's token. An agency's repository's host is
		// held to the allowed list here as at every sync.
		if err := CheckRepoURL(ctx, database, repoID, gitlabCfg.RepoUrl); err != nil {
			return "", false, time.Time{}, err
		}

		var pat string
		if tok := envToken(repoID); tok != "" {
			pat = tok
		} else if gitlabCfg.PatSet {
			var patEnc sql.NullString
			if err := database.QueryRowContext(ctx, `SELECT token_enc FROM git_repos WHERE id=?`, repoID).Scan(&patEnc); err == nil && patEnc.Valid {
				decrypted, err := secrets.DecryptSetting(appCfg, secrets.SettingsBinding(secrets.LabelGitToken, repoID), patEnc.String)
				if err == nil {
					pat = decrypted
				}
			}
		}

		if pat == "" {
			return "", false, time.Time{}, fmt.Errorf("%w: PAT not set", ErrRotateNotConfigured)
		}

		baseURL, projectPath, err := parseGitLabProjectPath(gitlabCfg.RepoUrl)
		if err != nil {
			return "", false, time.Time{}, fmt.Errorf("parse gitlab project path: %w", err)
		}

		reqURL := fmt.Sprintf("%s/api/v4/projects/%s/hooks", baseURL, projectPath)
		client := &http.Client{
			Timeout: 10 * time.Second,
			// SU-8: refuse redirects. Go's stdlib does NOT strip the custom
			// Private-Token header on a cross-host redirect, so following one to an
			// attacker host would leak the PAT. The GitLab REST API needs no redirect
			// here; this covers both the GET below and the PUT that follows.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			// SU-7: guard egress (SSRF) on the operator-configured GitLab host.
			Transport: httpx.SafeTransport(nil, httpx.EgressPolicy{
				AllowPrivate: appCfg.OutboundAllowPrivate, AllowLoopback: appCfg.OutboundAllowLoopback,
			}),
		}
		req, err := http.NewRequestWithContext(ctx, "GET", reqURL, nil)
		if err != nil {
			return "", false, time.Time{}, err
		}
		req.Header.Set("Private-Token", pat)

		resp, err := client.Do(req)
		if err != nil {
			return "", false, time.Time{}, fmt.Errorf("%w: %v", ErrGitlabUnreachable, err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			return "", false, time.Time{}, fmt.Errorf("%w: api returned status %d", ErrGitlabUnreachable, resp.StatusCode)
		}

		var hooks []struct {
			ID  int    `json:"id"`
			URL string `json:"url"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&hooks); err != nil {
			return "", false, time.Time{}, fmt.Errorf("parse gitlab hooks response: %w", err)
		}

		var hookID int
		for _, h := range hooks {
			if isWebhookURLOf(h.URL, repoID) {
				hookID = h.ID
				break
			}
		}

		if hookID != 0 {
			updateURL := fmt.Sprintf("%s/api/v4/projects/%s/hooks/%d", baseURL, projectPath, hookID)
			body := map[string]string{"token": newSecret}
			bodyBytes, _ := json.Marshal(body)
			putReq, err := http.NewRequestWithContext(ctx, "PUT", updateURL, strings.NewReader(string(bodyBytes)))
			if err != nil {
				return "", false, time.Time{}, err
			}
			putReq.Header.Set("Private-Token", pat)
			putReq.Header.Set("Content-Type", "application/json")

			putResp, err := client.Do(putReq)
			if err != nil {
				return "", false, time.Time{}, fmt.Errorf("%w: update hook failed: %v", ErrGitlabUnreachable, err)
			}
			putResp.Body.Close()

			if putResp.StatusCode == http.StatusOK {
				gitlabUpdated = true
			}
		}
	}

	nowTime := timetext.Now()
	// The three secret columns and nothing else. This was an upsert that, on an
	// installation with no row yet (configured by environment alone), created
	// the row with the webhook flags at their column default, then 0: the first
	// rotation turned the webhook off. Global's row exists on every installation
	// since 1310, and the flags default to on.
	res, err := database.ExecContext(ctx, `
		UPDATE git_repos SET
		  webhook_secret_enc=?, webhook_secret_prev_enc=?, webhook_overlap_until=?,
		  last_modified_by=?, last_modified_at=?
		WHERE id=?`,
		newSecretEnc, prevEnc, overlapUntilStr, actor, nowTime, repoID,
	)
	if err != nil {
		return "", false, time.Time{}, fmt.Errorf("save rotated webhook secret: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if repoID != repoid.Global {
			return "", false, time.Time{}, ErrRepoNotFound
		}
		if _, err := database.ExecContext(ctx, `
			INSERT INTO git_repos
			  (id, agency_id, webhook_secret_enc, webhook_secret_prev_enc, webhook_overlap_until,
			   created_by, created_at, last_modified_by, last_modified_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			repoid.Global, agencyid.Global, newSecretEnc, prevEnc, overlapUntilStr, actor, nowTime, actor, nowTime,
		); err != nil {
			return "", false, time.Time{}, fmt.Errorf("save rotated webhook secret: %w", err)
		}
	}

	secrets.RedactionSourceChanged() // AM-4b
	_ = WriteChangeLog(ctx, database, RowAgency(ctx, database, "git_repos", "agency_id", repoID), actor,
		"Settings", "rotated", "GitLab Webhook Secret", "repository "+repoID)
	return newSecret, gitlabUpdated, overlapUntil, nil
}

// ResolveRepoRuntime returns the effective URL and token of a repository, for
// its sync service and a checkout's manifest: its row's. Until 2.5.3 the
// environment (CRONOMICON_GITLAB_BASE_URL / CRONOMICON_GITLAB_TOKEN) won for
// Global's; nothing reads it now (question 207). A repository with no row is
// not an error (it resolves to nothing); a query that failed is, and a caller
// must not take "could not read" for "not configured".
// (ResolveGitlabRuntime, which dropped the error, went in 2.4.2.)
func ResolveRepoRuntime(ctx context.Context, database *sql.DB, appCfg *config.Config, repoID string) (repoURL, pat string, err error) {
	repoURL = envURL(appCfg, repoID)
	pat = envToken(repoID)
	if repoURL != "" && pat != "" {
		return repoURL, pat, nil
	}

	row := database.QueryRowContext(ctx, `SELECT url, token_enc FROM git_repos WHERE id=?`, repoID)
	var dbRepoURL, patEnc sql.NullString
	if err := row.Scan(&dbRepoURL, &patEnc); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return repoURL, pat, nil
		}
		return repoURL, pat, fmt.Errorf("read the repository's connection: %w", err)
	}
	if repoURL == "" {
		repoURL = dbRepoURL.String
	}
	if pat == "" && patEnc.Valid && patEnc.String != "" {
		if decrypted, err := secrets.DecryptSetting(appCfg, secrets.SettingsBinding(secrets.LabelGitToken, repoID), patEnc.String); err == nil {
			pat = decrypted
		}
	}
	return repoURL, pat, nil
}

// isWebhookURLOf reports whether a hook's URL is this repository's webhook
// route (GR-20): /api/v1/webhooks/gitlab/<repo id>, and for Global's also the
// route with no id, which is the one every hook installed before 2.4.0 has.
func isWebhookURLOf(hookURL, repoID string) bool {
	const route = "/api/v1/webhooks/gitlab"
	u := strings.TrimSuffix(hookURL, "/")
	if strings.HasSuffix(u, route+"/"+repoID) {
		return true
	}
	return repoID == repoid.Global && strings.HasSuffix(u, route)
}

func parseGitLabProjectPath(repoURL string) (baseURL, projectPath string, err error) {
	repoURL = strings.TrimSuffix(repoURL, ".git")
	u, err := url.Parse(repoURL)
	if err != nil {
		return "", "", err
	}
	baseURL = fmt.Sprintf("%s://%s", u.Scheme, u.Host)
	path := strings.Trim(u.Path, "/")
	projectPath = url.QueryEscape(path)
	return baseURL, projectPath, nil
}
