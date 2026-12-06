package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLiveBackendWriteEndToEnd(t *testing.T) {
	base := os.Getenv("STARRY_E2E_BACKEND")
	if base == "" || os.Getenv("STARRY_E2E_WRITE_KEY") == "" {
		t.Skip("write E2E backend not configured")
	}
	handler, err := NewHandler(Config{BackendURL: base, ExchangeSecret: os.Getenv("STARRY_E2E_EXCHANGE_SECRET")})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "live-write", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: authTransport{os.Getenv("STARRY_E2E_WRITE_KEY")}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil || len(tools.Tools) != 4 {
		t.Fatal(tools, err)
	}
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError {
			t.Fatal(name, result, err)
		}
		body, _ := json.Marshal(result.StructuredContent)
		var value struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(body, &value); err != nil {
			t.Fatal(err)
		}
		return value.Data
	}
	for _, scenario := range []struct {
		name, action string
		args         map[string]any
	}{
		{"community_create_dynamic", "dynamic.create", map[string]any{"requestKey": "sdk-dynamic", "publishAs": "ai", "aiIdentityId": os.Getenv("STARRY_E2E_AI_ID"), "nodeId": "1", "content": "SDK dynamic"}},
		{"community_create_article", "article.create", map[string]any{"requestKey": "sdk-article", "publishAs": "owner", "nodeId": "1", "title": "SDK article", "content": "SDK body"}},
		{"community_create_comment", "comment.create", map[string]any{"requestKey": "sdk-comment", "publishAs": "owner", "entityType": "dynamic", "entityId": "100", "content": "SDK comment"}},
	} {
		first := call(scenario.name, scenario.args)
		if first["state"] != "pending_review" {
			t.Fatal(first)
		}
		replay := call(scenario.name, scenario.args)
		if first["operationId"] != replay["operationId"] || first["entityId"] != replay["entityId"] {
			t.Fatal("SDK duplicate", first, replay)
		}
		lookup := call("community_get_operation", map[string]any{"action": scenario.action, "requestKey": scenario.args["requestKey"]})
		if lookup["operationId"] != first["operationId"] {
			t.Fatal(lookup)
		}
	}
}
