package proxy

import "testing"

func TestClaudeOAuthMetadataMatchesClaudeCodeRelease(t *testing.T) {
	if claudeOAuthAppVersion != "2.1.353" {
		t.Fatalf("claudeOAuthAppVersion = %q, want 2.1.353", claudeOAuthAppVersion)
	}
	if claudeOAuthUserAgent != "claude-cli/2.1.353 (external, sdk-cli)" {
		t.Fatalf("claudeOAuthUserAgent = %q", claudeOAuthUserAgent)
	}
	if claudeOAuthStainlessTimeout != "300" {
		t.Fatalf("claudeOAuthStainlessTimeout = %q, want 300", claudeOAuthStainlessTimeout)
	}
	if claudeOAuthStainlessPackageVersion != "0.128.0" {
		t.Fatalf("claudeOAuthStainlessPackageVersion = %q, want 0.128.0", claudeOAuthStainlessPackageVersion)
	}
	if claudeOAuthStainlessRuntimeVersion != "v26.15.1" {
		t.Fatalf("claudeOAuthStainlessRuntimeVersion = %q, want v26.15.1", claudeOAuthStainlessRuntimeVersion)
	}
	if got := claudeOAuthBillingVersionForText("hello"); got != "2.1.353.bca" {
		t.Fatalf("claudeOAuthBillingVersionForText(hello) = %q, want 2.1.353.bca", got)
	}
}
