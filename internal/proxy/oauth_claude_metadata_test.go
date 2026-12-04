package proxy

import "testing"

func TestClaudeOAuthMetadataMatchesClaudeCodeRelease(t *testing.T) {
	if claudeOAuthAppVersion != "2.1.336" {
		t.Fatalf("claudeOAuthAppVersion = %q, want 2.1.336", claudeOAuthAppVersion)
	}
	if claudeOAuthUserAgent != "claude-cli/2.1.336 (external, sdk-cli)" {
		t.Fatalf("claudeOAuthUserAgent = %q", claudeOAuthUserAgent)
	}
	if claudeOAuthStainlessTimeout != "300" {
		t.Fatalf("claudeOAuthStainlessTimeout = %q, want 300", claudeOAuthStainlessTimeout)
	}
	if claudeOAuthStainlessPackageVersion != "0.128.0" {
		t.Fatalf("claudeOAuthStainlessPackageVersion = %q, want 0.128.0", claudeOAuthStainlessPackageVersion)
	}
	if claudeOAuthStainlessRuntimeVersion != "v26.14.0" {
		t.Fatalf("claudeOAuthStainlessRuntimeVersion = %q, want v26.14.0", claudeOAuthStainlessRuntimeVersion)
	}
	if got := claudeOAuthBillingVersionForText("hello"); got != "2.1.336.bc3" {
		t.Fatalf("claudeOAuthBillingVersionForText(hello) = %q, want 2.1.336.bc3", got)
	}
}
