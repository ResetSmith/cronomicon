package api

import (
	"context"
	"net/http"

	"github.com/ResetSmith/cronomicon/internal/agencyctx"
	"github.com/ResetSmith/cronomicon/internal/agencyid"
	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/gitlab"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/repoid"
)

// mountGit wires B3 (GitLab integration) routes. Cronomicon reads an agency's
// repository and never writes to one (2.6.0, questions 277 and 278): the
// publish route (POST /api/v1/schedules/publish, the A2 base-commit contract)
// and assignment by commit are gone. The pushes made until then stay as
// history.
//
//	GET  /api/v1/schedule-pushes         (operator; the push audit, history)
//	GET  /api/v1/git/sync                (operator; sync status)
//	POST /api/v1/git/sync                (operator; trigger resync, CSRF)
//	GET  /api/v1/git/history             (operator; paginated sync events)
//	POST /api/v1/webhooks/gitlab         (unauthenticated; X-Gitlab-Token; Global's repository)
//	POST /api/v1/webhooks/gitlab/{repoId} (the same, for the repository named)
//	POST /api/v1/webhooks/github/{repoId} (unauthenticated; X-Hub-Signature-256; 2.6.1)
func (s *Server) mountGit(mux *http.ServeMux) {
	// One sync service per repository, owned by a registry (GR-11). Each
	// resolves its repository's URL and token from its row when it is built,
	// and is built again whenever the connection is written, so a change needs
	// no restart of the server. The built-in agency has none since 2.5.3 (CA-6),
	// and the environment configures none (question 207).
	reg := gitlab.NewRegistry(s.db, s.log, s.cfg)
	// Reload the scheduler immediately after a git sync brings in new schedules
	// (no-op when unset, e.g. in tests). The hook self-gates on SHA change.
	if s.scheduleReload != nil {
		reg.SetOnSyncComplete(s.scheduleReload)
	}
	s.git = reg
	h := gitlab.NewRegistryHandlers(reg)

	// Start every repository's service, each with a first sync so the cache
	// warms at startup. They live as long as the process: at shutdown they are
	// stopped, and the drain waits for a sync in flight to unwind before the
	// pool closes.
	if err := reg.Start(s.runCtx); err != nil {
		s.log.Error("git: the repositories could not be listed; no sync service was started", "error", err)
	}
	if s.runCtx.Done() != nil {
		if s.shutdownWG != nil {
			s.shutdownWG.Add(1)
		}
		context.AfterFunc(s.runCtx, func() {
			reg.Close()
			if s.shutdownWG != nil {
				s.shutdownWG.Done()
			}
		})
	}

	// ── Webhook (unauthenticated; verified by X-Gitlab-Token header) ──────
	mux.Handle("POST /api/v1/webhooks/gitlab",
		http.HandlerFunc(h.WebhookGitLab))
	// One route per repository (GR-20). The one above is the one every
	// installation's hook points at already, and means Global's.
	mux.Handle("POST /api/v1/webhooks/gitlab/{repoId}",
		http.HandlerFunc(h.WebhookGitLab))
	// A GitHub repository's deliveries (2.6.1 HO-12, question 292): their own
	// route, verified by X-Hub-Signature-256 over the raw body. Its body is
	// bounded at GitHub's payload cap, not the API's (limitBody).
	mux.Handle("POST /api/v1/webhooks/github/{repoId}",
		http.HandlerFunc(h.WebhookGitHub))

	// ── Schedule push audit (operator; GET — no CSRF) ──────────────────────
	mux.Handle("GET /api/v1/schedule-pushes",
		s.auth.RequireSession(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// The publishes to the repositories of the agencies the caller
				// reads (CF-1; Global's only to everywhere-readers since 2.5.0
				// C2, question 77).
				cond, args := agencyReadFilter(r, agencyid.Owner("(SELECT g.agency_id FROM git_repos g WHERE g.id = COALESCE(repo_id, 'global'))"))
				// 2.4.4: the agency the request works in, by the repository's.
				if frag, fargs := agencyctx.Narrow(r, agencyid.Owner("(SELECT g.agency_id FROM git_repos g WHERE g.id = COALESCE(repo_id, 'global'))")); frag != "" {
					cond += frag
					args = append(args, fargs...)
				}
				h.ListSchedulePushes(s.db, cond, args, w, r)
			}),
		),
	)

	// ── Git sync status (operator GET — no CSRF for reads) ─────────────────
	//
	// Each of the three takes ?repo= (2.4.0, GR-9, GR-26); without it, it means
	// the built-in agency's, as it did when that was Global's repository. Since
	// 2.5.3 it has none (CA-6): its status and a sync of it answer 404
	// not_connected, and its past history is still read. A repository's status
	// and history are read by its agency's people and by those who reach every
	// agency (readableRepo); a sync is started by who may configure it
	// (configurableRepo).
	mux.Handle("GET /api/v1/git/sync",
		s.auth.RequireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if repo, ok := s.readableRepo(w, r, r.URL.Query().Get("repo")); ok {
				if repo == repoid.Global {
					// No sync runs for the built-in agency (2.5.3, CA-6). Its
					// history, if it had a repository, is still read below.
					failCentralHasNoRepository(w)
					return
				}
				h.GetSyncStatusOf(repo, w, r)
			}
		})))

	// ── Git sync trigger (ConfigureApp, PP-B1) ─────────────────────────────
	mux.Handle("POST /api/v1/git/sync",
		s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if repo, ok := s.configurableRepo(w, r, r.URL.Query().Get("repo")); ok {
				h.PostSyncOf(repo, w, r)
			}
		})),
	)

	// ── Git sync history (operator GET) ───────────────────────────────────
	mux.Handle("GET /api/v1/git/history",
		s.auth.RequireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if repo, ok := s.readableRepo(w, r, r.URL.Query().Get("repo")); ok {
				h.ListGitHistoryOf(repo, w, r)
			}
		})))

	// ── Scope resync (ConfigureApp, PP-B1) ─────────────────────────────────
	// One repository, as POST /git/sync (2.4.2, question 53): ?repo= names it,
	// Global's without it, and who may configure it starts it.
	mux.Handle("POST /api/v1/scopes/resync",
		s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, ok := auth.IdentityFrom(r.Context())
			if !ok {
				httpx.Fail(w, http.StatusUnauthorized, "unauthorized", "login required")
				return
			}
			if repo, ok := s.configurableRepo(w, r, r.URL.Query().Get("repo")); ok {
				h.ResyncScopesOf(repo, id.Email, w, r)
			}
		})),
	)
}
