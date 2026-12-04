package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PAIArtCom/Clipal/internal/config"
	"github.com/PAIArtCom/Clipal/internal/oauth"
)

type authProbeClaudeClient struct {
	refreshedAccountID string
}

func (c *authProbeClaudeClient) Provider() config.OAuthProvider { return config.OAuthProviderClaude }
func (c *authProbeClaudeClient) StartLogin(time.Time, time.Duration) (*oauth.LoginSession, error) {
	return nil, nil
}
func (c *authProbeClaudeClient) ExchangeSessionCode(context.Context, *oauth.LoginSession, string) (*oauth.Credential, error) {
	return nil, nil
}
func (c *authProbeClaudeClient) Refresh(_ context.Context, cred *oauth.Credential) (*oauth.Credential, error) {
	if c.refreshedAccountID == "" {
		return nil, nil
	}
	refreshed := cred.Clone()
	refreshed.AccountID = c.refreshedAccountID
	refreshed.AccessToken = "refreshed-access"
	refreshed.ExpiresAt = time.Now().Add(time.Hour)
	refreshed.LastRefresh = time.Now()
	return refreshed, nil
}
func (c *authProbeClaudeClient) WithHTTPClient(*http.Client) oauth.ProviderClient { return c }
func (c *authProbeClaudeClient) FetchUsage(context.Context, *oauth.Credential) (*oauth.ClaudeUsageDetails, error) {
	return &oauth.ClaudeUsageDetails{PlanType: "test"}, nil
}

func accountEnvironmentAPI(t *testing.T) (*Handler, *oauth.Credential) {
	t.Helper()
	dir := t.TempDir()
	h := NewHandler(dir, "test", nil)
	if err := os.WriteFile(filepath.Join(dir, "claude.yaml"), []byte("providers:\n  - name: account\n    proxy_mode: direct\n    auth_type: oauth\n    oauth_provider: claude\n    oauth_ref: owner\n    priority: 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cred := &oauth.Credential{Provider: config.OAuthProviderClaude, Ref: "owner", AccountID: "account-id", AccessToken: "secret-access", RefreshToken: "secret-refresh", Metadata: map[string]string{"country_code": "JP"}}
	if err := h.api.oauth.Store().Save(cred); err != nil {
		t.Fatal(err)
	}
	return h, cred
}

func TestProxyDiagnosticsPublicDoHIsOptInAndNonBlocking(t *testing.T) {
	for _, dns := range []string{"auto", "system", "cloudflare", "google"} {
		for _, enabled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/optional=%t", dns, enabled), func(t *testing.T) {
				h, cred := accountEnvironmentAPI(t)
				_, err := h.api.oauth.Store().UpdateEnvironment(cred.Provider, cred.Ref, &oauth.RequestEnvironment{Country: "JP", Timezone: "Asia/Tokyo", Source: "user", DNS: dns})
				if err != nil {
					t.Fatal(err)
				}
				var queries atomic.Int32
				body := `{"ip":"203.0.113.2","country_code":"US","timezone":{"id":"America/New_York"}}`
				// Stub anonymous HTTP targets and reject every public DoH tunnel.
				// No DNS service or authenticated upstream is contacted by this test.
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Authorization") != "" || r.Header.Get("Accept-Language") != "" {
						t.Error("diagnostic leaked account headers")
					}
					if r.Method == http.MethodConnect {
						if r.Host == "cloudflare-dns.com:443" || r.Host == "dns.google:443" {
							queries.Add(1)
							w.WriteHeader(http.StatusServiceUnavailable)
							return
						}
						hijacker, ok := w.(http.Hijacker)
						if !ok {
							t.Error("test proxy does not support HTTP CONNECT")
							w.WriteHeader(http.StatusInternalServerError)
							return
						}
						conn, rw, err := hijacker.Hijack()
						if err != nil {
							t.Error(err)
							return
						}
						defer func() { _ = conn.Close() }()
						_, _ = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
						_ = rw.Flush()
						request, err := http.ReadRequest(rw.Reader)
						if err != nil || request.Header.Get("Authorization") != "" {
							t.Error("invalid anonymous target request")
							return
						}
						_, _ = fmt.Fprintf(rw, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
						_ = rw.Flush()
						return
					}
					_, _ = w.Write([]byte(body))
				}))
				defer server.Close()
				cfg := "providers:\n  - name: account\n    auth_type: oauth\n    oauth_provider: claude\n    oauth_ref: owner\n    proxy_mode: custom\n    proxy_url: " + server.URL + "\n    priority: 1\n"
				if err := os.WriteFile(filepath.Join(h.api.configDir, "claude.yaml"), []byte(cfg), 0600); err != nil {
					t.Fatal(err)
				}
				originalTarget, originalURLs := diagnosticTarget, diagnosticExitURLs
				diagnosticTarget = func(config.OAuthProvider) string { return "http://model.example/" }
				diagnosticExitURLs = []string{"http://reference.example/"}
				defer func() { diagnosticTarget, diagnosticExitURLs = originalTarget, originalURLs }()
				files, _ := filepath.Glob(filepath.Join(h.api.configDir, "oauth", "claude", "*.json"))
				before, _ := os.ReadFile(files[0])
				payload := fmt.Sprintf(`{"check_doh":%t}`, enabled)
				req := httptest.NewRequest(http.MethodPost, "/api/providers/claude/account/oauth-diagnostics", strings.NewReader(payload))
				w := httptest.NewRecorder()
				h.api.HandleProviderDiagnostics(w, req)
				var report consistencyReport
				if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
					t.Fatal(err)
				}
				if w.Code != http.StatusOK || report.TargetStatus != 200 || report.ExitIP != "203.0.113.2" || report.Routing.ConnectMode != "proxy_hostname" {
					t.Fatalf("optional query blocked connection checks: %+v", report)
				}
				found := false
				for _, check := range report.Checks {
					if check.Name == "doh_reference" {
						found = true
						if check.Status != "pending" {
							t.Fatal("failed reference falsely verified")
						}
					}
				}
				if found != enabled || (queries.Load() > 0) != enabled {
					t.Fatal("public DoH was not opt-in")
				}
				if enabled {
					want := int32(2)
					if dns == "cloudflare" || dns == "google" {
						want = 1
					}
					if queries.Load() != want {
						t.Fatalf("queries=%d want=%d", queries.Load(), want)
					}
				}
				after, _ := os.ReadFile(files[0])
				if !bytes.Equal(before, after) {
					t.Fatal("diagnostic changed account identity, preferences or tokens")
				}
			})
		}
	}
}

func TestProviderDiagnosticsAuthProbeAddsScopedEvidence(t *testing.T) {
	h, cred := accountEnvironmentAPI(t)
	h.api.oauth = oauth.NewService(h.api.configDir, oauth.WithProviderClient(&authProbeClaudeClient{}))
	if err := h.api.oauth.Store().Save(cred); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	oldTarget, oldExit := diagnosticTarget, diagnosticExitURLs
	diagnosticTarget = func(config.OAuthProvider) string { return server.URL }
	diagnosticExitURLs = nil
	defer func() { diagnosticTarget, diagnosticExitURLs = oldTarget, oldExit }()

	w := httptest.NewRecorder()
	h.api.HandleProviderDiagnostics(w, httptest.NewRequest(http.MethodPost, "/api/providers/claude/account/oauth-diagnostics", strings.NewReader(`{"check_auth":true}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var report consistencyReport
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if !hasEnvironmentEvidence(report.AccountEnvironment.Evidence, oauth.EnvironmentEvidenceVerified, oauth.EnvironmentEvidenceScopeOAuthAuth) {
		t.Fatalf("evidence=%+v", report.AccountEnvironment.Evidence)
	}
}

func TestProviderDiagnosticsAuthProbeReportsRefreshedAccountEnvironment(t *testing.T) {
	h, original := accountEnvironmentAPI(t)
	if err := h.api.oauth.Store().Delete(original.Provider, original.Ref); err != nil {
		t.Fatal(err)
	}
	legacy := &oauth.Credential{
		Provider:     config.OAuthProviderClaude,
		Ref:          original.Ref,
		AccessToken:  "legacy-access",
		RefreshToken: "legacy-refresh",
		ExpiresAt:    time.Now().Add(-time.Hour),
	}
	if err := h.api.oauth.Store().Save(legacy); err != nil {
		t.Fatal(err)
	}
	h.api.oauth = oauth.NewService(h.api.configDir, oauth.WithProviderClient(&authProbeClaudeClient{refreshedAccountID: "refreshed-account"}))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/exit" {
			_, _ = w.Write([]byte(`{"ip":"203.0.113.10","country_code":"US","timezone":{"id":"America/New_York"}}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	oldTarget, oldExit := diagnosticTarget, diagnosticExitURLs
	diagnosticTarget = func(config.OAuthProvider) string { return server.URL + "/target" }
	diagnosticExitURLs = []string{server.URL + "/exit"}
	defer func() { diagnosticTarget, diagnosticExitURLs = oldTarget, oldExit }()

	w := httptest.NewRecorder()
	h.api.HandleProviderDiagnostics(w, httptest.NewRequest(http.MethodPost, "/api/providers/claude/account/oauth-diagnostics", strings.NewReader(`{"check_auth":true}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var report consistencyReport
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	saved, err := h.api.oauth.Load(config.OAuthProviderClaude, original.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if report.AccountEnvironment.Identity.Key != saved.AccountIdentity().Key || report.Environment.DeviceID != saved.Environment.DeviceID {
		t.Fatalf("report environment=%+v saved identity=%+v environment=%+v", report.AccountEnvironment, saved.AccountIdentity(), saved.Environment)
	}
	for _, check := range report.Checks {
		if check.Name == "identity_source" {
			t.Fatalf("stale identity source check after refresh: %+v", report.Checks)
		}
	}
	if !hasEnvironmentEvidence(report.AccountEnvironment.Evidence, oauth.EnvironmentEvidenceVerified, oauth.EnvironmentEvidenceScopeOAuthAuth) {
		t.Fatalf("evidence=%+v", report.AccountEnvironment.Evidence)
	}
}

func TestProviderDiagnosticsRejectsStrictOrMalformedOptions(t *testing.T) {
	h, _ := accountEnvironmentAPI(t)
	for _, body := range []string{`{"strict_doh":true}`, `{"check_doh":"yes"}`, `{"check_doh":true}{}`, `{"check_doh":`} {
		w := httptest.NewRecorder()
		h.api.HandleProviderDiagnostics(w, httptest.NewRequest(http.MethodPost, "/api/providers/claude/account/oauth-diagnostics", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest {
			t.Fatal("unsupported diagnostic policy accepted")
		}
	}
}

func TestProviderEnvironmentRoutesValidatePersistAndRedact(t *testing.T) {
	h, cred := accountEnvironmentAPI(t)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	path := "/api/providers/claude/account/oauth-environment"
	call := func(method, body string, csrf bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:3210"
		if csrf {
			req.Header.Set("X-Clipal-UI", "1")
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	if w := call(http.MethodPut, `{"country":"US"}`, false); w.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF status=%d", w.Code)
	}
	if w := call(http.MethodPut, `{"country":"US","dns":"google"}`, true); w.Code != http.StatusBadRequest {
		t.Fatalf("environment accepted an unsupported DNS edit: %d", w.Code)
	}
	w := call(http.MethodGet, "", false)
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	var result environmentResponse
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Environment.DeviceID != cred.Environment.DeviceID || !result.Environment.NeedsConfirmation || result.Environment.Country != "" || result.UpstreamRegion["country_code"] != "JP" || result.Environment.DNS != "auto" {
		t.Fatalf("environment=%+v", result.Environment)
	}
	if result.AccountEnvironment.Identity.Key != result.AccountIdentity || result.AccountEnvironment.State != oauth.EnvironmentStateNeedsConfirmation || result.AccountEnvironment.Request.DeviceID != result.Environment.DeviceID {
		t.Fatalf("account environment=%+v", result.AccountEnvironment)
	}
	if bytes.Contains(w.Body.Bytes(), []byte("secret-access")) || bytes.Contains(w.Body.Bytes(), []byte("refresh_token")) {
		t.Fatal("environment API exposed tokens")
	}

	options := map[string]string{"country": "US", "timezone": "America/New_York", "account_identity": result.AccountIdentity}
	raw, _ := json.Marshal(options)
	if w := call(http.MethodPut, string(raw)+`{}`, true); w.Code != http.StatusBadRequest {
		t.Fatal("trailing JSON accepted")
	}
	if w := call(http.MethodPut, string(raw), true); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	saved, err := h.api.oauth.Load(cred.Provider, cred.Ref)
	if err != nil || saved.Environment.Source != "user" || saved.Environment.NeedsConfirmation || saved.Environment.Timezone != "America/New_York" {
		t.Fatal("confirmation was not persisted")
	}
	options["timezone"] = "UTC-5"
	raw, _ = json.Marshal(options)
	if w := call(http.MethodPut, string(raw), true); w.Code != http.StatusBadRequest {
		t.Fatal("invalid timezone accepted")
	}
	options["timezone"] = "America/New_York"
	options["account_identity"] = "different-account"
	raw, _ = json.Marshal(options)
	if w := call(http.MethodPut, string(raw), true); w.Code != http.StatusConflict {
		t.Fatal("stale account edit accepted")
	}

}

func TestTokenOnlyLegacyAccountCanConfirmRequestRegion(t *testing.T) {
	h, cred := accountEnvironmentAPI(t)
	cred.AccountID = ""
	cred.Environment = nil
	files, err := filepath.Glob(filepath.Join(h.api.configDir, "oauth", "claude", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("credential files: %v %v", files, err)
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(files[0], raw, 0600); err != nil {
		t.Fatal(err)
	}
	path := "/api/providers/claude/account/oauth-environment"
	w := httptest.NewRecorder()
	h.api.HandleProviderEnvironment(w, httptest.NewRequest(http.MethodGet, path, nil))
	var result environmentResponse
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusOK {
		t.Fatalf("read environment: %s %v", w.Body.String(), err)
	}
	if result.AccountIdentity == "" || result.Environment.DeviceID != oauth.AccountDeviceID(cred) || !result.Environment.NeedsConfirmation {
		t.Fatal("token-only account has no usable stable editing identity")
	}
	options, _ := json.Marshal(map[string]string{"country": "JP", "timezone": "Asia/Tokyo", "account_identity": result.AccountIdentity})
	w = httptest.NewRecorder()
	h.api.HandleProviderEnvironment(w, httptest.NewRequest(http.MethodPut, path, bytes.NewReader(options)))
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	saved, err := h.api.oauth.Load(cred.Provider, cred.Ref)
	if err != nil || saved.Environment.NeedsConfirmation || saved.Environment.Source != "user" || saved.Environment.Country != "JP" || saved.Environment.DeviceID != result.Environment.DeviceID || saved.AccessToken != cred.AccessToken || saved.RefreshToken != cred.RefreshToken {
		t.Fatalf("confirmation changed identity/tokens or failed: %v", err)
	}
	// The fallback is only for environment editing, never a provider link identity.
	if oauth.AccountIdentityKey(saved) != "" {
		t.Fatal("environment confirmation changed provider identity semantics")
	}
}

func TestProviderDiagnosticsDoesNotInferTargetExitOrAccountRegion(t *testing.T) {
	h, cred := accountEnvironmentAPI(t)
	_, err := h.api.oauth.Store().UpdateEnvironment(cred.Provider, cred.Ref, &oauth.RequestEnvironment{Country: "JP", Timezone: "Asia/Tokyo", Source: "user", DNS: "system"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("diagnostic leaked credentials")
		}
		ioBody := `{"ip":"203.0.113.2","country_code":"US","timezone":{"id":"America/New_York"}}`
		_, _ = w.Write([]byte(ioBody))
	}))
	defer server.Close()
	originalTarget := diagnosticTarget
	diagnosticTarget = func(config.OAuthProvider) string { return server.URL + "/target" }
	defer func() { diagnosticTarget = originalTarget }()
	original := diagnosticExitURLs
	diagnosticExitURLs = []string{server.URL}
	defer func() { diagnosticExitURLs = original }()
	req := httptest.NewRequest(http.MethodPost, "/api/providers/claude/account/oauth-diagnostics", nil)
	w := httptest.NewRecorder()
	h.api.HandleProviderDiagnostics(w, req)
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	var report consistencyReport
	_ = json.Unmarshal(w.Body.Bytes(), &report)
	found := false
	for _, check := range report.Checks {
		if check.Name == "network_exit" && check.Status == "pending" {
			found = true
		}
		if check.Name == "network_exit" && check.Status == "ok" {
			t.Fatal("target exit falsely verified")
		}
		if check.Name == "dns" && check.Status == "ok" {
			t.Fatal("system DNS was falsely verified")
		}
	}
	if !found || report.ExitIP != "203.0.113.2" || report.ObservationSource != server.URL || report.TargetStatus != 200 || report.BootstrapDNS != "DoH is not used" {
		t.Fatalf("report=%+v", report)
	}
	if !hasEnvironmentEvidence(report.AccountEnvironment.Evidence, oauth.EnvironmentEvidenceObserved, oauth.EnvironmentEvidenceScopeTargetConnection) || !hasEnvironmentEvidence(report.AccountEnvironment.Evidence, oauth.EnvironmentEvidenceObserved, oauth.EnvironmentEvidenceScopeReferenceExit) {
		t.Fatalf("diagnostic evidence=%+v", report.AccountEnvironment.Evidence)
	}
	stored, err := h.api.oauth.Load(cred.Provider, cred.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Environment.Country != "JP" {
		t.Fatal("diagnostic rewrote account region")
	}
}

func TestProviderDiagnosticsMarksBlockedTargetEvidence(t *testing.T) {
	h, _ := accountEnvironmentAPI(t)
	originalTarget, originalURLs := diagnosticTarget, diagnosticExitURLs
	diagnosticTarget = func(config.OAuthProvider) string { return "http://127.0.0.1:1/" }
	diagnosticExitURLs = []string{"http://127.0.0.1:1/"}
	defer func() {
		diagnosticTarget, diagnosticExitURLs = originalTarget, originalURLs
	}()

	w := httptest.NewRecorder()
	h.api.HandleProviderDiagnostics(w, httptest.NewRequest(http.MethodPost, "/api/providers/claude/account/oauth-diagnostics", nil))
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	var report consistencyReport
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.TargetStatus != 0 || !hasEnvironmentEvidence(report.AccountEnvironment.Evidence, oauth.EnvironmentEvidenceBlocked, oauth.EnvironmentEvidenceScopeTargetConnection) {
		t.Fatalf("blocked report=%+v", report)
	}
}

func TestProviderDiagnosticsScopesReferenceEvidenceWhenTargetIsBlocked(t *testing.T) {
	h, _ := accountEnvironmentAPI(t)
	reference := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ip":"203.0.113.2","country_code":"US","timezone":{"id":"America/New_York"}}`))
	}))
	defer reference.Close()
	originalTarget, originalURLs := diagnosticTarget, diagnosticExitURLs
	diagnosticTarget = func(config.OAuthProvider) string { return "http://127.0.0.1:1/" }
	diagnosticExitURLs = []string{reference.URL}
	defer func() {
		diagnosticTarget, diagnosticExitURLs = originalTarget, originalURLs
	}()

	w := httptest.NewRecorder()
	h.api.HandleProviderDiagnostics(w, httptest.NewRequest(http.MethodPost, "/api/providers/claude/account/oauth-diagnostics", nil))
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	var report consistencyReport
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.TargetStatus != 0 || report.ExitIP != "203.0.113.2" || !hasEnvironmentEvidence(report.AccountEnvironment.Evidence, oauth.EnvironmentEvidenceObserved, oauth.EnvironmentEvidenceScopeReferenceExit) || !hasEnvironmentEvidence(report.AccountEnvironment.Evidence, oauth.EnvironmentEvidenceBlocked, oauth.EnvironmentEvidenceScopeTargetConnection) {
		t.Fatalf("reference report=%+v", report)
	}
}

func TestAntigravityLegacyBoundIdentityCanReadEnvironment(t *testing.T) {
	dir := t.TempDir()
	h := NewHandler(dir, "test", nil)
	if err := os.WriteFile(filepath.Join(dir, "google.yaml"), []byte(`providers:
  - name: antigravity-synccrafts-gmail-com-aicode-consumers
    auth_type: oauth
    oauth_provider: antigravity
    oauth_ref: antigravity-synccrafts-gmail-com-aicode-consumers
    oauth_identity: "acct:aicode-consumers"
    priority: 1
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cred := &oauth.Credential{
		Provider:     config.OAuthProviderAntigravity,
		Ref:          "antigravity-synccrafts-gmail-com-aicode-consumers",
		Email:        "synccrafts@gmail.com",
		AccountID:    "aicode-consumers",
		AccessToken:  "secret-access",
		RefreshToken: "secret-refresh",
		Metadata: map[string]string{
			"project_id": "aicode-consumers",
		},
	}
	if err := h.api.oauth.Store().Save(cred); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	h.api.HandleProviderEnvironment(w, httptest.NewRequest(http.MethodGet, "/api/providers/gemini/antigravity-synccrafts-gmail-com-aicode-consumers/oauth-environment", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var result environmentResponse
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.AccountIdentity != "email:synccrafts@gmail.com" {
		t.Fatalf("account_identity = %q, want email:synccrafts@gmail.com", result.AccountIdentity)
	}
	if result.AccountID != "" || result.IdentitySource != "account_identity_fallback" {
		t.Fatalf("unexpected account_id=%q identity_source=%q", result.AccountID, result.IdentitySource)
	}
}

func hasEnvironmentEvidence(evidence []oauth.EnvironmentEvidence, state oauth.EnvironmentEvidenceState, scope oauth.EnvironmentEvidenceScope) bool {
	for _, item := range evidence {
		if item.State == state && item.Scope == scope {
			return true
		}
	}
	return false
}
