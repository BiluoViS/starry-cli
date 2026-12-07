package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/community"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func oauthJWT(issuer, resource string, expiry time.Time) string {
	raw, _ := json.Marshal(map[string]any{"iss": issuer, "aud": []string{resource}, "exp": expiry.Unix()})
	return "header." + base64.RawURLEncoding.EncodeToString(raw) + ".signature"
}

func TestOAuthDiscoveryAudienceScopesAndManualCoexist(t *testing.T) {
	var issuer string
	resource := "https://mcp.example.com/mcp"
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/integration-context":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"principal": community.Principal{
				OwnerUserID: "1000", IntegrationID: "connection", CredentialID: "family", CredentialKind: "oauth_refresh", Scopes: []string{"ai_identity.self"},
			}}})
		case "/internal/v1/integration-token/exchange":
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": community.ExchangeResult{
				Token: "manual-access", Principal: community.Principal{OwnerUserID: "1001", Scopes: []string{"identity.read"}},
			}})
		default:
			t.Error("OAuth gateway attempted token exchange or unexpected API", r.URL.Path)
		}
	}))
	defer backend.Close()
	issuer = backend.URL
	cfg := Config{BackendURL: issuer, ExchangeSecret: strings.Repeat("s", 32), OAuthIssuer: issuer, ResourceURL: resource}
	handler, err := NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("GET", path, nil))
		if response.Code != 200 || !strings.Contains(response.Body.String(), resource) || !strings.Contains(response.Body.String(), issuer) {
			t.Fatal("metadata not discoverable", response.Body)
		}
	}
	for _, token := range []string{"", oauthJWT(issuer, "https://other.example/mcp", time.Now().Add(time.Minute)), oauthJWT(issuer, resource, time.Now().Add(-time.Second))} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{}`))
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		handler.ServeHTTP(response, request)
		if response.Code != 401 || !strings.Contains(response.Header().Get("WWW-Authenticate"), `resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource/mcp"`) {
			t.Fatal("invalid audience/expiry accepted or missing discovery challenge", response.Code, response.Header())
		}
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, row := range []struct {
		token string
		count int
		name  string
	}{
		{oauthJWT(issuer, resource, time.Now().Add(time.Minute)), 2, "ai_identity_update"},
		{"stai_manual", 1, "account_get_identity"},
	} {
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: authTransport{row.token}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		tools, err := session.ListTools(ctx, nil)
		if err != nil || len(tools.Tools) != row.count {
			t.Fatal(tools, err)
		}
		found := false
		for _, tool := range tools.Tools {
			if row.token != "stai_manual" && tool.Name == "ai_identity_create" {
				t.Fatal("OAuth exposed unreviewed identity creation")
			}
			found = found || tool.Name == row.name
		}
		session.Close()
		if !found {
			t.Fatal("self scope or manual identity tool absent")
		}
	}
	for _, bad := range []Config{
		{BackendURL: issuer, ExchangeSecret: cfg.ExchangeSecret, OAuthIssuer: issuer},
		{BackendURL: issuer, ExchangeSecret: cfg.ExchangeSecret, ResourceURL: resource},
		{BackendURL: issuer, ExchangeSecret: cfg.ExchangeSecret, OAuthIssuer: "https://wrong.example", ResourceURL: resource},
	} {
		if _, err := NewHandler(bad); err == nil {
			t.Fatal("incomplete or mismatched OAuth config accepted")
		}
	}
}

func TestOAuthSubscriptionExpiryAndRevocationClose(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		t.Run(map[bool]string{false: "expiry", true: "revocation"}[revoke], func(t *testing.T) {
			var mu sync.Mutex
			revoked, polls := false, 0
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if revoked {
					w.WriteHeader(401)
					w.Write([]byte(`{"success":false,"error":{"code":"integration.unauthorized"}}`))
					return
				}
				switch r.URL.Path {
				case "/api/v1/integration-context":
					json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"principal": community.Principal{
						OwnerUserID: "1000", IntegrationID: "connection", CredentialID: "family", CredentialKind: "oauth_refresh", Scopes: []string{"community.read"},
					}}})
				case "/api/v1/community/inbox":
					polls++
					w.Write([]byte(`{"success":true,"data":{"cursor":"one"}}`))
				default:
					t.Error("OAuth stream tried to refresh token", r.URL.Path)
				}
			}))
			defer backend.Close()
			resource := "https://mcp.example.com/mcp"
			handler, _ := NewHandler(Config{BackendURL: backend.URL, ExchangeSecret: strings.Repeat("s", 32), OAuthIssuer: backend.URL, ResourceURL: resource})
			server := httptest.NewServer(handler)
			defer server.Close()
			duration := 4 * time.Second
			if revoke {
				duration = time.Minute
			}
			token := oauthJWT(backend.URL, resource, time.Now().Add(duration))
			events, closed := make(chan string, 8), make(chan struct{}, 8)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			client := mcp.NewClient(&mcp.Implementation{Name: "oauth-subscriber", Version: "1"}, &mcp.ClientOptions{
				ResourceUpdatedHandler: func(_ context.Context, r *mcp.ResourceUpdatedNotificationRequest) { events <- r.Params.URI },
			})
			session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: streamObserver{token, closed}}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			if err := session.Subscribe(ctx, &mcp.SubscribeParams{URI: community.InboxURI}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-events:
			case <-ctx.Done():
				t.Fatal("missing authorized update")
			}
			if revoke {
				mu.Lock()
				revoked = true
				mu.Unlock()
			}
			select {
			case <-closed:
			case <-ctx.Done():
				t.Fatal("invalid OAuth stream did not close")
			}
			mu.Lock()
			before := polls
			mu.Unlock()
			if _, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: community.InboxURI}); err == nil {
				t.Fatal("invalid token still reads resource")
			}
			mu.Lock()
			after := polls
			mu.Unlock()
			if after != before {
				t.Fatal("content polled after OAuth stream closed")
			}
		})
	}
}
