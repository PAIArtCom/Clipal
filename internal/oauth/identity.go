package oauth

import (
	"strings"

	"github.com/PAIArtCom/Clipal/internal/config"
)

type accountIdentityMatchScore int

const (
	accountIdentityNoMatch accountIdentityMatchScore = iota
	accountIdentityWeakMatch
	accountIdentityScopedMatch
	accountIdentityStrongMatch
)

const (
	credentialMatchNone     = 0
	credentialMatchRefBonus = 10
	credentialMatchStep     = 100
)

// SameAccountIdentity reports whether two credentials represent the same
// upstream OAuth account, even if their refs differ.
func SameAccountIdentity(a *Credential, b *Credential) bool {
	return sameAccountIdentityScore(a, b) > accountIdentityNoMatch
}

// AccountIdentityConflict reports whether two credentials positively belong to
// different upstream OAuth accounts.
func AccountIdentityConflict(a *Credential, b *Credential) bool {
	return accountIdentityConflict(a, b)
}

// AccountIdentityKey returns the normalized identity key used to recognize the
// same upstream OAuth account across credential refreshes and ref changes.
func AccountIdentityKey(cred *Credential) string {
	return canonicalAccountIdentityKey(cred)
}

// AntigravityProjectID returns the GCP companion project ID associated with an
// Antigravity credential, keeping legacy AccountID project storage separate
// from user identity.
func AntigravityProjectID(cred *Credential) string {
	return googleCredentialProjectID(cred)
}

// ProviderBoundIdentityMatchesCredential reports whether a provider's persisted
// oauth_identity matches cred for an already-bound oauth_ref. For legacy
// configs this also accepts normalized email:<email>, Antigravity
// acct:<project_id>, Codex acct:<account_id>, and Claude org:<org_id> ONLY when
// verifying an existing binding, never for cross-account relinking.
func ProviderBoundIdentityMatchesCredential(boundIdentity string, cred *Credential) bool {
	boundIdentity = normalizeIdentityString(boundIdentity)
	if boundIdentity == "" {
		return true
	}
	if cred == nil {
		return false
	}
	if boundIdentity == canonicalAccountIdentityKey(cred) {
		return true
	}
	if email := normalizeEmailIdentity(cred.Email); email != "" && boundIdentity == "email:"+email {
		return true
	}
	switch normalizeProvider(cred.Provider) {
	case config.OAuthProviderAntigravity:
		if projectID := normalizeIdentityString(googleCredentialProjectID(cred)); projectID != "" && boundIdentity == "acct:"+projectID {
			return true
		}
	case config.OAuthProviderCodex:
		if accountID := normalizeIdentityString(cred.AccountID); accountID != "" && boundIdentity == "acct:"+accountID {
			return true
		}
	case config.OAuthProviderClaude:
		if orgID := normalizeIdentityString(credentialMetadataValue(cred, "organization_id")); orgID != "" && boundIdentity == "org:"+orgID {
			return true
		}
	}
	return false
}

func sameAccountIdentityScore(a *Credential, b *Credential) accountIdentityMatchScore {
	if a == nil || b == nil {
		return accountIdentityNoMatch
	}
	if normalizeProvider(a.Provider) != normalizeProvider(b.Provider) {
		return accountIdentityNoMatch
	}

	switch normalizeProvider(a.Provider) {
	case config.OAuthProviderClaude:
		return sameClaudeAccountIdentityScore(a, b)
	case config.OAuthProviderCodex:
		return sameCodexAccountIdentityScore(a, b)
	case config.OAuthProviderAntigravity:
		return sameAntigravityAccountIdentityScore(a, b)
	default:
		return sameDefaultAccountIdentityScore(a, b)
	}
}

func mergeCredentialForUpdate(existing *Credential, incoming *Credential) *Credential {
	if incoming == nil {
		return nil
	}
	merged := incoming.Clone()
	if existing == nil {
		return merged
	}

	if ref := strings.TrimSpace(existing.Ref); ref != "" {
		merged.Ref = ref
	}
	if strings.TrimSpace(merged.Email) == "" {
		merged.Email = existing.Email
	}
	if strings.TrimSpace(merged.AccountID) == "" {
		if normalizeProvider(merged.Provider) == config.OAuthProviderAntigravity {
			merged.AccountID = antigravityUserID(existing)
		} else {
			merged.AccountID = existing.AccountID
		}
	}
	if strings.TrimSpace(merged.AccessToken) == "" {
		merged.AccessToken = existing.AccessToken
	}
	if strings.TrimSpace(merged.RefreshToken) == "" {
		merged.RefreshToken = existing.RefreshToken
	}
	if merged.ExpiresAt.IsZero() {
		merged.ExpiresAt = existing.ExpiresAt
	}
	if merged.LastRefresh.IsZero() {
		merged.LastRefresh = existing.LastRefresh
	}
	if len(existing.Metadata) > 0 {
		if merged.Metadata == nil {
			merged.Metadata = make(map[string]string, len(existing.Metadata))
		}
		for k, v := range existing.Metadata {
			if volatileCredentialMetadataKey(merged.Provider, k) {
				continue
			}
			if strings.TrimSpace(merged.Metadata[k]) == "" {
				merged.Metadata[k] = v
			}
		}
	}
	if normalizeProvider(merged.Provider) == config.OAuthProviderAntigravity {
		if googleCredentialProjectID(merged) == "" {
			if projectID := googleCredentialProjectID(existing); projectID != "" {
				if merged.Metadata == nil {
					merged.Metadata = make(map[string]string, 2)
				}
				merged.Metadata["project_id"] = projectID
			}
		}
		if userID := antigravityUserID(merged); userID != "" {
			merged.AccountID = userID
			if merged.Metadata == nil {
				merged.Metadata = make(map[string]string, 1)
			}
			merged.Metadata["user_id"] = userID
		}
	}
	return merged
}

func volatileCredentialMetadataKey(provider config.OAuthProvider, key string) bool {
	if normalizeProvider(provider) != config.OAuthProviderAntigravity {
		return false
	}
	switch strings.TrimSpace(key) {
	case "tier_id",
		"current_tier_id",
		"current_tier_name",
		"paid_tier_id",
		"paid_tier_name",
		"paid_credit_type",
		"paid_minimum_credit_amount_for_usage",
		"allowed_default_tier_id",
		"allowed_default_tier_name":
		return true
	default:
		return false
	}
}

func credentialUpdateMatchScore(existing *Credential, incoming *Credential) int {
	if existing == nil || incoming == nil {
		return credentialMatchNone
	}
	if accountIdentityConflict(existing, incoming) {
		return credentialMatchNone
	}

	score := int(sameAccountIdentityScore(existing, incoming)) * credentialMatchStep
	if strings.TrimSpace(existing.Ref) != "" && strings.TrimSpace(existing.Ref) == strings.TrimSpace(incoming.Ref) {
		score += credentialMatchRefBonus
	}
	return score
}

func sameDefaultAccountIdentityScore(a *Credential, b *Credential) accountIdentityMatchScore {
	accountA := normalizeIdentityString(a.AccountID)
	accountB := normalizeIdentityString(b.AccountID)
	if accountA != "" && accountB != "" {
		if accountA == accountB {
			return accountIdentityStrongMatch
		}
		return accountIdentityNoMatch
	}
	if sameEmailIdentity(a.Email, b.Email) {
		return accountIdentityWeakMatch
	}
	return accountIdentityNoMatch
}

func sameClaudeAccountIdentityScore(a *Credential, b *Credential) accountIdentityMatchScore {
	if claudeAccountIdentityConflict(a, b) {
		return accountIdentityNoMatch
	}
	accountA := normalizeIdentityString(a.AccountID)
	accountB := normalizeIdentityString(b.AccountID)
	if accountA != "" && accountB != "" {
		if accountA == accountB {
			return accountIdentityStrongMatch
		}
		return accountIdentityNoMatch
	}

	orgA := normalizeIdentityString(credentialMetadataValue(a, "organization_id"))
	orgB := normalizeIdentityString(credentialMetadataValue(b, "organization_id"))
	if orgA != "" && orgB != "" {
		if orgA == orgB {
			return accountIdentityScopedMatch
		}
		return accountIdentityNoMatch
	}

	if sameEmailIdentity(a.Email, b.Email) {
		return accountIdentityWeakMatch
	}
	return accountIdentityNoMatch
}

func sameCodexAccountIdentityScore(a *Credential, b *Credential) accountIdentityMatchScore {
	if codexAccountIdentityConflict(a, b) {
		return accountIdentityNoMatch
	}
	accountA := normalizeIdentityString(a.AccountID)
	accountB := normalizeIdentityString(b.AccountID)
	userA := codexUserID(a)
	userB := codexUserID(b)
	if accountA != "" && accountB != "" && accountA == accountB {
		if userA != "" && userB != "" {
			return accountIdentityStrongMatch
		}
		if sameEmailIdentity(a.Email, b.Email) || normalizeEmailIdentity(a.Email) == "" || normalizeEmailIdentity(b.Email) == "" {
			return accountIdentityStrongMatch
		}
		return accountIdentityNoMatch
	}
	if userA != "" && userB != "" && userA == userB {
		return accountIdentityScopedMatch
	}
	if sameEmailIdentity(a.Email, b.Email) {
		return accountIdentityWeakMatch
	}
	return accountIdentityNoMatch
}

func sameAntigravityAccountIdentityScore(a *Credential, b *Credential) accountIdentityMatchScore {
	userA := antigravityUserID(a)
	userB := antigravityUserID(b)
	if userA != "" && userB != "" {
		if userA == userB {
			return accountIdentityStrongMatch
		}
		return accountIdentityNoMatch
	}
	if sameEmailIdentity(a.Email, b.Email) {
		return accountIdentityWeakMatch
	}
	return accountIdentityNoMatch
}

func codexUserID(cred *Credential) string {
	if cred == nil {
		return ""
	}
	return normalizeIdentityString(firstNonEmpty(
		credentialMetadataValue(cred, "chatgpt_user_id"),
		credentialMetadataValue(cred, "user_id"),
	))
}

func antigravityUserID(cred *Credential) string {
	if cred == nil {
		return ""
	}
	if userID := normalizeIdentityString(credentialMetadataValue(cred, "user_id")); userID != "" {
		return userID
	}
	if sub := normalizeIdentityString(googleIDTokenSubFromCredential(cred)); sub != "" {
		return sub
	}
	accountID := normalizeIdentityString(cred.AccountID)
	if accountID == "" {
		return ""
	}
	projectID := normalizeIdentityString(firstNonEmpty(
		credentialMetadataValue(cred, "project_id"),
		credentialMetadataValue(cred, "requested_project_id"),
	))
	if projectID != "" && accountID == projectID {
		return ""
	}
	// Google Gaia IDs are all-numeric, whereas GCP project IDs contain letters/hyphens.
	// Legacy credentials stored the GCP project ID in AccountID.
	if validateGoogleProjectID(accountID) != nil {
		return accountID
	}
	return ""
}

func googleCredentialProjectID(cred *Credential) string {
	if cred == nil {
		return ""
	}
	if projectID := firstNonEmpty(
		credentialMetadataValue(cred, "project_id"),
		credentialMetadataValue(cred, "requested_project_id"),
	); projectID != "" {
		return projectID
	}
	accountID := strings.TrimSpace(cred.AccountID)
	if accountID == "" {
		return ""
	}
	if userID := credentialMetadataValue(cred, "user_id"); userID != "" && strings.EqualFold(accountID, userID) {
		return ""
	}
	if validateGoogleProjectID(accountID) == nil {
		return accountID
	}
	return ""
}

func credentialMetadataValue(cred *Credential, key string) string {
	if cred == nil || len(cred.Metadata) == 0 {
		return ""
	}
	return strings.TrimSpace(cred.Metadata[strings.TrimSpace(key)])
}

func sameEmailIdentity(a string, b string) bool {
	emailA := normalizeEmailIdentity(a)
	emailB := normalizeEmailIdentity(b)
	return emailA != "" && emailA == emailB
}

func accountIdentityConflict(a *Credential, b *Credential) bool {
	if a == nil || b == nil {
		return false
	}
	if normalizeProvider(a.Provider) != normalizeProvider(b.Provider) {
		return true
	}

	switch normalizeProvider(a.Provider) {
	case config.OAuthProviderClaude:
		return claudeAccountIdentityConflict(a, b)
	case config.OAuthProviderCodex:
		return codexAccountIdentityConflict(a, b)
	case config.OAuthProviderAntigravity:
		return antigravityAccountIdentityConflict(a, b)
	default:
		return defaultAccountIdentityConflict(a, b)
	}
}

func codexAccountIdentityConflict(a *Credential, b *Credential) bool {
	accountA := normalizeIdentityString(a.AccountID)
	accountB := normalizeIdentityString(b.AccountID)
	if accountA != "" && accountB != "" && accountA != accountB {
		return true
	}
	userA := codexUserID(a)
	userB := codexUserID(b)
	if userA != "" && userB != "" {
		return userA != userB
	}
	return conflictingEmailOnlyIdentity(a.Email, b.Email)
}

func antigravityAccountIdentityConflict(a *Credential, b *Credential) bool {
	userA := antigravityUserID(a)
	userB := antigravityUserID(b)
	if userA != "" && userB != "" {
		return userA != userB
	}
	return conflictingEmailOnlyIdentity(a.Email, b.Email)
}

func defaultAccountIdentityConflict(a *Credential, b *Credential) bool {
	accountA := normalizeIdentityString(a.AccountID)
	accountB := normalizeIdentityString(b.AccountID)
	if accountA != "" && accountB != "" && accountA != accountB {
		return true
	}
	if accountA == "" || accountB == "" {
		return conflictingEmailOnlyIdentity(a.Email, b.Email)
	}
	return false
}

func claudeAccountIdentityConflict(a *Credential, b *Credential) bool {
	accountA := normalizeIdentityString(a.AccountID)
	accountB := normalizeIdentityString(b.AccountID)
	if accountA != "" && accountB != "" {
		return accountA != accountB
	}

	orgA := normalizeIdentityString(credentialMetadataValue(a, "organization_id"))
	orgB := normalizeIdentityString(credentialMetadataValue(b, "organization_id"))
	if orgA != "" && orgB != "" && orgA != orgB {
		return true
	}

	return conflictingEmailOnlyIdentity(a.Email, b.Email)
}

func conflictingEmailOnlyIdentity(a string, b string) bool {
	emailA := normalizeEmailIdentity(a)
	emailB := normalizeEmailIdentity(b)
	return emailA != "" && emailB != "" && emailA != emailB
}

func canonicalAccountIdentityKey(cred *Credential) string {
	if cred == nil {
		return ""
	}

	switch normalizeProvider(cred.Provider) {
	case config.OAuthProviderClaude:
		if accountID := normalizeIdentityString(cred.AccountID); accountID != "" {
			return "acct:" + accountID
		}
		if orgID := normalizeIdentityString(credentialMetadataValue(cred, "organization_id")); orgID != "" {
			if email := normalizeEmailIdentity(cred.Email); email != "" {
				return "org:" + orgID + ":" + email
			}
			return "org:" + orgID
		}
	case config.OAuthProviderCodex:
		accountID := normalizeIdentityString(cred.AccountID)
		userID := codexUserID(cred)
		switch {
		case accountID != "" && userID != "":
			return "acct:" + accountID + ":" + userID
		case accountID != "":
			return "acct:" + accountID
		case userID != "":
			return "user:" + userID
		}
	case config.OAuthProviderAntigravity:
		if userID := antigravityUserID(cred); userID != "" {
			return "acct:" + userID
		}
	default:
		if accountID := normalizeIdentityString(cred.AccountID); accountID != "" {
			return "acct:" + accountID
		}
	}

	if email := normalizeEmailIdentity(cred.Email); email != "" {
		return "email:" + email
	}
	return ""
}

func normalizeEmailIdentity(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}

func normalizeIdentityString(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}
