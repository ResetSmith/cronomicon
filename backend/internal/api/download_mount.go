package api

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"time"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/gitlab"
	"github.com/ResetSmith/cronomicon/internal/httpx"
)

// Download files (2.6.0, question 278; 2.6.1 HO-7; gitlab/download.go).
//
//	GET /api/v1/jobs/{jobId}/download
//	GET /api/v1/workflows/{workflowId}/download
//	GET /api/v1/schedule-defs/{name}/download
//
// A zip of the files of a job, a workflow or a schedule with what it needs,
// laid out as a repository holds them, and a README naming what the files do
// not carry. It replaces "Give to an agency…" (POST /agencies/{agencyId}/assign),
// which committed the same files into the other agency's repository.
//
// Since 2.6.1 a definition built in the app has files too: it is written as
// the file a repository would hold (gitlab/render.go), beside its script from
// its agency's repository. Until then the route answered 422 not_in_git for
// one. A schedule had no route at all; a schedule is a definition (it can be
// handed over on its own), so it has one, addressed as its detail is.
//
// A download is a READ, and is gated as reading the definition is: anyone who
// may read the job, the workflow or the schedule, not a global administrator
// only (they already see what the file says, and the script). A definition
// the caller may not read answers 404, as its detail does. Every file is its
// agency's: its repository's, or rendered from that agency's definition; a
// job a workflow's step runs is added only when the caller may read THAT job
// (a scope they do not read is left out, and the README says so). Nothing is
// written, and nothing is recorded.
func (s *Server) mountDownload(mux *http.ServeMux) {
	requireSession := s.auth.RequireSession
	mux.Handle("GET /api/v1/jobs/{jobId}/download", requireSession(http.HandlerFunc(s.downloadJob)))
	mux.Handle("GET /api/v1/workflows/{workflowId}/download", requireSession(http.HandlerFunc(s.downloadWorkflow)))
	mux.Handle("GET /api/v1/schedule-defs/{name}/download", requireSession(http.HandlerFunc(s.downloadSchedule)))
}

// downloadSchedule serves a schedule's file. The schedule is the one its
// detail route means (scheduleRef: ?source=, git unless it says cronomicon,
// and ?agencyId= when more than one agency the caller reads holds the name),
// so it is read by exactly the people who read its detail.
func (s *Server) downloadSchedule(w http.ResponseWriter, r *http.Request) {
	source := r.URL.Query().Get("source")
	if source != "cronomicon" {
		source = "git"
	}
	ref, ok := s.scheduleRef(w, r, source, "")
	if !ok {
		return
	}
	if ref.uid == "" {
		httpx.Fail(w, http.StatusNotFound, "not_found", "schedule not found")
		return
	}
	s.serveDownload(w, r, "schedule", ref.uid)
}

func (s *Server) downloadJob(w http.ResponseWriter, r *http.Request) {
	jr, ok := s.requireReadableJob(w, r, r.PathValue("jobId"))
	if !ok {
		return
	}
	s.serveDownload(w, r, "job", jr.UID)
}

func (s *Server) downloadWorkflow(w http.ResponseWriter, r *http.Request) {
	wr := s.fetchWorkflowByID(r, r.PathValue("workflowId"))
	if wr == nil || wr.DeletedAt != nil || !s.workflowReadable(r, wr) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "workflow not found")
		return
	}
	s.serveDownload(w, r, "workflow", wr.UID)
}

// mayReadJobOf is requireReadableJob's rule for a job of the agency on the
// scope, for the jobs a workflow's download would add.
func mayReadJobOf(r *http.Request) func(ownerAgency, scope string) bool {
	id, ok := auth.IdentityFrom(r.Context())
	return func(ownerAgency, scope string) bool {
		if !ok {
			return false
		}
		if id.Unrestricted() {
			return true
		}
		return id.ReadsAgency(agencyOrGlobal(ownerAgency)) && auth.ScopeReadableIn(id, ownerAgency, scope)
	}
}

var downloadNameRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func (s *Server) serveDownload(w http.ResponseWriter, r *http.Request, kind, uid string) {
	if s.git == nil || uid == "" {
		httpx.Fail(w, http.StatusServiceUnavailable, "unavailable", "the repositories are not available")
		return
	}
	res, err := s.git.Download(r.Context(), gitlab.DownloadRequest{Kind: kind, UID: uid, MayReadJob: mayReadJobOf(r)})
	var refused *gitlab.DownloadError
	switch {
	case errors.As(err, &refused):
		httpx.Fail(w, refused.Status, refused.Code, refused.Message)
		return
	case err != nil:
		httpx.Fail500(w, s.log, "db_error", err)
		return
	}
	body, err := downloadZip(res)
	if err != nil {
		httpx.Fail500(w, s.log, "zip_error", err)
		return
	}
	name := downloadNameRe.ReplaceAllString(kind+"-"+res.Name, "_") + ".zip"
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// downloadZip is the files at their repository paths and the README beside
// them. The entries carry the commit's files' bytes and executable bit and a
// fixed time, so one commit's download is the same bytes every time.
func downloadZip(res *gitlab.DownloadResult) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	stamp := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	add := func(name string, content []byte, executable bool) error {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: stamp}
		mode := fs.FileMode(0o644)
		if executable {
			mode = 0o755
		}
		h.SetMode(mode)
		f, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		_, err = f.Write(content)
		return err
	}
	readme := "README.txt"
	for _, f := range res.Files {
		if f.Path == readme {
			readme = "README-cronomicon.txt"
		}
	}
	if err := add(readme, []byte(res.Readme), false); err != nil {
		return nil, err
	}
	for _, f := range res.Files {
		if err := add(f.Path, f.Content, f.Executable); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
