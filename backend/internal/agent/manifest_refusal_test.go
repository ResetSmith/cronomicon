package agent

import "testing"

// TestRefusalCodeIsOnlyAPlainReasonCode: a manifest refusal's code becomes the
// run's status reason (2.5.7 RK1), so only Cronomicon's own {"code": …} body
// with a plain reason code passes; a proxy's page or an odd code does not.
func TestRefusalCodeIsOnlyAPlainReasonCode(t *testing.T) {
	for body, want := range map[string]string{
		`{"code":"key_not_assigned","message":"the SSH key deploy is restricted"}`: "key_not_assigned",
		`{"code":"secret_injection_not_allowed","message":"x"}`:                    "secret_injection_not_allowed",
		`<html>404 Not Found</html>`:                                               "",
		`{"message":"no code"}`:                                                    "",
		`{"code":"Key Not Assigned"}`:                                              "",
		`{"code":"a\nb"}`:                                                          "",
		`{"code":"` + string(make([]byte, 65)) + `"}`:                              "",
	} {
		if got := refusalCode(body); got != want {
			t.Errorf("refusalCode(%q) = %q, want %q", body, got, want)
		}
	}
}
