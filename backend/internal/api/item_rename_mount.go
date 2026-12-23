package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/ResetSmith/cronomicon/internal/auth"
	"github.com/ResetSmith/cronomicon/internal/httpx"
	"github.com/ResetSmith/cronomicon/internal/rename"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/internal/settings"
	"github.com/ResetSmith/cronomicon/internal/timetext"
)

// mountItemRename owns the rename of a scope built in the app and of an SSH
// key (2.7.1 SR). The store is internal/rename (ApplyScope, ApplyKey); a
// rename is gated exactly as an edit of the item is.
//
//	POST /api/v1/scopes/{scopeId}/rename              {name, gitFilesChanged}; ?dryRun=1 previews
//	POST /api/v1/ssh/credentials/{credentialId}/rename {name, gitFilesChanged}; ?dryRun=1 previews
//
// The existing edits (PATCH /scopes/{scopeId}, PUT /ssh/credentials/{id})
// still take a new name: the edit's own writes and the rename are then one
// transaction (applyScopeRename's and applyKeyRename's before), so a refusal
// of either half changes nothing.
func (s *Server) mountItemRename(mux *http.ServeMux) {
	mux.Handle("POST /api/v1/scopes/{scopeId}/rename",
		s.requirePerm("configureApp", permConfigureApp)(s.requireScopeAgency("scopeId", http.HandlerFunc(s.renameScopeRoute))))
	mux.Handle("POST /api/v1/ssh/credentials/{credentialId}/rename",
		s.requirePerm("configureApp", permConfigureApp)(http.HandlerFunc(s.renameKeyRoute)))
}

type scopeRenameResponse struct {
	*rename.ScopeReport
	DryRun bool `json:"dryRun"`
}

type keyRenameResponse struct {
	*rename.KeyReport
	DryRun bool `json:"dryRun"`
	keyHidden
}

// keyHidden counts what a key's rename moved or found in agencies the caller
// may not read: counted, not named.
type keyHidden struct {
	// Others: bindings, logins and host records that move.
	Others int `json:"others"`
	// OthersGitJobs: Git job files that log in with the old label, which the
	// person's word (gitFilesChanged) covers as it covers those shown.
	OthersGitJobs int `json:"othersGitJobs"`
	// OthersUnchanged: inventories that name the old label, and what already
	// looks for the new one; not changed.
	OthersUnchanged int `json:"othersUnchanged"`
}

func readRenameInput(w http.ResponseWriter, r *http.Request) (renameInput, bool, bool) {
	var in renameInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "invalid request body")
		return in, false, false
	}
	dry := r.URL.Query().Get("dryRun") == "1" || r.URL.Query().Get("dryRun") == "true"
	return in, dry, true
}

func (s *Server) renameScopeRoute(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	in, dry, ok := readRenameInput(w, r)
	if !ok {
		return
	}
	rep, ok := s.applyScopeRename(w, r, id, r.PathValue("scopeId"), in.Name, in.GitFilesChanged, dry, nil)
	if !ok {
		return
	}
	listsNotNull(rep)
	httpx.JSON(w, http.StatusOK, scopeRenameResponse{ScopeReport: rep, DryRun: dry})
}

// applyScopeRename runs one scope rename in its own transaction and answers
// any refusal itself (false). A dry run rolls back. before, when given, makes
// the rest of an edit in the same transaction first, under the old name, and
// answers its own refusal (false).
func (s *Server) applyScopeRename(w http.ResponseWriter, r *http.Request, id auth.Identity, scopeID, name string, ack, dry bool, before func(*sql.Tx) bool) (*rename.ScopeReport, bool) {
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return nil, false
	}
	defer func() { _ = tx.Rollback() }()
	if before != nil && !before(tx) {
		return nil, false
	}
	rep, err := rename.ApplyScope(ctx, tx, rename.ScopeRequest{
		ScopeID: scopeID, NewName: name, Actor: id.Email, At: timetext.Now()})
	if err != nil {
		s.failItemRename(w, id, err)
		return nil, false
	}
	if dry {
		return rep, true
	}
	if rep.NeedsAck() && !ack {
		failGitFilesNamed(w, len(rep.GitJobs), "name the scope", rep.OldName)
		return nil, false
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return nil, false
	}
	// A scope's name is what the grant snapshot shows and covers (LR-78), and
	// its rows moved: the masking dictionary is built again after the commit
	// (ApplyScope's own call is inside the transaction).
	auth.GrantsChanged()
	secrets.RedactionSourceChanged()
	s.mountWriteChangeLogDetails(r, rep.Agency, "Scopes", "renamed", rep.NewName, "from "+rep.OldName, id.Email)
	return rep, true
}

func (s *Server) renameKeyRoute(w http.ResponseWriter, r *http.Request) {
	id, _ := auth.IdentityFrom(r.Context())
	keyID := r.PathValue("credentialId")
	// The key's edit gate (RB-16; a key of the built-in agency is a global
	// administrator's).
	if !s.requireRowOwner(w, r, id, auth.PermConfigureApp, "ssh_credentials", keyID, "SSH key") {
		return
	}
	in, dry, ok := readRenameInput(w, r)
	if !ok {
		return
	}
	rep, ok := s.applyKeyRename(w, r, id, keyID, in.Name, in.GitFilesChanged, dry, nil)
	if !ok {
		return
	}
	out := keyRenameResponse{KeyReport: rep, DryRun: dry}
	out.keyHidden = maskKeyReport(id, rep)
	listsNotNull(rep)
	httpx.JSON(w, http.StatusOK, out)
}

// applyKeyRename runs one key rename in its own transaction and answers any
// refusal itself (false). A dry run rolls back. before, as applyScopeRename's.
func (s *Server) applyKeyRename(w http.ResponseWriter, r *http.Request, id auth.Identity, keyID, name string, ack, dry bool, before func(*sql.Tx) bool) (*rename.KeyReport, bool) {
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return nil, false
	}
	defer func() { _ = tx.Rollback() }()
	if before != nil && !before(tx) {
		return nil, false
	}
	rep, err := rename.ApplyKey(ctx, tx, rename.KeyRequest{
		KeyID: keyID, NewName: strings.TrimSpace(name), Actor: id.Email, At: timetext.Now()})
	if err != nil {
		s.failItemRename(w, id, err)
		return nil, false
	}
	if dry {
		return rep, true
	}
	if rep.NeedsAck() && !ack {
		failGitFilesNamed(w, len(rep.GitJobs), "log in with the key", rep.OldName)
		return nil, false
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail500(w, s.log, "db_error", err)
		return nil, false
	}
	// A run's log names a masked key by its label (2.7.0): the dictionary is
	// built again with the new one.
	secrets.RedactionSourceChanged()
	s.mountWriteChangeLogDetails(r, settings.RowAgency(ctx, s.db, "ssh_credentials", "owner_agency", keyID),
		"SSH Keys", "renamed", rep.NewName, "id="+keyID+" from "+rep.OldName, id.Email)
	return rep, true
}

// maskKeyReport drops from the report what belongs to agencies the caller may
// not read (a key shared across agencies is bound by their jobs too) and
// returns how many it dropped.
func maskKeyReport(id auth.Identity, rep *rename.KeyReport) keyHidden {
	var h keyHidden
	keepB := func(in []rename.BindingRef, n *int) []rename.BindingRef {
		out := in[:0:0]
		for _, b := range in {
			if id.ReadsAgency(b.Agency) {
				out = append(out, b)
			} else {
				*n++
			}
		}
		return out
	}
	keepR := func(in []rename.Ref, n *int) []rename.Ref {
		out := in[:0:0]
		for _, x := range in {
			if id.ReadsAgency(x.Agency) {
				out = append(out, x)
			} else {
				*n++
			}
		}
		return out
	}
	rep.Bindings = keepB(rep.Bindings, &h.Others)
	rep.LoginJobs = keepR(rep.LoginJobs, &h.Others)
	rep.HostRecords = keepR(rep.HostRecords, &h.Others)
	rep.GitJobs = keepR(rep.GitJobs, &h.OthersGitJobs)
	rep.AlreadyBindings = keepB(rep.AlreadyBindings, &h.OthersUnchanged)
	rep.Inventories = keepR(rep.Inventories, &h.OthersUnchanged)
	rep.AlreadyJobs = keepR(rep.AlreadyJobs, &h.OthersUnchanged)
	return h
}

// failItemRename answers a scope's or a key's rename refusal.
func (s *Server) failItemRename(w http.ResponseWriter, id auth.Identity, err error) {
	var busy *rename.ScopeBusy
	var keyBusy *rename.KeyBusy
	var rows *rename.RowClash
	var binds *rename.BindingClash
	var bad *rename.KeyBadName
	switch {
	case errors.Is(err, rename.ErrNotFound), errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, rename.ErrScopeBadName), errors.As(err, &bad):
		httpx.Fail(w, http.StatusUnprocessableEntity, "validation_failed", err.Error())
	case errors.Is(err, rename.ErrSameName):
		httpx.Fail(w, http.StatusUnprocessableEntity, "same_name", err.Error())
	case errors.Is(err, rename.ErrScopeNameInUse), errors.Is(err, rename.ErrKeyNameInUse), errors.Is(err, rename.ErrScopeInGit):
		httpx.Fail(w, http.StatusConflict, "conflict", err.Error())
	case errors.As(err, &busy):
		httpx.Fail(w, http.StatusConflict, "scope_busy", err.Error())
	case errors.As(err, &keyBusy):
		httpx.Fail(w, http.StatusConflict, "key_busy", err.Error())
	case errors.As(err, &rows):
		httpx.Fail(w, http.StatusConflict, "owner_conflict", err.Error())
	case errors.As(err, &binds):
		var named []string
		hidden := 0
		for _, o := range binds.Owners {
			if id.ReadsAgency(o.Agency) {
				named = append(named, o.OwnerKind+" "+o.OwnerName)
			} else {
				hidden++
			}
		}
		msg := "already bound to the new label under the same name"
		if len(named) > 0 {
			msg += ": " + strings.Join(named, ", ")
		}
		if hidden > 0 {
			msg += fmt.Sprintf(" (and %d of another agency)", hidden)
		}
		httpx.Fail(w, http.StatusConflict, "reference_collision", msg+"; remove that binding first")
	default:
		httpx.Fail500(w, s.log, "db_error", err)
	}
}

// listsNotNull gives every nil list of a report an empty one, so the answer
// says [] (the spec requires them) and never null.
func listsNotNull(rep any) {
	switch r := rep.(type) {
	case *rename.ScopeReport:
		for _, l := range []*[]rename.Ref{&r.Jobs, &r.GitJobs, &r.LocalInventory, &r.AlreadyJobs} {
			if *l == nil {
				*l = []rename.Ref{}
			}
		}
		for _, l := range []*[]rename.RowRef{&r.Rows, &r.StopReaching, &r.AlreadyRows} {
			if *l == nil {
				*l = []rename.RowRef{}
			}
		}
	case *rename.KeyReport:
		for _, l := range []*[]rename.Ref{&r.LoginJobs, &r.HostRecords, &r.GitJobs, &r.Inventories, &r.AlreadyJobs} {
			if *l == nil {
				*l = []rename.Ref{}
			}
		}
		for _, l := range []*[]rename.BindingRef{&r.Bindings, &r.AlreadyBindings} {
			if *l == nil {
				*l = []rename.BindingRef{}
			}
		}
	}
}

// failGitFilesNamed is the refusal of a rename that Git job files would stop
// finding, without the person's word that they will change them (SR-Q5).
func failGitFilesNamed(w http.ResponseWriter, n int, what, old string) {
	files := "1 job file of a repository " + strings.Replace(what, "name ", "names ", 1)
	files = strings.Replace(files, "log in", "logs in", 1)
	if n != 1 {
		files = fmt.Sprintf("%d job files of a repository %s", n, what)
	}
	httpx.Fail(w, http.StatusConflict, "git_files_named", fmt.Sprintf(
		"%s %q and Cronomicon does not change files: send gitFilesChanged: true to rename it anyway, and change them", files, old))
}

const keyRenamedMeanwhile = "the key has been renamed or removed since it was read; open it again"

// keyLabelRead is a test seam: a key's edit calls it after it has read the
// key's label and before the transaction that writes, which is where another
// person's rename can land.
var keyLabelRead = func() {}

// holdKeyLabel holds a key's edit to the label it read: a write that matches
// the row only while it still carries that label, made first in the edit's
// transaction, so it also takes the write lock. False is a key renamed or
// removed since the read; the edit must stop, or it would write the old label
// back over the rename and leave what the rename moved naming a label no key
// has.
func holdKeyLabel(ctx context.Context, tx *sql.Tx, keyID, label string) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE ssh_credentials SET label = label WHERE id = ? AND label = ?`, keyID, label)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
