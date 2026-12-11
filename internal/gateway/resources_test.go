package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestResourceToolSchemasAndScopeRegistration(t *testing.T) {
	key := "stai_" + strings.Repeat("a", 80)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/v1/integration-token/exchange" {
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"token": "delegate", "principal": map[string]any{"ownerUserId": "1000", "scopes": []string{"assets.character.read", "catalog.character.read"}}}})
			return
		}
		if strings.Contains(r.URL.Path, "worldbook") {
			t.Error("unregistered type called")
		}
		if r.Header.Get("Authorization") != "Bearer delegate" {
			t.Error("wrong credential")
		}
		if r.URL.Path == "/api/v1/reading/assets" && r.URL.Query().Get("keyword") == "old-wire" {
			w.Write([]byte(`{"success":true,"data":{"items":[{"id":"4"}],"cursor":"old","hasMore":true}}`))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"items": []any{}, "page": map[string]any{"hasMore": false, "nextCursor": "", "endReason": "complete"}}})
	}))
	defer upstream.Close()
	handler, err := NewHandler(Config{BackendURL: upstream.URL, ExchangeSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx := context.Background()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "reading-test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: noStoreCheckingTransport{key, t}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range list.Tools {
		names[tool.Name] = true
		if tool.InputSchema == nil || !tool.Annotations.ReadOnlyHint {
			t.Fatal("invalid read schema", tool.Name)
		}
	}
	for _, name := range []string{"assets_search", "assets_get_revision", "assets_get_package", "assets_list_revisions", "assets_list_lineage", "catalog_list_characters", "catalog_get_character", "catalog_list_character_bindings", "catalog_check_use_access"} {
		if !names[name] {
			t.Fatal("missing granted tool", name)
		}
	}
	for _, name := range []string{"assets_diff", "catalog_get_worldbook", "catalog_list_worldbook_entries", "catalog_check_edit_access"} {
		if names[name] {
			t.Fatal("ungranted tool exposed", name)
		}
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "assets_search", Arguments: map[string]any{"type": "character", "keyword": "龙城"}})
	if err != nil || result.IsError {
		t.Fatal("protocol call", result, err)
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "assets_search", Arguments: map[string]any{"type": "character", "keyword": "old-wire"}})
	if err != nil || !result.IsError {
		t.Fatal("catalog search accepted a retired page", result, err)
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "assets_list_lineage", Arguments: map[string]any{"type": "character", "owner": "1000", "slug": "dragon", "limit": 2}})
	if err != nil || result.IsError {
		t.Fatal("lineage protocol call", result, err)
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "assets_list_lineage", Arguments: map[string]any{"type": "character", "owner": "1000", "slug": "dragon", "revision": "unexpected"}})
	if err == nil && !result.IsError {
		t.Fatal("lineage schema accepted unrelated revision")
	}
}
