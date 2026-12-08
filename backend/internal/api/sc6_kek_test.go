package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/secrets"
)

// 2.5.8 SC6 (found on screen): an installation with no KEK cannot seal a
// Cronomicon-managed CA's key; the route says so and what to do, never a
// bare 500.
func TestSC6_NoKEKIsSaid(t *testing.T) {
	rec := httptest.NewRecorder()
	(&Server{}).failSSHCA(rec, fmt.Errorf("create SSH CA: seal the CA's private key: %w", secrets.ErrNoKEK), nil)
	var body struct{ Code string }
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusConflict || body.Code != "kek_not_configured" {
		t.Errorf("no KEK = %d %s", rec.Code, rec.Body)
	}
}
