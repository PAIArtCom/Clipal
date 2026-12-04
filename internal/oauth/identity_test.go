package oauth

import (
	"encoding/base64"
	"testing"

	"github.com/PAIArtCom/Clipal/internal/config"
)

func TestSameAccountIdentity_AllowsLegacyCodexCredentialWithoutAccountID(t *testing.T) {
	legacy := &Credential{
		Ref:      "codex-legacy-ref",
		Provider: config.OAuthProviderCodex,
		Email:    "sean@example.com",
	}
	incoming := &Credential{
		Ref:       "codex-sean-example-com",
		Provider:  config.OAuthProviderCodex,
		Email:     "sean@example.com",
		AccountID: "acct_123",
	}

	if !SameAccountIdentity(legacy, incoming) {
		t.Fatalf("expected legacy and incoming codex credentials to match")
	}
}

func TestCredentialUpdateMatchScore_RejectsCodexRefCollisionAcrossAccounts(t *testing.T) {
	existing := &Credential{
		Ref:       "codex-sean-example-com",
		Provider:  config.OAuthProviderCodex,
		Email:     "sean@example.com",
		AccountID: "acct_123",
	}
	incoming := &Credential{
		Ref:       "codex-sean-example-com",
		Provider:  config.OAuthProviderCodex,
		Email:     "sean@example.com",
		AccountID: "acct_456",
	}

	if got := credentialUpdateMatchScore(existing, incoming); got != credentialMatchNone {
		t.Fatalf("match score = %d, want %d", got, credentialMatchNone)
	}
}

func TestSameAccountIdentity_AllowsLegacyClaudeCredentialWithoutAccountID(t *testing.T) {
	legacy := &Credential{
		Ref:      "claude-legacy-ref",
		Provider: config.OAuthProviderClaude,
		Email:    "sean@example.com",
		Metadata: map[string]string{
			"organization_id": "org_123",
		},
	}
	incoming := &Credential{
		Ref:       "claude-sean-example-com",
		Provider:  config.OAuthProviderClaude,
		Email:     "sean@example.com",
		AccountID: "acct_123",
		Metadata: map[string]string{
			"organization_id": "org_123",
		},
	}

	if !SameAccountIdentity(legacy, incoming) {
		t.Fatalf("expected legacy and incoming claude credentials to match")
	}
}

func TestSameAccountIdentity_AllowsAntigravityCredentialWithoutProjectID(t *testing.T) {
	legacy := &Credential{
		Ref:      "gemini-legacy-ref",
		Provider: config.OAuthProviderAntigravity,
		Email:    "sean@example.com",
	}
	incoming := &Credential{
		Ref:       "gemini-sean-example-com-project-123",
		Provider:  config.OAuthProviderAntigravity,
		Email:     "sean@example.com",
		AccountID: "project-123",
		Metadata: map[string]string{
			"project_id": "project-123",
		},
	}

	if !SameAccountIdentity(legacy, incoming) {
		t.Fatalf("expected existing and incoming Antigravity credentials to match")
	}
}

func TestAntigravityIdentity_SeparatesUsersSharingSharedProjectID(t *testing.T) {
	userA := &Credential{
		Ref:       "antigravity-synccrafts-gmail-com-aicode-consumers",
		Provider:  config.OAuthProviderAntigravity,
		Email:     "synccrafts@gmail.com",
		AccountID: "111111111111111111111",
		Metadata: map[string]string{
			"user_id":    "111111111111111111111",
			"project_id": "aicode-consumers",
		},
	}
	userB := &Credential{
		Ref:       "antigravity-dnvspirit-gmail-com-aicode-consumers",
		Provider:  config.OAuthProviderAntigravity,
		Email:     "dnvspirit@gmail.com",
		AccountID: "222222222222222222222",
		Metadata: map[string]string{
			"user_id":    "222222222222222222222",
			"project_id": "aicode-consumers",
		},
	}
	if SameAccountIdentity(userA, userB) {
		t.Fatalf("different Antigravity users sharing project_id must not match")
	}
	if !accountIdentityConflict(userA, userB) {
		t.Fatalf("different Antigravity users sharing project_id must conflict")
	}
	if got := credentialUpdateMatchScore(userA, userB); got != credentialMatchNone {
		t.Fatalf("match score = %d, want 0", got)
	}
	if AccountIdentityKey(userA) == AccountIdentityKey(userB) {
		t.Fatalf("AccountIdentityKey collided: %q", AccountIdentityKey(userA))
	}

	// Without user_id (e.g. legacy or stripped /userinfo), distinct emails must still conflict.
	noSubA := &Credential{
		Ref:       "antigravity-synccrafts-gmail-com-aicode-consumers",
		Provider:  config.OAuthProviderAntigravity,
		Email:     "synccrafts@gmail.com",
		AccountID: "aicode-consumers",
		Metadata:  map[string]string{"project_id": "aicode-consumers"},
	}
	noSubB := &Credential{
		Ref:      "antigravity-dnvspirit-gmail-com-aicode-consumers",
		Provider: config.OAuthProviderAntigravity,
		Email:    "dnvspirit@gmail.com",
		Metadata: map[string]string{"project_id": "aicode-consumers"},
	}
	if SameAccountIdentity(noSubA, noSubB) || !accountIdentityConflict(noSubA, noSubB) || credentialUpdateMatchScore(noSubA, noSubB) != credentialMatchNone {
		t.Fatalf("legacy vs project-only different emails must conflict")
	}
	if SameAccountIdentity(noSubA, userB) || !accountIdentityConflict(noSubA, userB) || credentialUpdateMatchScore(noSubA, userB) != credentialMatchNone {
		t.Fatalf("legacy account and new user with different email must conflict")
	}
	if got := AccountIdentityKey(noSubA); got != "email:synccrafts@gmail.com" {
		t.Fatalf("legacy AccountIdentityKey = %q, want email:synccrafts@gmail.com", got)
	}

	// Same user upgrading from legacy AccountID=aicode-consumers to user_id must match.
	upgradedA := &Credential{
		Ref:       "antigravity-synccrafts-gmail-com-aicode-consumers",
		Provider:  config.OAuthProviderAntigravity,
		Email:     "synccrafts@gmail.com",
		AccountID: "111111111111111111111",
		Metadata: map[string]string{
			"user_id":    "111111111111111111111",
			"project_id": "aicode-consumers",
		},
	}
	if !SameAccountIdentity(noSubA, upgradedA) || accountIdentityConflict(noSubA, upgradedA) {
		t.Fatalf("expected legacy Antigravity account to match upgraded credential for the same email")
	}

	// Legacy bound identity verification for already-bound refs.
	if !ProviderBoundIdentityMatchesCredential("acct:aicode-consumers", userA) {
		t.Fatalf("expected legacy acct:<project_id> bound identity to be accepted for existing ref")
	}
	if ProviderBoundIdentityMatchesCredential("acct:other-project", userA) {
		t.Fatalf("expected mismatched project bound identity to be rejected")
	}
	if ProviderBoundIdentityMatchesCredential("acct:222222222222222222222", userA) {
		t.Fatalf("expected another user's sub bound identity to be rejected")
	}
	if !ProviderBoundIdentityMatchesCredential("email:synccrafts@gmail.com", userA) {
		t.Fatalf("expected normalized email:<email> bound identity to match existing ref")
	}
}

func TestAccountIdentity_CodexSharedTeamWorkspaceIsolation(t *testing.T) {
	alice := &Credential{
		Ref:       "codex-alice-co-ws-team",
		Provider:  config.OAuthProviderCodex,
		Email:     "alice@co.example",
		AccountID: "ws_team",
		Metadata: map[string]string{
			"chatgpt_user_id": "user_alice",
		},
	}
	bob := &Credential{
		Ref:       "codex-bob-co-ws-team",
		Provider:  config.OAuthProviderCodex,
		Email:     "bob@co.example",
		AccountID: "ws_team",
		Metadata: map[string]string{
			"chatgpt_user_id": "user_bob",
		},
	}
	if SameAccountIdentity(alice, bob) {
		t.Fatalf("expected different Codex users in same workspace not to match")
	}
	if !AccountIdentityConflict(alice, bob) || credentialUpdateMatchScore(alice, bob) != credentialMatchNone {
		t.Fatalf("expected AccountIdentityConflict for Codex users sharing workspace")
	}
	if AccountIdentityKey(alice) == AccountIdentityKey(bob) {
		t.Fatalf("AccountIdentityKey collided across shared Codex workspace: %q", AccountIdentityKey(alice))
	}

	// Legacy workspace-only credential matches same-email upgrade and legacy bound identity,
	// while conflicting with a different workspace member.
	legacyAlice := &Credential{
		Ref:       "codex-alice-co",
		Provider:  config.OAuthProviderCodex,
		Email:     "alice@co.example",
		AccountID: "ws_team",
	}
	if !SameAccountIdentity(legacyAlice, alice) || AccountIdentityConflict(legacyAlice, alice) {
		t.Fatalf("expected legacy Codex credential to match upgraded credential for same email")
	}
	if SameAccountIdentity(legacyAlice, bob) || !AccountIdentityConflict(legacyAlice, bob) {
		t.Fatalf("expected legacy Codex credential to conflict with another workspace member")
	}
	if !ProviderBoundIdentityMatchesCredential("acct:ws_team", alice) {
		t.Fatalf("expected legacy Codex acct:<workspace> bound identity to verify existing ref")
	}
}

func TestAccountIdentity_ClaudeSharedOrgIsolationAndLegacyFixes(t *testing.T) {
	alice := &Credential{
		Ref:      "claude-alice-co",
		Provider: config.OAuthProviderClaude,
		Email:    "alice@co.example",
		Metadata: map[string]string{"organization_id": "org_shared"},
	}
	bob := &Credential{
		Ref:      "claude-bob-co",
		Provider: config.OAuthProviderClaude,
		Email:    "bob@co.example",
		Metadata: map[string]string{"organization_id": "org_shared"},
	}
	if SameAccountIdentity(alice, bob) || !AccountIdentityConflict(alice, bob) {
		t.Fatalf("expected Claude members sharing org without account.uuid to conflict")
	}
	if AccountIdentityKey(alice) == AccountIdentityKey(bob) {
		t.Fatalf("Claude AccountIdentityKey collided on shared org: %q", AccountIdentityKey(alice))
	}
	if !ProviderBoundIdentityMatchesCredential("org:org_shared", alice) {
		t.Fatalf("expected legacy Claude org:<id> bound identity to verify existing ref")
	}

	// mergeCredentialForUpdate must preserve legacy project_id when upgrading AccountID to user_id.
	legacyAntigravity := &Credential{
		Ref:       "antigravity-synccrafts-gmail-com-aicode-consumers",
		Provider:  config.OAuthProviderAntigravity,
		Email:     "synccrafts@gmail.com",
		AccountID: "aicode-consumers",
	}
	incoming := &Credential{
		Ref:         "antigravity-synccrafts-gmail-com-aicode-consumers",
		Provider:    config.OAuthProviderAntigravity,
		Email:       "synccrafts@gmail.com",
		AccountID:   "111111111111111111111",
		AccessToken: "access-new",
		Metadata: map[string]string{
			"user_id": "111111111111111111111",
		},
	}
	merged := mergeCredentialForUpdate(legacyAntigravity, incoming)
	if merged.AccountID != "111111111111111111111" || AntigravityProjectID(merged) != "aicode-consumers" {
		t.Fatalf("mergeCredentialForUpdate lost project_id or user_id: account=%q meta=%v", merged.AccountID, merged.Metadata)
	}

	// googleIDTokenSubFromCredential falls back to metadata["id_token"].
	idPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"333333333333333333333","email":"c@gmail.com"}`))
	idToken := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." + idPayload + "."
	if got := googleIDTokenSubFromCredential(&Credential{
		Provider: config.OAuthProviderAntigravity,
		Metadata: map[string]string{"id_token": idToken},
	}); got != "333333333333333333333" {
		t.Fatalf("googleIDTokenSubFromCredential = %q, want 333333333333333333333", got)
	}
}
