package tool

import "testing"

func TestPreflightSecurityHasHighSeverity(t *testing.T) {
	if preflightSecurityHasHighSeverity([]string{"security: shell metacharacter detected", "injection: pipe usage"}) {
		t.Fatal("routine shell metacharacter notices must not be classified as high severity")
	}
	if !preflightSecurityHasHighSeverity([]string{"security: meta", "[high] destructive command"}) {
		t.Fatal("expected [high] notice to be classified as high severity")
	}
	if !preflightSecurityHasHighSeverity([]string{"[CRITICAL] rm -rf /"}) {
		t.Fatal("expected [CRITICAL] notice to be classified as high severity")
	}
}
