package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/community"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The caller supplies disposable live resources and a credential for all six
// reading scopes. The adapter still reaches them only through the public API.
func TestLiveResourceReadingProtocol(t *testing.T) {
	base, token := os.Getenv("STARRY_READING_BACKEND"), os.Getenv("STARRY_READING_CREDENTIAL")
	if base == "" || token == "" {
		t.Skip("disposable resource reading fixture not configured")
	}
	owner := os.Getenv("STARRY_READING_OWNER")
	characterID, bookID := os.Getenv("STARRY_READING_CHARACTER"), os.Getenv("STARRY_READING_BOOK")
	entryID, revision := os.Getenv("STARRY_READING_ENTRY"), os.Getenv("STARRY_READING_REVISION")
	cfg := Config{BackendURL: base, ExchangeSecret: os.Getenv("STARRY_READING_EXCHANGE_SECRET")}
	if resource := os.Getenv("STARRY_READING_RESOURCE"); resource != "" {
		cfg.OAuthIssuer, cfg.ResourceURL = os.Getenv("STARRY_READING_ISSUER"), resource
	}
	handler, err := NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "live-resource-test", Version: "1"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp",
			HTTPClient: &http.Client{Transport: authTransport{token}}}, nil)
	if err != nil {
		t.Fatal("protocol initialize failed", err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = true
	}
	call := func(name string, input map[string]any) map[string]any {
		t.Helper()
		if !names[name] {
			t.Fatal("missing granted read", name)
		}
		out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: input})
		if err != nil || out.IsError {
			t.Fatal("tool failed", name, err)
		}
		raw, err := json.Marshal(out.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var envelope struct {
			Data map[string]any `json:"data"`
		}
		if json.Unmarshal(raw, &envelope) != nil || envelope.Data == nil {
			t.Fatal("invalid structured response", name)
		}
		return envelope.Data
	}
	call("assets_search", map[string]any{"type": "all", "keyword": "月港", "author": owner})
	call("assets_get_revision", map[string]any{"type": "character", "owner": owner, "slug": characterID})
	call("assets_list_revisions", map[string]any{"type": "character", "owner": owner, "slug": characterID, "limit": 1})
	call("assets_diff", map[string]any{"type": "character", "owner": owner, "slug": characterID, "to": revision})
	for _, test := range []struct {
		name string
		args map[string]any
	}{
		{"catalog_list_characters", map[string]any{"limit": 1}},
		{"catalog_get_character", map[string]any{"id": characterID}},
		{"catalog_list_character_bindings", map[string]any{"characterId": characterID, "limit": 1}},
		{"catalog_list_worldbooks", map[string]any{"limit": 1}},
		{"catalog_get_worldbook", map[string]any{"id": bookID}},
		{"catalog_list_worldbook_entries", map[string]any{"bookId": bookID, "limit": 1}},
		{"catalog_get_worldbook_entry", map[string]any{"bookId": bookID, "entryId": entryID}},
		{"assets_get_package", map[string]any{"type": "worldbook", "owner": owner, "slug": bookID, "group": "entries", "limit": 1}},
	} {
		call(test.name, test.args)
	}
	joined := map[string]string{}
	args := map[string]any{"type": "character", "owner": owner, "slug": characterID,
		"profile": "full_package", "group": "behavior", "bodyLimit": 1000}
	for n := 0; ; n++ {
		if n > 100 {
			t.Fatal("content did not terminate")
		}
		data := call("assets_get_package", args)
		for _, item := range data["items"].([]any) {
			part := item.(map[string]any)
			joined[part["path"].(string)] += part["text"].(string)
		}
		page := data["page"].(map[string]any)
		if !page["hasMore"].(bool) {
			if page["nextCursor"] != "" || page["endReason"] != "complete" {
				t.Fatal("dishonest final page")
			}
			break
		}
		args["cursor"] = page["nextCursor"]
	}
	if joined["first_message"] != os.Getenv("STARRY_READING_EXPECTED_BODY") {
		t.Fatal("protocol content did not reconstruct the complete Unicode body")
	}
	for _, name := range []string{"catalog_create_character", "assets_publish", "community_create_dynamic"} {
		if names[name] {
			t.Fatal("ungranted write tool registered", name)
		}
	}
	if os.Getenv("STARRY_READING_REVOKE") == "1" {
		sdk, err := community.NewClient(community.Config{BackendURL: base})
		if err != nil {
			t.Fatal(err)
		}
		path := "/api/v1/integrations/" + os.Getenv("STARRY_READING_CONNECTION")
		if _, err := sdk.Request(ctx, "DELETE", path, os.Getenv("STARRY_READING_OWNER_TOKEN"), nil); err != nil {
			t.Fatal("fixture connection revocation failed", err)
		}
		if _, err := session.ListTools(ctx, nil); err == nil {
			t.Fatal("protocol still accepted revoked credential")
		}
	}
}
