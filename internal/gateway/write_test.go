package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSDKWriteToolsKeysScopesAndUnknownOutcome(t *testing.T) {
	key := "stai_" + strings.Repeat("w", 80)
	calls := 0
	backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/internal/v1/integration-token/exchange" {
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"token": "delegated", "principal": map[string]any{
				"ownerUserId": "1000", "scopes": []string{"community.dynamic.create", "community.article.create", "community.comment.create", "community.publish.as_owner", "community.publish.as_ai"}}}})
			return
		}
		if r.Method == "GET" {
			if r.URL.Path != "/api/v1/integration-operations" || r.URL.Query().Get("requestKey") != "intent-key" || r.URL.Query().Get("action") != "dynamic.create" {
				t.Error("incorrect operation lookup")
			}
		} else {
			calls++
			if r.Header.Get("Idempotency-Key") != "intent-key" || r.Header.Get("Authorization") != "Bearer delegated" {
				t.Error("write headers")
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if _, ok := body["requestKey"]; ok {
				t.Error("key leaked into business JSON")
			}
			if body["publishAs"] != "owner" {
				t.Error("explicit signing mode lost")
			}
			if calls == 2 {
				w.WriteHeader(503)
				w.Write([]byte(`{"success":false,"error":{"code":"backend.unavailable"}}`))
				return
			}
		}
		w.Write([]byte(`{"success":true,"data":{"operationId":"op_test","action":"dynamic.create","entityId":"1","state":"committed","visibility":"pending_review"}}`))
	}))
	defer backendServer.Close()
	handler, err := NewHandler(Config{BackendURL: backendServer.URL, ExchangeSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "write-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: authTransport{key}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil || len(tools.Tools) != 4 {
		t.Fatal("write-only discovery", tools, err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "community_get_operation" {
			continue
		}
		if tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint {
			t.Fatal("write annotations", tool)
		}
		schema, _ := json.Marshal(tool.InputSchema)
		if !strings.Contains(string(schema), "publishAs") || !strings.Contains(string(schema), "requestKey") {
			t.Fatal("schema missing explicit authorship/key", string(schema))
		}
	}
	args := map[string]any{"requestKey": "intent-key", "publishAs": "owner", "content": "Body", "nodeId": "1"}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "community_create_dynamic", Arguments: args})
	if err != nil || result.IsError {
		t.Fatal(result, err)
	}
	first, _ := json.Marshal(result.StructuredContent)
	if !strings.Contains(string(first), "/cluster/dynamic/1") || !strings.Contains(string(first), "pending_review") {
		t.Fatal("link or review state missing", string(first))
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "community_create_dynamic", Arguments: args})
	if err != nil || !result.IsError {
		t.Fatal(result, err)
	}
	encoded, _ := json.Marshal(result.StructuredContent)
	if !strings.Contains(string(encoded), "outcome_unknown") || !strings.Contains(string(encoded), "intent-key") {
		t.Fatal("lost unknown outcome identity", string(encoded))
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "community_get_operation", Arguments: map[string]any{"action": "dynamic.create", "requestKey": "intent-key"}})
	if err != nil || result.IsError {
		t.Fatal(result, err)
	}
	lookup, _ := json.Marshal(result.StructuredContent)
	if !strings.Contains(string(lookup), "/cluster/dynamic/1") {
		t.Fatal("operation lookup missing link", string(lookup))
	}
	for _, name := range []string{"community_create_article", "community_create_comment"} {
		input := map[string]any{"requestKey": "intent-key", "publishAs": "owner", "title": "Title", "content": "Body", "entityType": "dynamic", "entityId": "1"}
		if name == "community_create_article" {
			delete(input, "entityType")
			delete(input, "entityId")
		} else {
			delete(input, "title")
		}
		result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: input})
		if err != nil || result.IsError {
			t.Fatal(name, result, err)
		}
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "community_list_posts", Arguments: map[string]any{"kind": "dynamic"}})
	if err == nil && !result.IsError {
		t.Fatal("write scope implicitly granted reads")
	}
}

func TestPublicWebURLAndOperationLinks(t *testing.T) {
	for _, origin := range []string{"https://example.com/path/../wrong", "https://user:secret@example.com", "http://example.com", "//example.com", "https://example.com?x=1"} {
		if _, err := newBackend(Config{BackendURL: "http://127.0.0.1:1", ExchangeSecret: strings.Repeat("s", 32), PublicWebURL: origin}); err == nil {
			t.Fatal("invalid origin accepted", origin)
		}
	}
	b, err := newBackend(Config{BackendURL: "http://127.0.0.1:1", ExchangeSecret: strings.Repeat("s", 32), PublicWebURL: "https://starry.example"})
	if err != nil {
		t.Fatal(err)
	}
	row := map[string]any{"action": "article.create", "entityId": "42"}
	b.AddOperationLink(row, "")
	if row["link"] != "https://starry.example/cluster/article/42" {
		t.Fatal(row)
	}
}
