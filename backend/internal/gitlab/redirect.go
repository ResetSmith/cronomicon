package gitlab

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	plumbing "github.com/go-git/go-git/v5/plumbing"
	gogithttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// redirectHint is what to say of a transfer the remote answered with a
// redirect, or "" for any other failure (2.6.1 HO-13, question 294; ON-h).
//
// Cronomicon's guarded client never follows a redirect (SU-8: a redirect to
// another host would carry the token there), so a remote that redirects fails
// the connection's Test and every sync with go-git's bare "unexpected client
// error: unexpected requesting ... status code: 301". The commonest cause is
// a GitLab address without ".git": GitLab redirects /group/project to
// /group/project.git. Nothing rewrites the address: it is judged against the
// allowed hosts as it is written, so the person who wrote it changes it.
//
// go-git reports a status it has no error of its own for as a
// *plumbing.UnexpectedError around its *http.Err, which carries the response
// (and, through it, the redirect's Location). UnexpectedError has no Unwrap,
// so it is taken apart here by hand.
func redirectHint(err error) string {
	var ue *plumbing.UnexpectedError
	if !errors.As(err, &ue) || ue.Err == nil {
		return ""
	}
	var he *gogithttp.Err
	if !errors.As(ue.Err, &he) || he.Response == nil {
		return ""
	}
	code := he.Response.StatusCode
	if code < 300 || code > 399 {
		return ""
	}
	msg := fmt.Sprintf("the repository's address answered with a redirect (status %d), which Cronomicon does not follow", code)
	if to := redirectTarget(he); to != "" {
		msg += ": it points to " + to + ", so give that address instead"
	}
	return msg + ". For GitLab, end the address with .git"
}

// redirectTarget is the repository address a redirect points at: its
// Location, resolved against the request, without the smart-HTTP path git
// asked for (/info/refs) and its query. "" when there is none.
func redirectTarget(he *gogithttp.Err) string {
	loc := strings.TrimSpace(he.Response.Header.Get("Location"))
	if loc == "" {
		return ""
	}
	u, err := url.Parse(loc)
	if err != nil {
		return ""
	}
	if he.Response.Request != nil && he.Response.Request.URL != nil {
		u = he.Response.Request.URL.ResolveReference(u)
	}
	u.RawQuery, u.Fragment, u.User = "", "", nil
	u.Path = strings.TrimSuffix(u.Path, "/info/refs")
	u.RawPath = ""
	return u.String()
}

// withRedirectHint puts the hint in front of a transfer's error that is a
// redirect, and returns any other error as it is.
func withRedirectHint(err error) error {
	if hint := redirectHint(err); hint != "" {
		return fmt.Errorf("%s: %w", hint, err)
	}
	return err
}
