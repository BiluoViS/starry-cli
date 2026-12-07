package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/community"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLiveBackendOAuthEndToEnd(t *testing.T) {
	base, token, refresh := os.Getenv("STARRY_E2E_BACKEND"), os.Getenv("STARRY_E2E_OAUTH_ACCESS"), os.Getenv("STARRY_E2E_OAUTH_REFRESH")
	if base == "" || token == "" || refresh == "" {
		t.Skip("disposable OAuth backend not configured")
	}
	resource := os.Getenv("STARRY_E2E_RESOURCE")
	handler, err := NewHandler(Config{BackendURL: base, ExchangeSecret: os.Getenv("STARRY_E2E_EXCHANGE_SECRET"), OAuthIssuer: base, ResourceURL: resource})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sdk, err := community.NewClient(community.Config{BackendURL: base})
	if err != nil {
		t.Fatal(err)
	}
	connect := func(credential string) *mcp.ClientSession {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "oauth-live", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp",
			HTTPClient: &http.Client{Transport: authTransport{credential}}}, nil)
		if err != nil {
			t.Fatal("MCP OAuth connection failed", err)
		}
		t.Cleanup(func() { session.Close() })
		return session
	}
	call := func(session *mcp.ClientSession, name string, args map[string]any) map[string]any {
		t.Helper()
		out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || out.IsError {
			t.Fatal("MCP tool failed", name, err)
		}
		raw, _ := json.Marshal(out.StructuredContent)
		var result map[string]any
		if json.Unmarshal(raw, &result) != nil {
			t.Fatal("invalid tool output")
		}
		return result
	}
	session := connect(token)
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, tool := range tools.Tools {
		found[tool.Name] = true
	}
	if found["ai_identity_create"] || !found["ai_identity_update"] || !found["ai_identity_list"] ||
		!found["community_create_dynamic"] || found["community_create_article"] || found["community_list_posts"] {
		t.Fatal("OAuth scoped tools incorrect")
	}
	list := call(session, "ai_identity_list", map[string]any{})
	rows, ok := list["data"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatal("reviewed identity missing at initial access")
	}
	data, ok := rows[0].(map[string]any)
	if !ok {
		t.Fatal("invalid identity")
	}
	id, ok := data["id"].(string)
	if !ok || id == "" {
		t.Fatal("identity ID missing")
	}
	if _, err := sdk.VerifyAccess(ctx, token, base, resource); err != nil {
		t.Fatal("initial consent grant unusable", err)
	}
	rotated, err := sdk.Refresh(ctx, refresh, resource)
	if err != nil || rotated.RefreshToken == refresh {
		t.Fatal("client could not rotate after grant change", err)
	}
	session = connect(rotated.AccessToken)
	call(session, "ai_identity_update", map[string]any{"id": id, "name": "OAuth MCP Updated"})
	listed := call(session, "ai_identity_list", map[string]any{})
	listJSON, _ := json.Marshal(listed)
	if !strings.Contains(string(listJSON), id) || !strings.Contains(string(listJSON), "original") {
		t.Fatal("updated identity missing or omitted profile changed")
	}
	input := map[string]any{"requestKey": "oauth-mcp-post", "publishAs": "ai", "aiIdentityId": id, "nodeId": "1", "content": "OAuth MCP post"}
	first := call(session, "community_create_dynamic", input)
	body, _ := json.Marshal(first)
	replay, _ := json.Marshal(call(session, "community_create_dynamic", input))
	if !strings.Contains(string(body), "pending_review") || string(body) != string(replay) {
		t.Fatal("MCP AI publish or replay incorrect")
	}
	auth, err := sdk.VerifyAccess(ctx, rotated.AccessToken, base, resource)
	if err != nil {
		t.Fatal(err)
	}
	keyJSON, err := sdk.Request(ctx, "POST", "/api/v1/integrations/"+auth.Principal.IntegrationID+"/keys",
		os.Getenv("STARRY_E2E_OWNER_TOKEN"), map[string]int{"expiresInDays": 1})
	var manual struct {
		APIKey string `json:"apiKey"`
	}
	if err != nil || json.Unmarshal(keyJSON, &manual) != nil || manual.APIKey == "" {
		t.Fatal("manual key creation failed")
	}
	if err := sdk.Revoke(ctx, rotated.RefreshToken); err != nil {
		t.Fatal(err)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "ai_identity_list", Arguments: map[string]any{}})
	if err == nil && !result.IsError {
		t.Fatal("MCP accepted revoked access")
	}
	if _, err := sdk.Refresh(ctx, rotated.RefreshToken, resource); err == nil {
		t.Fatal("revoked refresh accepted")
	}
	call(connect(manual.APIKey), "account_get_identity", map[string]any{})
}
