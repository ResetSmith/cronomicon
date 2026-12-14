package gitlab

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/metrics"
	"github.com/ResetSmith/cronomicon/internal/repoid"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/sortparam"
)

// Handlers exposes http.HandlerFunc methods for each route. It answers either
// from one fixed Service, or from a Registry that it asks at every request,
// because a repository's Service is replaced whenever its connection is
// written (GR-11) and a handler that kept the one it was built with would go on
// syncing with the old URL and token.
type Handlers struct {
	svc *Service
	reg *Registry
}

// NewRegistryHandlers creates handler wrappers that ask the registry.
func NewRegistryHandlers(reg *Registry) *Handlers {
	return &Handlers{reg: reg}
}

// serviceOf is the running Service of one repository, or nil when it has none.
// It writes nothing. (Handlers built around one fixed Service answer for that
// Service's repository and for no other.)
func (h *Handlers) serviceOf(repoID string) *Service {
	if h.reg != nil {
		return h.reg.Service(repoID)
	}
	if h.svc != nil && h.svc.repo() == repoID {
		return h.svc
	}
	return nil
}

// ──────────────────────────────────────────────────────────────────────────────
// GET /api/v1/git/sync — sync status
// ──────────────────────────────────────────────────────────────────────────────

// repoService is the running Service of a repository the caller has already
// been found to have a right to, or nil with 503 written: the server is
// shutting down, or the repository was disconnected a moment ago.
func (h *Handlers) repoService(w http.ResponseWriter, repoID string) *Service {
	svc := h.serviceOf(repoID)
	if svc == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable",
			"the repository's sync service is not running; try again in a moment")
	}
	return svc
}

// GetSyncStatusOf is GetSyncStatus for a named repository (GR-9). The caller
// decides who may ask.
func (h *Handlers) GetSyncStatusOf(repoID string, w http.ResponseWriter, r *http.Request) {
	svc := h.repoService(w, repoID)
	if svc == nil {
		return
	}
	state, err := svc.GetSyncState(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"lastSHA":      state.LastSHA,
		"lastSyncedAt": state.LastSyncedAt,
		"lastStatus":   state.LastStatus,
	})
}

// ──────────────────────────────────────────────────────────────────────────────
// POST /api/v1/git/sync — trigger resync
// ──────────────────────────────────────────────────────────────────────────────

// PostSyncOf starts a sync of a named repository.
func (h *Handlers) PostSyncOf(repoID string, w http.ResponseWriter, r *http.Request) {
	svc := h.repoService(w, repoID)
	if svc == nil {
		return
	}
	startedAt := time.Now().UTC()
	svc.TriggerSync(r.Context(), "manual")
	writeJSON(w, http.StatusAccepted, map[string]any{
		"startedAt": startedAt.Format(time.RFC3339),
	})
}

// maxPageSize bounds list responses, mirroring the api package's clamp and the
// OpenAPI pageSize.maximum (PP-H5) — these gitlab-package list handlers parse
// page/pageSize themselves, so they need their own clamp.
const maxPageSize = 200

// pageParams parses page/pageSize from the request, defaulting (1, 50) and
// clamping pageSize to maxPageSize so an over-large value can't drive an
// unbounded LIMIT (PP-H5). page is not capped (a large OFFSET is cheap).
func pageParams(r *http.Request) (page, pageSize int) {
	page, _ = strconv.Atoi(r.URL.Query().Get("page"))
	pageSize, _ = strconv.Atoi(r.URL.Query().Get("pageSize"))
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 50
	}
	if pageSize > maxPageSize {
		pageSize = maxPageSize
	}
	return
}

// ──────────────────────────────────────────────────────────────────────────────
// GET /api/v1/git/history — list sync events
// ──────────────────────────────────────────────────────────────────────────────

// ListGitHistoryOf lists a named repository's syncs, and no other's.
func (h *Handlers) ListGitHistoryOf(repoID string, w http.ResponseWriter, r *http.Request) {
	svc := h.serviceOf(repoID)
	if svc == nil && repoID == repoid.Global && h.reg != nil {
		// The built-in agency has no repository and no Service since 2.5.3
		// (CA-6), and its past syncs are still read: a reader of the rows that
		// syncs nothing, the history being the database's alone.
		svc = &Service{db: h.reg.db, repoID: repoid.Global}
	}
	if svc == nil {
		h.repoService(w, repoID)
		return
	}
	page, pageSize := pageParams(r)
	// TS-20: allowlisted ?sort=&order=. `id` is the chronological tiebreak (the
	// table's insert order); timestamp maps to started_at, action to the
	// trigger provenance the Action column displays.
	orderBy, sortErr := sortparam.OrderBy(r.URL.Query(), map[string]string{
		"timestamp": "started_at",
		"action":    "triggered_by",
		"status":    "status",
	}, " ORDER BY id DESC", "id DESC")
	if sortErr != nil {
		writeError(w, http.StatusBadRequest, "bad_sort", sortErr.Error())
		return
	}
	events, total, err := svc.ListSyncEvents(r.Context(), page, pageSize, orderBy)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	totalPages := int(math.Ceil(float64(total) / float64(pageSize)))
	writeJSON(w, http.StatusOK, map[string]any{
		"page":       page,
		"pageSize":   pageSize,
		"totalItems": total,
		"totalPages": totalPages,
		"items":      events,
	})
}

// ──────────────────────────────────────────────────────────────────────────────
// POST /api/v1/webhooks/gitlab — GitLab webhook
// ──────────────────────────────────────────────────────────────────────────────

// F2-3 — the Webhook Enabled / Webhook Events settings are read here, and until
// this they were not read anywhere. They were parsed, persisted and surfaced in
// Settings (Repositories since 2.4.0), and the handler synced regardless; the feature and
// the configuration were both real, only the join was missing.
//
// Order matters: the token is validated FIRST, so an unauthenticated caller
// learns nothing about how this install is configured — a 403 and a 401 must not
// be distinguishable to someone without the secret.
//
// A disabled webhook REFUSES (403) rather than silently accepting. GitLab shows
// a failed delivery with the reason in its own hook log, which is where an
// operator debugging "why did my push not sync" actually looks. An event type
// that is merely unselected ACCEPTS (202) and does nothing: the delivery is not
// an error, it is simply not one we react to.
//
// Which repository a delivery is for is in the path (GR-20):
// /webhooks/gitlab/{repoId}. The route with no id is the one that existed
// before a repository had one, and means Global's: the hooks installations
// already have point at it. A delivery is checked against THAT repository's
// secret set and policy, and starts that repository's sync and no other.
//
// A repository that does not exist answers exactly as a wrong token does. The
// route is unauthenticated, and "no such repository" would tell anyone who can
// reach it which ids are real. So does a repository recorded as GitHub's
// (2.6.1, question 292): its deliveries come to /webhooks/github/{repoId}.
func (h *Handlers) WebhookGitLab(w http.ResponseWriter, r *http.Request) {
	repoID := r.PathValue("repoId")
	if repoID == "" {
		repoID = repoid.Global
	}
	// The built-in agency has no repository since 2.5.3 (CA-6), so a delivery
	// to the route with no id (or naming 'global') finds no Service and is
	// answered as one for a repository that is not there. Until then it was
	// "not ready, try again", which a hook's sender would retry for ever.
	svc := h.serviceOf(repoID)
	token := r.Header.Get("X-Gitlab-Token")
	if svc == nil && token != "" && h.reg != nil && h.reg.db != nil {
		// The read a real repository's check makes, made for one that is not
		// there: without it "no such repository" answers sooner than "wrong
		// token", and the clock says what the status does not.
		var a, b, c, d sql.NullString
		_ = h.reg.db.QueryRowContext(r.Context(), `
			SELECT webhook_secret_enc, webhook_secret_prev_enc, webhook_overlap_until, kind
			FROM git_repos WHERE id=?`, repoID).Scan(&a, &b, &c, &d)
	}
	if svc == nil || token == "" || !svc.ValidateWebhookToken(r.Context(), token) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid X-Gitlab-Token")
		return
	}
	policy := settings.GetWebhookPolicy(r.Context(), svc.db, svc.repo())
	if !policy.Enabled {
		metrics.WebhookSync("disabled")
		writeError(w, http.StatusForbidden, "webhook_disabled",
			"GitLab webhook delivery is turned off for this repository in Cronomicon (Settings → Repositories → Webhook Enabled)")
		return
	}
	if event := r.Header.Get("X-Gitlab-Event"); !policy.Accepts(event) {
		metrics.WebhookSync("ignored")
		w.WriteHeader(http.StatusAccepted)
		return
	}
	svc.TriggerSync(r.Context(), "webhook")
	metrics.WebhookSync("ok") // C.2
	w.WriteHeader(http.StatusAccepted)
}

// ──────────────────────────────────────────────────────────────────────────────
// POST /api/v1/webhooks/github/{repoId} — GitHub webhook (2.6.1 HO-12)
// ──────────────────────────────────────────────────────────────────────────────

// WebhookGitHub takes a GitHub delivery for the repository the path names
// (question 292: a route of its own). GitHub signs the raw body
// (X-Hub-Signature-256: "sha256=" and the hex HMAC-SHA256 under the hook's
// secret) and names its event in X-GitHub-Event.
//
// The repository's webhook secret is the one its GitLab deliveries carry (the
// same rotation and overlap: the previous secret is taken while the overlap
// lasts), typed into GitHub's form; Cronomicon never changes a hook at GitHub.
// The body is read under MaxGitHubDelivery and verified before anything else
// is looked at, and it is never parsed: which branch was pushed is not read,
// because a sync fetches the repository's configured branch whatever a
// delivery says.
//
// The answers, as GitLab's route gives them: every failure of the signature,
// an unknown repository and a repository recorded as GitLab's are one 401
// (the route is unauthenticated, and none of the three may be told from the
// others); then the policy, 403 while the repository's webhook is turned off.
// After that, `ping` (sent when a hook is made) is 200, `push` starts a sync
// when the policy takes pushes (202), and any other event is 202 and nothing
// is done. The answer is given before the sync runs: GitHub wants one within
// ten seconds.
//
// Three checks come before the body is read (the owner, 2026-12-13, after the
// review of HO6 noted that any caller could make the server hash 25 MiB):
// a declared length over the cap is 413; a signature header that is absent or
// not of GitHub's shape ("sha256=" and 64 hex digits, as GitHub documents it)
// is the one 401, with nothing read; and the body must arrive within
// githubBodyDeadline, or the request is 408. The server's own timeout covers
// the headers only, so without it a sender trickling a body could hold a
// handler for as long as it liked; GitHub sends at once and wants an answer
// within ten seconds.
func (h *Handlers) WebhookGitHub(w http.ResponseWriter, r *http.Request) {
	repoID := r.PathValue("repoId")
	signature := r.Header.Get("X-Hub-Signature-256")
	if r.ContentLength > MaxGitHubDelivery {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the delivery's body is larger than a GitHub payload may be")
		return
	}
	if !githubSignatureShaped(signature) {
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid X-Hub-Signature-256")
		return
	}
	// Not every writer can take a deadline (a test's recorder cannot); where
	// one cannot, the body is read without it.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(githubBodyDeadline))
	svc := h.serviceOf(repoID)
	var ok bool
	var err error
	if svc != nil {
		ok, err = svc.ValidateWebhookSignature(r.Context(), r.Body, signature)
	} else {
		// The read and the hashing a real repository's check makes, made for
		// one that is not there, so the clock says what the status does not.
		if h.reg != nil && h.reg.db != nil {
			var a, b, c, d sql.NullString
			_ = h.reg.db.QueryRowContext(r.Context(), `
				SELECT webhook_secret_enc, webhook_secret_prev_enc, webhook_overlap_until, kind
				FROM git_repos WHERE id=?`, repoID).Scan(&a, &b, &c, &d)
		}
		_, err = verifyGitHubSignature(nil, r.Body, signature)
	}
	if errors.Is(err, errDeliveryTooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", "the delivery's body is larger than a GitHub payload may be")
		return
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		writeError(w, http.StatusRequestTimeout, "request_timeout", "the delivery's body did not arrive in time")
		return
	}
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "invalid X-Hub-Signature-256")
		return
	}
	policy := settings.GetWebhookPolicy(r.Context(), svc.db, svc.repo())
	if !policy.Enabled {
		metrics.WebhookSync("disabled")
		writeError(w, http.StatusForbidden, "webhook_disabled",
			"webhook delivery is turned off for this repository in Cronomicon (Settings → Repositories → Webhook Enabled)")
		return
	}
	switch r.Header.Get("X-GitHub-Event") {
	case "ping":
		metrics.WebhookSync("ping")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "push":
		if !policy.Events.Push {
			metrics.WebhookSync("ignored")
			w.WriteHeader(http.StatusAccepted)
			return
		}
		svc.TriggerSync(r.Context(), "webhook")
		metrics.WebhookSync("ok")
		w.WriteHeader(http.StatusAccepted)
	default:
		metrics.WebhookSync("ignored")
		w.WriteHeader(http.StatusAccepted)
	}
}

// ──────────────────────────────────────────────────────────────────────────────
// GET /api/v1/schedule-pushes — list push audit records
// ──────────────────────────────────────────────────────────────────────────────

// readable is the caller's condition on which repositories' publishes are
// listed (GR-26), as SQL beginning " AND …" over the column repo_id, with its
// arguments; empty for a caller who reads every repository's.
func (h *Handlers) ListSchedulePushes(db *sql.DB, readable string, readableArgs []any, w http.ResponseWriter, r *http.Request) {
	statusFilter := r.URL.Query().Get("status")
	from := r.URL.Query().Get("from")
	to := r.URL.Query().Get("to")
	page, pageSize := pageParams(r)
	offset := (page - 1) * pageSize

	args := append([]any{}, readableArgs...)
	where := "1=1" + readable
	if repo := strings.TrimSpace(r.URL.Query().Get("repo")); repo != "" {
		where += " AND repo_id=?"
		args = append(args, repo)
	}
	if statusFilter != "" {
		where += " AND status=?"
		args = append(args, statusFilter)
	}
	if from != "" {
		where += " AND at >= ?"
		args = append(args, from)
	}
	if to != "" {
		where += " AND at < ?"
		args = append(args, to)
	}

	// TS-20: allowlisted ?sort=&order=; keys match the wire fields the UI shows.
	orderBy, sortErr := sortparam.OrderBy(r.URL.Query(), map[string]string{
		"timestamp": "at",
		"user":      "actor",
		"file":      "schedule_file",
		"status":    "status",
	}, " ORDER BY id DESC", "id DESC")
	if sortErr != nil {
		writeError(w, http.StatusBadRequest, "bad_sort", sortErr.Error())
		return
	}

	var total int
	countArgs := append([]any{}, args...)
	if err := db.QueryRowContext(r.Context(), "SELECT COUNT(*) FROM schedule_pushes WHERE "+where, countArgs...).Scan(&total); err != nil {
		writeError(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}

	listArgs := append(args, pageSize, offset)
	rows, err := db.QueryContext(r.Context(),
		"SELECT id, at, actor, schedule_file, base_sha, new_sha, status, details, repo_id, "+
			// The branch of the repository's connection as it is NOW: a publish
			// records no branch. (It was the literal \"main\", whatever the branch.)
			"COALESCE((SELECT NULLIF(g.branch, '') FROM git_repos g WHERE g.id = schedule_pushes.repo_id), 'main') "+
			"FROM schedule_pushes WHERE "+where+orderBy+" LIMIT ? OFFSET ?",
		listArgs...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db_error", err.Error())
		return
	}
	defer rows.Close()

	type push struct {
		ID            int      `json:"id"`
		RepoID        string   `json:"repoId"`
		UserEmail     string   `json:"userEmail"`
		CommitSha     any      `json:"commitSha"`
		Branch        string   `json:"branch"`
		FilesChanged  []string `json:"filesChanged"`
		ScheduleSlots string   `json:"scheduleSlots"`
		Status        string   `json:"status"`
		ErrorMessage  any      `json:"errorMessage"`
		Timestamp     string   `json:"timestamp"`
	}

	var items []push
	for rows.Next() {
		var (
			id        int
			at        string
			actor     string
			schedFile string
			baseSHA   sql.NullString
			newSHA    sql.NullString
			status    string
			details   sql.NullString
			repo      string
			branch    string
		)
		if err := rows.Scan(&id, &at, &actor, &schedFile, &baseSHA, &newSHA, &status, &details, &repo, &branch); err != nil {
			writeError(w, http.StatusInternalServerError, "db_error", err.Error())
			return
		}
		p := push{
			ID:            id,
			RepoID:        repo,
			UserEmail:     actor,
			Branch:        branch,
			FilesChanged:  []string{schedFile},
			ScheduleSlots: schedFile,
			Status:        status,
			Timestamp:     at,
		}
		if newSHA.Valid {
			p.CommitSha = newSHA.String
		}
		if details.Valid && details.String != "" {
			p.ErrorMessage = details.String
		}
		items = append(items, p)
	}
	if items == nil {
		items = []push{}
	}
	totalPages := int(math.Ceil(float64(total) / float64(pageSize)))
	writeJSON(w, http.StatusOK, map[string]any{
		"page":       page,
		"pageSize":   pageSize,
		"totalItems": total,
		"totalPages": totalPages,
		"items":      items,
	})
}

// ──────────────────────────────────────────────────────────────────────────────
// Service builder from env/config (called by git_mount.go)
// ──────────────────────────────────────────────────────────────────────────────

// DefaultCloneDir returns the default git clone directory under the data volume.
func DefaultCloneDir() string {
	if d := os.Getenv("CRONOMICON_GIT_CACHE_DIR"); d != "" {
		return d
	}
	return filepath.Join("/var/lib/cronomicon/git-cache", "job-definitions")
}

// ──────────────────────────────────────────────────────────────────────────────
// HTTP helpers
// ──────────────────────────────────────────────────────────────────────────────

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{
		"code":    code,
		"message": message,
	})
}

// ──────────────────────────────────────────────────────────────────────────────
// POST /api/v1/scopes/resync — trigger scope resync (blocking)
// ──────────────────────────────────────────────────────────────────────────────

// ResyncScopesOf syncs one repository at once and says which of ITS scopes the
// sync added or removed (2.4.2, the owner's answer to question 53: it synced
// Global's only, and compared the scopes of every repository by name, so an
// agency's scopes could not be resynced and a name another agency held hid a
// change of Global's).
func (h *Handlers) ResyncScopesOf(repoID, actor string, w http.ResponseWriter, r *http.Request) {
	svc := h.serviceOf(repoID)
	if svc == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable",
			"the repository's sync service is not running; try again in a moment")
		return
	}
	ofRepo := func() ([]settings.Scope, error) {
		rows, err := settings.ListScopes(r.Context(), svc.db, "git")
		if err != nil {
			return nil, err
		}
		ids := map[string]bool{}
		q, err := svc.db.QueryContext(r.Context(), `SELECT id FROM scopes WHERE source = 'git' AND COALESCE(repo_id, ?) = ?`, repoid.Global, repoID)
		if err != nil {
			return nil, err
		}
		defer q.Close()
		for q.Next() {
			var id string
			if q.Scan(&id) == nil {
				ids[id] = true
			}
		}
		var out []settings.Scope
		for _, sc := range rows {
			if ids[sc.ID] {
				out = append(out, sc)
			}
		}
		return out, q.Err()
	}
	// 1. Get scopes before sync
	beforeScopes, err := ofRepo()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db_error", "failed to list scopes before sync: "+err.Error())
		return
	}

	// 2. Call svc.SyncBlocking(...)
	// "manual", not the actor: git_sync_events.triggered_by is CHECKed to
	// poll/webhook/manual, and the insert error is discarded, so passing an
	// email here left a scope resync with no history row at all.
	_ = actor
	res := svc.SyncBlocking(r.Context(), "manual")

	// 3. Get scopes after sync
	afterScopes, err := ofRepo()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "db_error", "failed to list scopes after sync: "+err.Error())
		return
	}

	// 4. Calculate deltas
	beforeMap := make(map[string]settings.Scope)
	for _, sc := range beforeScopes {
		beforeMap[sc.Scope] = sc
	}

	type delta struct {
		Scope  string `json:"scope"`
		Change string `json:"change"`
	}
	var deltas []delta

	// The deltas name scopes that appeared or disappeared in this sync. (Until
	// 2.1.0 they also reported run-type capability changes; those are gone with
	// the capability itself, migration 1170.)
	afterMap := make(map[string]settings.Scope)
	for _, sc := range afterScopes {
		afterMap[sc.Scope] = sc
		if _, exists := beforeMap[sc.Scope]; !exists {
			deltas = append(deltas, delta{Scope: sc.Scope, Change: "added scope"})
		}
	}

	for name := range beforeMap {
		if _, exists := afterMap[name]; !exists {
			deltas = append(deltas, delta{
				Scope:  name,
				Change: "removed scope",
			})
		}
	}

	// 5. Build errors list
	type responseLineError struct {
		File    string `json:"file,omitempty"`
		Line    int    `json:"line,omitempty"`
		Field   string `json:"field,omitempty"`
		Message string `json:"message"`
	}
	var errs []responseLineError
	for _, e := range res.Errors {
		errs = append(errs, responseLineError{
			File:    e.File,
			Line:    e.Line,
			Field:   e.Field,
			Message: e.Message,
		})
	}

	// If the sync completely failed (e.g. clone error), add that system error to the list
	if res.Status == "failed" && res.ErrorMessage != "" {
		errs = append(errs, responseLineError{
			Message: res.ErrorMessage,
		})
	}

	// 6. Return response
	writeJSON(w, http.StatusOK, map[string]any{
		"scopesSynced": res.ScopesSynced,
		"errors":       errs,
		"deltas":       deltas,
	})
}
