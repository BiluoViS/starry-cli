package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAuthoringToolsAreScopedAndUseDurableWriteRoute(t *testing.T) {
	key := "stai_" + strings.Repeat("a", 80)
	called := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/v1/integration-token/exchange" {
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"token": "delegate", "principal": map[string]any{
				"ownerUserId": "1000", "scopes": []string{"catalog.character.read", "catalog.character.write"}}}})
			return
		}
		if r.URL.Path != "/api/v1/authoring/catalog/character.create" || r.Method != "POST" ||
			r.Header.Get("Idempotency-Key") != "stable-key" {
			t.Fatalf("wrong authoring route %s %s", r.Method, r.URL.Path)
		}
		called = true
		w.WriteHeader(201)
		w.Write([]byte(`{"success":true,"data":{"operationId":"operation","result":{"state":"saved"}}}`))
	}))
	defer upstream.Close()
	handler, err := NewHandler(Config{BackendURL: upstream.URL, ExchangeSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx := context.Background()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "authoring-test", Version: "1"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: noStoreCheckingTransport{key, t}}}, nil)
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
	for _, name := range []string{"catalog_create_character", "catalog_update_character", "assets_get_operation"} {
		if !names[name] {
			t.Fatal("missing", name)
		}
	}
	for _, name := range []string{"catalog_delete_character", "catalog_create_worldbook", "catalog_bind_worldbook", "assets_publish"} {
		if names[name] {
			t.Fatal("ungranted", name)
		}
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "catalog_create_character", Arguments: map[string]any{
		"requestKey": "stable-key", "id": "12345678-1234-4234-8234-123456789abc", "fields": map[string]any{"name": "Draft"}}})
	if err != nil || result.IsError || !called {
		t.Fatal(result, err, called)
	}
}

func TestSkillAndCollectionToolsRequireSeparateGrants(t *testing.T) {
	key := "stai_" + strings.Repeat("a", 80)
	writes := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/authoring/catalog/skill.update" {
			writes++
			if r.ContentLength <= 64<<10 || r.ContentLength > 4<<20 {
				t.Error("Skill request bound")
			}
			w.Write([]byte(`{"success":true,"data":{"result":{"state":"saved"}}}`))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"token": "delegate", "principal": map[string]any{
			"ownerUserId": "1000", "scopes": []string{"assets.skill.read", "catalog.skill.read", "catalog.skill.write", "catalog.collection.read"}}}})
	}))
	defer upstream.Close()
	handler, err := NewHandler(Config{BackendURL: upstream.URL, ExchangeSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "skills", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: noStoreCheckingTransport{key, t}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(context.Background(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range list.Tools {
		names[tool.Name] = true
	}
	for _, name := range []string{"assets_search", "catalog_get_skill", "catalog_create_skill", "catalog_update_skill", "catalog_get_collection", "catalog_list_collection_items"} {
		if !names[name] {
			t.Fatal("missing granted tool", name)
		}
	}
	for _, name := range []string{"assets_publish", "assets_acquire", "catalog_delete_skill", "catalog_apply_character_skills", "catalog_apply_collection_items", "catalog_get_character"} {
		if names[name] {
			t.Fatal("ungranted tool exposed", name)
		}
	}
	members := make([]any, 250)
	for i := range members {
		var ref any
		json.Unmarshal([]byte(`{"file":{"resourceId":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","bytes":3,"mediaType":"text/markdown"},"visibility":"private","binding":{"kind":"attachment","targetId":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}`), &ref)
		members[i] = map[string]any{"path": fmt.Sprintf("references/%d.md", i), "media_type": "text/markdown", "reference": ref}
	}
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "catalog_update_skill", Arguments: map[string]any{"requestKey": "large-skill", "fields": map[string]any{"files": members}}})
	if err != nil || result.IsError || writes != 1 {
		t.Fatal("complete Skill inventory failed", result, err, writes)
	}
	request, _ := http.NewRequest("POST", server.URL, strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"tools/list","padding":"`+strings.Repeat("x", 96<<10)+`"}`))
	request.Header.Set("Authorization", "Bearer "+key)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 413 {
		t.Fatal("ordinary MCP request enlarged", response.StatusCode)
	}
}

func TestDurableAcquisitionToolDoesNotRequireForkGrant(t *testing.T) {
	key := "stai_" + strings.Repeat("a", 80)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"token": "delegate", "principal": map[string]any{
			"ownerUserId": "1000", "scopes": []string{"assets.skill.read", "assets.skill.package.read", "catalog.skill.write"}}}})
	}))
	defer upstream.Close()
	handler, err := NewHandler(Config{BackendURL: upstream.URL, ExchangeSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "durable-skills", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: noStoreCheckingTransport{key, t}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(context.Background(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range list.Tools {
		if tool.Name == "assets_fork" || tool.Name == "assets_publish" {
			t.Fatal("ungranted derivative or publication tool exposed", tool.Name)
		}
		if tool.Name == "assets_acquire" {
			found = true
			schema, err := json.Marshal(tool.InputSchema)
			if err != nil || !strings.Contains(string(schema), `"mode"`) ||
				strings.Contains(string(schema), `"selection"`) || !strings.Contains(string(schema), `"planHash"`) ||
				strings.Contains(string(schema), `"skillUpdate"`) {
				t.Fatal("durable acquisition schema has missing or unrelated choices", err)
			}
		}
	}
	if !found {
		t.Fatal("durable acquisition incorrectly required a fork grant")
	}
}
