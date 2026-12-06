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

func TestPublicationToolsPreservePreviewAndUseScopedRoutes(t *testing.T) {
	key := "stai_" + strings.Repeat("b", 80)
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/v1/integration-token/exchange" {
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
				"token": "delegate", "principal": map[string]any{"ownerUserId": "1000",
					"scopes": []string{"assets.character.read", "catalog.character.read",
						"assets.character.publish", "assets.publish.as_owner"}}}})
			return
		}
		calls++
		if r.URL.Path != "/api/v1/authoring/assets/character/publish" ||
			r.Header.Get("Idempotency-Key") != "stable-publish" {
			t.Error("wrong publication route")
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if body["publishAs"] != "owner" || body["snapshot"] != strings.Repeat("a", 64) {
			t.Error("publication selection changed")
		}
		w.WriteHeader(201)
		w.Write([]byte(`{"success":true,"data":{"operationId":"durable-op","status":"succeeded","current":{"review_state":"pending","current_visibility":"private"}}}`))
	}))
	defer upstream.Close()
	handler, err := NewHandler(Config{BackendURL: upstream.URL, ExchangeSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx := context.Background()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "publication-test", Version: "1"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: server.URL,
			HTTPClient: &http.Client{Transport: noStoreCheckingTransport{key, t}}}, nil)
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
	}
	if !names["assets_preview_publish"] || !names["assets_publish"] || !names["assets_get_operation"] ||
		names["assets_update_policy"] || names["catalog_create_character"] {
		t.Fatal("publication scope leakage", names)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "assets_publish", Arguments: map[string]any{
		"type": "character", "requestKey": "stable-publish", "draftId": "12345678-1234-4234-8234-123456789abc",
		"slug": "card", "publishAs": "owner", "previewId": "12345678-1234-4234-8234-123456789abd",
		"snapshot": strings.Repeat("a", 64)}})
	if err != nil || result.IsError || calls != 1 {
		t.Fatal(result, err, calls)
	}
}
