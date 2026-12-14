package gitlab

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"strings"
	"time"

	"github.com/ResetSmith/cronomicon/internal/repoid"
	"github.com/ResetSmith/cronomicon/internal/secrets"
	"github.com/ResetSmith/cronomicon/internal/settings"
)

// webhookSecrets is every secret a delivery to THIS repository may carry, and
// the repository's recorded kind (2.6.1 HO-17; "" when the row could not be
// read). If CRONOMICON_GITLAB_WEBHOOK_SECRET is set, it is the only secret.
// Otherwise the active secret and, while the overlap window lasts, the
// previous one, both stored in the database (encrypted using KEK).
//
// The environment's secret and the secret read at start-up are Global's
// repository's alone (GR-21): they are scalar, and a second repository that
// honoured them would open its webhook to whoever holds Global's secret.
//
// The row is read in every case, so that a delivery takes the same read
// whatever the answer is.
func (s *Service) webhookSecrets(ctx context.Context) (out []string, kind string) {
	bootSecret := ""
	if s.repo() == repoid.Global {
		bootSecret = s.webhookSecret
	}
	row := s.db.QueryRowContext(ctx, `
		SELECT webhook_secret_enc, webhook_secret_prev_enc, webhook_overlap_until, kind
		FROM git_repos WHERE id=?`, s.repo())
	var secretEnc, prevEnc, overlapUntil, kindCol sql.NullString
	rowErr := row.Scan(&secretEnc, &prevEnc, &overlapUntil, &kindCol)
	kind = kindCol.String

	// 1. Env var override.
	if envSecret := settings.EnvWebhookSecret(s.repo()); envSecret != "" {
		return []string{envSecret}, kind
	}
	if rowErr != nil {
		// Fallback to the static secret loaded at boot if the read fails or
		// finds no row.
		if bootSecret != "" {
			out = append(out, bootSecret)
		}
		return out, kind
	}

	// 2. The active secret.
	if secretEnc.Valid && secretEnc.String != "" && s.Cfg != nil {
		decrypted, err := secrets.DecryptSetting(s.Cfg, secrets.SettingsBinding(secrets.LabelGitWebhookSecret, s.repo()), secretEnc.String)
		if err == nil && decrypted != "" {
			out = append(out, decrypted)
		}
	} else if bootSecret != "" {
		// No active secret in the database: the boot secret is accepted.
		out = append(out, bootSecret)
	}

	// 3. The previous secret, inside the overlap window.
	if prevEnc.Valid && prevEnc.String != "" && overlapUntil.Valid && overlapUntil.String != "" && s.Cfg != nil {
		expiry, err := time.Parse(time.RFC3339, overlapUntil.String)
		if err == nil && time.Now().UTC().Before(expiry) {
			decryptedPrev, err := secrets.DecryptSetting(s.Cfg, secrets.SettingsBinding(secrets.LabelGitWebhookSecretPrev, s.repo()), prevEnc.String)
			if err == nil && decryptedPrev != "" {
				out = append(out, decryptedPrev)
			}
		}
	}
	return out, kind
}

// ValidateWebhookToken validates a GitLab delivery's X-Gitlab-Token against
// THIS repository's secret set (webhookSecrets), in constant time per secret
// (PP-L10). A repository recorded as GitHub's takes no GitLab delivery: it is
// answered as a wrong token is (2.6.1, question 292).
func (s *Service) ValidateWebhookToken(ctx context.Context, token string) bool {
	set, kind := s.webhookSecrets(ctx)
	ok := false
	for _, secret := range set {
		if subtle.ConstantTimeCompare([]byte(token), []byte(secret)) == 1 {
			ok = true
		}
	}
	return ok && kind != settings.RepoKindGitHub
}

// MaxGitHubDelivery bounds the body of a GitHub delivery: GitHub caps a
// payload at 25 MB, and the signature is over the whole body.
const MaxGitHubDelivery = 25 << 20

// githubBodyDeadline is how long a GitHub delivery's body may take to arrive,
// from when its headers have been read. A variable for this package's tests.
var githubBodyDeadline = 30 * time.Second

// githubSignatureShaped reports whether an X-Hub-Signature-256 is of the shape
// GitHub sends: "sha256=" and the 64 hex digits of an HMAC-SHA256. Whether it
// is the right one is known only once the body is read.
func githubSignatureShaped(signature string) bool {
	hexPart, ok := strings.CutPrefix(strings.TrimSpace(signature), "sha256=")
	if !ok || len(hexPart) != 2*sha256.Size {
		return false
	}
	_, err := hex.DecodeString(hexPart)
	return err == nil
}

// errDeliveryTooLarge is a GitHub delivery's body over MaxGitHubDelivery.
var errDeliveryTooLarge = errors.New("the delivery's body is larger than a GitHub payload may be")

// ValidateWebhookSignature validates a GitHub delivery (2.6.1 HO-12): its
// X-Hub-Signature-256, "sha256=" and the hex HMAC-SHA256 of the raw body under
// the hook's secret, against each of THIS repository's secrets. The body is
// streamed through one HMAC per secret, under MaxGitHubDelivery, and is not
// parsed: GitHub signs the bytes it sends, whichever content type the hook
// has. A repository not recorded as GitHub's takes no GitHub delivery, and is
// told after the body is read, so that a delivery to the wrong route takes the
// work a wrong signature does (question 292).
func (s *Service) ValidateWebhookSignature(ctx context.Context, body io.Reader, signature string) (bool, error) {
	set, kind := s.webhookSecrets(ctx)
	ok, err := verifyGitHubSignature(set, body, signature)
	return ok && kind == settings.RepoKindGitHub, err
}

// verifyGitHubSignature reads body once under MaxGitHubDelivery through an
// HMAC-SHA256 per secret and reports whether signature ("sha256=<hex>") is one
// of them. With no secret, or a signature that is not of that shape, the body
// is still read (through an HMAC under an empty key) and the answer is no.
func verifyGitHubSignature(set []string, body io.Reader, signature string) (bool, error) {
	want, shaped := strings.CutPrefix(strings.TrimSpace(signature), "sha256=")
	got, err := hex.DecodeString(want)
	if err != nil || len(got) != sha256.Size {
		shaped = false
	}
	keys := set
	if len(keys) == 0 {
		keys = []string{""}
	}
	macs := make([]hash.Hash, len(keys))
	writers := make([]io.Writer, len(keys))
	for i, k := range keys {
		macs[i] = hmac.New(sha256.New, []byte(k))
		writers[i] = macs[i]
	}
	n, err := io.Copy(io.MultiWriter(writers...), io.LimitReader(body, MaxGitHubDelivery+1))
	if err != nil {
		return false, err
	}
	if n > MaxGitHubDelivery {
		return false, errDeliveryTooLarge
	}
	ok := false
	for i := range macs {
		if hmac.Equal(macs[i].Sum(nil), got) && len(set) > 0 && shaped {
			ok = true
		}
	}
	return ok, nil
}
