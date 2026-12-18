package runner

import (
	"net/http"
	"strings"
	"testing"

	"github.com/ResetSmith/cronomicon/internal/runnerproto"
)

// 2.6.3: the refusal of a targeted shell run on a runner with its own
// inventory (409 target_local_inventory) comes BEFORE anything the manifest
// hands out or records: no secret value in the answer, no secret_uses row,
// no injection audit. The control run, the same run with no target, proves
// the fixture binds a secret that would have been delivered and recorded.
func TestTargetLocalInventoryRefusalHandsOutAndRecordsNothing(t *testing.T) {
	setup := func(t *testing.T, target string) (code int, body, secretVal string, uses, audited int) {
		t.Helper()
		svc := newTestService(t)
		enableInjection(svc)
		runnerID, tok := "runner-tli", "crn_run_tli"
		insertRunner(t, svc, runnerID, "tli", "online", []string{"bash"})
		bindRunnerToken(t, svc, tok, runnerID)
		var traceID string
		traceID, secretVal, _ = seedInjectionRun(t, svc, runnerID, runnerproto.ProtocolVersion, true)
		mustExec(t, svc, `UPDATE runners SET inventory = 'local' WHERE id = ?`, runnerID)
		if target != "" {
			mustExec(t, svc, `UPDATE runs SET target_host = ? WHERE id = ?`, target, traceID)
		}
		code, body = manifestRaw(t, svc, authSvc(t, svc), traceID, tok)
		_ = svc.db.QueryRow(`SELECT COUNT(*) FROM secret_uses WHERE trace_id = ?`, traceID).Scan(&uses)
		_ = svc.db.QueryRow(`SELECT COALESCE(injection_audited, 0) FROM runs WHERE id = ?`, traceID).Scan(&audited)
		return code, body, secretVal, uses, audited
	}

	code, body, secretVal, uses, audited := setup(t, "")
	if code != http.StatusOK || !strings.Contains(body, secretVal) || uses == 0 || audited == 0 {
		t.Fatalf("control (no target): code %d, value delivered %v, %d uses, audited %d; the fixture no longer binds a delivered secret",
			code, strings.Contains(body, secretVal), uses, audited)
	}

	code, body, secretVal, uses, audited = setup(t, "web1")
	if code != http.StatusConflict || !strings.Contains(body, "target_local_inventory") {
		t.Fatalf("a target host on a local-inventory runner = %d, want 409 target_local_inventory; body %s", code, body)
	}
	if strings.Contains(body, secretVal) {
		t.Error("the refusal's body carries the secret's value")
	}
	if uses != 0 {
		t.Errorf("%d secret uses recorded for a refused run, want 0", uses)
	}
	if audited != 0 {
		t.Error("a refused run was marked as injection-audited")
	}
}
