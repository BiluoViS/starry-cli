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

// Uses disposable accounts supplied by the local acceptance runner. All
// authoring still passes through the official protocol and public backend API.
func TestLiveResourceAuthoringProtocol(t *testing.T) {
	base, credential := os.Getenv("STARRY_AUTHORING_BACKEND"), os.Getenv("STARRY_AUTHORING_CREDENTIAL")
	if base == "" || credential == "" {
		t.Skip("disposable authoring fixture not configured")
	}
	cfg := Config{BackendURL: base, ExchangeSecret: os.Getenv("STARRY_AUTHORING_EXCHANGE_SECRET")}
	if resource := os.Getenv("STARRY_AUTHORING_RESOURCE"); resource != "" {
		cfg.ResourceURL, cfg.OAuthIssuer = resource, os.Getenv("STARRY_AUTHORING_ISSUER")
	}
	handler, err := NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	endpoint := server.URL + "/mcp"
	if configured := os.Getenv("STARRY_AUTHORING_ENDPOINT"); configured != "" {
		endpoint = configured
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "live-authoring", Version: "1"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint,
			HTTPClient: &http.Client{Transport: authTransport{credential}}}, nil)
	if err != nil {
		t.Fatal("initialize", err)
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
	for _, name := range []string{"catalog_create_character", "catalog_update_character", "assets_preview_publish", "assets_publish", "assets_get_operation", "assets_get_upload"} {
		if !names[name] {
			t.Fatal("missing granted authoring tool", name)
		}
	}
	for _, name := range []string{"local_character_import", "local_character_export", "local_media_upload"} {
		if names[name] {
			t.Fatal("remote gateway exposed local filesystem", name)
		}
	}
	call := func(name string, input map[string]any) map[string]any {
		t.Helper()
		out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: input})
		if err != nil || out.IsError {
			t.Fatal("tool failed", name, err)
		}
		raw, _ := json.Marshal(out.StructuredContent)
		var envelope struct {
			Data map[string]any `json:"data"`
		}
		if json.Unmarshal(raw, &envelope) != nil || envelope.Data == nil {
			t.Fatal("missing structured data", name)
		}
		return envelope.Data
	}
	id, seed := os.Getenv("STARRY_AUTHORING_CHARACTER"), os.Getenv("STARRY_AUTHORING_SEED")
	create := map[string]any{"requestKey": seed + "-create", "id": id,
		"fields": map[string]any{"name": "协议创作验收", "description": "月港🙂𠮷"}}
	first := call("catalog_create_character", create)
	replay := call("catalog_create_character", create)
	lookup := call("assets_get_operation", map[string]any{"operationId": first["operationId"]})
	if first["operationId"] != replay["operationId"] || first["operationId"] != lookup["operationId"] {
		t.Fatal("create replay/lookup changed original operation")
	}
	meta := call("catalog_get_character", map[string]any{"id": id})
	call("catalog_update_character", map[string]any{"requestKey": seed + "-update", "id": id,
		"expectedVersion": meta["version"], "expectedReadingVersion": meta["readingVersion"],
		"fields": map[string]any{"first_message": "原生协议创作"}})
	args := map[string]any{"type": "character", "requestKey": seed + "-preview", "draftId": id, "slug": id,
		"publishAs": "ai", "aiIdentityId": os.Getenv("STARRY_AUTHORING_AI")}
	preview := call("assets_preview_publish", args)
	args["requestKey"], args["previewId"] = seed+"-publish", preview["operationId"]
	args["snapshot"] = preview["result"].(map[string]any)["snapshot"]
	pub := call("assets_publish", args)
	again := call("assets_publish", args)
	if pub["operationId"] != again["operationId"] || pub["current"] == nil {
		t.Fatal("publication replay or current review missing")
	}
	lookup = call("assets_get_operation", map[string]any{"operationId": pub["operationId"]})
	if lookup["operationId"] != pub["operationId"] {
		t.Fatal("publication result query mismatch")
	}
	denied, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "catalog_update_character",
		Arguments: map[string]any{"requestKey": seed + "-stale", "id": id, "expectedVersion": meta["version"],
			"expectedReadingVersion": meta["readingVersion"], "fields": map[string]any{"name": "stale"}}})
	if err == nil && !denied.IsError {
		t.Fatal("stale write accepted")
	}
	sdk, err := community.NewClient(community.Config{BackendURL: base})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sdk.Request(ctx, "DELETE", "/api/v1/integrations/"+os.Getenv("STARRY_AUTHORING_CONNECTION"),
		os.Getenv("STARRY_AUTHORING_OWNER_TOKEN"), nil); err != nil {
		t.Fatal("fixture revocation", err)
	}
	if _, err := session.ListTools(ctx, nil); err == nil {
		t.Fatal("revoked connection accepted")
	}
}
