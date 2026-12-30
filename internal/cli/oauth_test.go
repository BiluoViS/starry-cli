package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/community"
)

func testOAuthJWT(issuer, resource string, expiry time.Time) string {
	raw, _ := json.Marshal(map[string]any{"iss": issuer, "aud": []string{resource}, "exp": expiry.Unix()})
	return "header." + base64.RawURLEncoding.EncodeToString(raw) + ".signature"
}

func privateConfig(t *testing.T, cfg config) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	if err := saveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDeviceLoginPendingSlowDownQRAndNoLeak(t *testing.T) {
	var issuer string
	resource := "https://mcp.example.com/mcp"
	polls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			json.NewEncoder(w).Encode(map[string]any{
				"issuer": issuer, "authorization_endpoint": issuer + "/oauth/authorize",
				"device_authorization_endpoint": issuer + "/oauth/device_authorization",
				"token_endpoint":                issuer + "/oauth/token", "revocation_endpoint": issuer + "/oauth/revoke",
				"code_challenge_methods_supported":               []string{"S256"},
				"authorization_response_iss_parameter_supported": true,
			})
		case "/.well-known/oauth-protected-resource":
			json.NewEncoder(w).Encode(map[string]any{"resource": resource, "authorization_servers": []string{issuer}})
		case "/oauth/device_authorization":
			r.ParseForm()
			if r.Form.Get("client_id") != community.CLIClientID || r.Form.Get("resource") != resource ||
				r.Form.Get("scope") != strings.Join(community.AgentScopes, " ") {
				t.Error("device_authorization form mismatch")
			}
			var proposal community.AIIdentityProposal
			if json.Unmarshal([]byte(r.Form.Get("ai_identity")), &proposal) != nil || proposal.Name != "Proposed AI" {
				t.Error("missing proposed AI profile")
			}
			json.NewEncoder(w).Encode(map[string]any{
				"device_code":               "secret-device-code-xyz",
				"user_code":                 "BCDF-GHJK",
				"verification_uri":          "https://web.example/connect/device",
				"verification_uri_complete": "https://web.example/connect/device?user_code=BCDF-GHJK",
				"expires_in":                600,
				"interval":                  2,
			})
		case "/oauth/token":
			r.ParseForm()
			if r.Form.Get("grant_type") != community.DeviceGrantType || r.Form.Get("device_code") != "secret-device-code-xyz" ||
				r.Form.Get("client_id") != community.CLIClientID || r.Form.Get("resource") != resource {
				t.Error("device token exchange mismatch")
			}
			polls++
			switch polls {
			case 1:
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"authorization_pending"}`))
			case 2:
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"slow_down"}`))
			default:
				json.NewEncoder(w).Encode(community.OAuthTokens{TokenType: "Bearer", AccessToken: "access-secret", RefreshToken: "stro_new-secret", ExpiresIn: 600})
			}
		default:
			t.Error("unexpected request", r.URL.Path)
		}
	}))
	defer server.Close()
	issuer = server.URL
	client, _ := community.NewClient(community.Config{BackendURL: issuer})
	qrPath := filepath.Join(t.TempDir(), "login-qr.png")
	var intervals []time.Duration
	instantTick := func(d time.Duration) <-chan time.Time {
		intervals = append(intervals, d)
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch
	}
	var output bytes.Buffer
	var openedURL string
	metadata, tokens, err := login(context.Background(), client, func(_ context.Context, target string) error {
		openedURL = target
		return errors.New("no desktop browser")
	}, &output, &community.AIIdentityProposal{Name: "Proposed AI", Description: "Reviewed before consent"}, loginOptions{
		QRFile:   qrPath,
		PollTick: instantTick,
	})
	if err != nil || metadata.Resource != resource || tokens.RefreshToken != "stro_new-secret" {
		t.Fatal(metadata, err, output.String())
	}
	if openedURL != "https://web.example/connect/device?user_code=BCDF-GHJK" {
		t.Fatalf("unexpected browser target: %q", openedURL)
	}
	if len(intervals) != 3 || intervals[0] != 2*time.Second || intervals[1] != 2*time.Second || intervals[2] != 7*time.Second {
		t.Fatalf("expected slow_down backoff [2s, 2s, 7s], got %v", intervals)
	}
	outStr := output.String()
	if !strings.Contains(outStr, "BCDF-GHJK") || !strings.Contains(outStr, "https://web.example/connect/device?user_code=BCDF-GHJK") || !strings.Contains(outStr, "█") {
		t.Fatalf("missing QR or verification URI in stderr: %s", outStr)
	}
	if strings.Contains(outStr, "secret-device-code-xyz") || strings.Contains(outStr, "access-secret") {
		t.Fatalf("stderr leaked secret: %s", outStr)
	}
	pngBytes, err := os.ReadFile(qrPath)
	if err != nil || len(pngBytes) < 8 || string(pngBytes[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("invalid QR PNG file: err=%v len=%d", err, len(pngBytes))
	}
}

func TestDeviceLoginAuthJSONNoBrowserDeniedAndTimeout(t *testing.T) {
	var issuer string
	resource := "https://mcp.example.com/mcp"
	tokenErr := "access_denied"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			json.NewEncoder(w).Encode(map[string]any{
				"issuer": issuer, "authorization_endpoint": issuer + "/oauth/authorize",
				"device_authorization_endpoint": issuer + "/oauth/device_authorization",
				"token_endpoint":                issuer + "/oauth/token", "revocation_endpoint": issuer + "/oauth/revoke",
				"code_challenge_methods_supported":               []string{"S256"},
				"authorization_response_iss_parameter_supported": true,
			})
		case "/.well-known/oauth-protected-resource":
			json.NewEncoder(w).Encode(map[string]any{"resource": resource, "authorization_servers": []string{issuer}})
		case "/oauth/device_authorization":
			json.NewEncoder(w).Encode(map[string]any{
				"device_code":               "secret-device-code-abc",
				"user_code":                 "WXYZ-2345",
				"verification_uri":          "https://web.example/connect/device",
				"verification_uri_complete": "https://web.example/connect/device?user_code=WXYZ-2345",
				"expires_in":                600,
				"interval":                  5,
			})
		case "/oauth/token":
			w.WriteHeader(400)
			w.Write([]byte(`{"error":"` + tokenErr + `"}`))
		}
	}))
	defer server.Close()
	issuer = server.URL
	client, _ := community.NewClient(community.Config{BackendURL: issuer})
	instantTick := func(time.Duration) <-chan time.Time {
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch
	}
	browserCalled := false
	var stderr bytes.Buffer
	_, _, err := login(context.Background(), client, func(context.Context, string) error {
		browserCalled = true
		return nil
	}, &stderr, nil, loginOptions{NoBrowser: true, AuthJSON: true, PollTick: instantTick})
	if err == nil || !strings.Contains(err.Error(), "denied") || browserCalled {
		t.Fatalf("expected denied without browser call: err=%v browserCalled=%v", err, browserCalled)
	}
	var event map[string]any
	if json.Unmarshal(stderr.Bytes(), &event) != nil || event["event"] != "device_authorization" || event["user_code"] != "WXYZ-2345" {
		t.Fatalf("unexpected auth-json payload: %s", stderr.String())
	}
	if _, leaked := event["device_code"]; leaked || strings.Contains(stderr.String(), "secret-device-code-abc") {
		t.Fatalf("auth-json leaked device_code: %s", stderr.String())
	}

	tokenErr = "expired_token"
	stderr.Reset()
	_, _, err = login(context.Background(), client, nil, &stderr, nil, loginOptions{NoBrowser: true, PollTick: instantTick})
	if err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expected expired error, got %v", err)
	}

	tokenErr = "authorization_pending"
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, _, err = login(ctx, client, nil, &stderr, nil, loginOptions{NoBrowser: true})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}
}

func TestConcurrentOAuthRefreshPersistReuseGrantChangeAndLogout(t *testing.T) {
	t.Setenv("STARRY_API_KEY", "")
	t.Setenv("STARRY_API_BASE", "")
	t.Setenv("STARRY_WEB_BASE", "")
	var mu sync.Mutex
	refreshes, version := 0, 1
	currentRefresh, currentAccess := "stro_initial", ""
	revoked := false
	var issuer string
	resource := "https://mcp.example.com/mcp"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/oauth/token":
			r.ParseForm()
			if r.Form.Get("refresh_token") != currentRefresh || revoked {
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			refreshes++
			currentRefresh = fmt.Sprintf("stro_rotation-%d", refreshes)
			currentAccess = testOAuthJWT(issuer, resource, time.Now().Add(10*time.Minute)) + fmt.Sprint(version)
			json.NewEncoder(w).Encode(community.OAuthTokens{TokenType: "Bearer", AccessToken: currentAccess, RefreshToken: currentRefresh, ExpiresIn: 600})
		case "/api/v1/integration-context":
			if r.Header.Get("Authorization") != "Bearer "+currentAccess || revoked {
				w.WriteHeader(401)
				w.Write([]byte(`{"success":false,"error":{"code":"integration.unauthorized"}}`))
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"principal": community.Principal{
				OwnerUserID: "1000", IntegrationID: "connection", CredentialID: "family", CredentialKind: "oauth_refresh", GrantVersion: int64(version),
			}}})
		case "/oauth/revoke":
			r.ParseForm()
			if r.Form.Get("token") != currentRefresh {
				t.Error("logout revoked stale refresh")
			}
			revoked = true
			w.Write([]byte(`{}`))
		default:
			t.Error("OAuth used manual exchange", r.URL.Path)
		}
	}))
	defer server.Close()
	issuer = server.URL
	initial := config{BackendURL: issuer, OAuthIssuer: issuer, Resource: resource, APIKey: currentRefresh}
	path := privateConfig(t, initial)
	client, _ := community.NewClient(community.Config{BackendURL: issuer})
	var workers sync.WaitGroup
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			p := &credentialProvider{client: client, path: path, cfg: initial}
			if _, err := p.access(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	workers.Wait()
	mu.Lock()
	if refreshes != 1 {
		t.Error("concurrent processes rotated the same intent", refreshes)
	}
	version++
	currentAccess = "grant-no-longer-valid"
	mu.Unlock()
	p := &credentialProvider{client: client, path: path, cfg: initial}
	auth, err := p.access(context.Background())
	if err != nil || auth.Principal.GrantVersion != 2 {
		t.Fatal("grant change did not refresh", err)
	}
	cfg, err := readConfig(path)
	if err != nil || cfg.APIKey != "stro_rotation-2" || cfg.AccessToken == "" {
		t.Fatal("rotation was not persisted", err)
	}
	assertCredentialPrivate(t, path)
	if err := p.logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg, _ = readConfig(path)
	if cfg.APIKey != "" || cfg.AccessToken != "" {
		t.Fatal("logout retained credentials")
	}
	if _, err := p.access(context.Background()); err == nil {
		t.Fatal("logout still authenticated")
	}
}

func TestOAuthLockCancellationAndEnvRefreshRejected(t *testing.T) {
	path := privateConfig(t, config{BackendURL: "https://api.example.com", APIKey: "stro_secret"})
	lock, err := lockConfig(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeConfigLock(lock)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if second, err := lockConfig(ctx, path); err == nil {
		closeConfigLock(second)
		t.Fatal("concurrent refresh lock acquired")
	}
	t.Setenv("STARRY_API_KEY", "stro_environment-secret")
	if _, err := loadConfig(path); err == nil {
		t.Fatal("non-persistable refresh accepted")
	}
}

func TestLostRefreshResponseBlocksRetryAcrossProcesses(t *testing.T) {
	refreshes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" {
			t.Error("unexpected access after uncertain refresh")
		}
		refreshes++
		w.WriteHeader(503)
		w.Write([]byte(`{"error":"temporarily_unavailable"}`))
	}))
	defer server.Close()
	cfg := config{BackendURL: server.URL, OAuthIssuer: server.URL, Resource: "https://mcp.example.com/mcp", APIKey: "stro_initial"}
	path := privateConfig(t, cfg)
	client, _ := community.NewClient(community.Config{BackendURL: server.URL})
	for i := 0; i < 2; i++ {
		p := &credentialProvider{client: client, path: path, cfg: cfg}
		if _, err := p.access(context.Background()); err == nil {
			t.Fatal("uncertain refresh was accepted")
		}
	}
	stored, _ := readConfig(path)
	if !stored.RefreshUncertain || refreshes != 1 {
		t.Fatal("spent refresh retried after restart", refreshes)
	}
}
