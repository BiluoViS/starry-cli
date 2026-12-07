package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPAuthorAndResourceUIDsPreservePrecisionAndRejectOldIDs(t *testing.T) {
	key := "stai_" + strings.Repeat("a", 80)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/v1/integration-token/exchange" {
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
				"token": "delegate", "principal": map[string]any{
					"ownerUserId": "9007199254740993",
					"scopes":      []string{"community.read", "assets.character.read"},
				},
			}})
			return
		}
		calls.Add(1)
		uid := r.URL.Query().Get("authorId")
		switch r.URL.Path {
		case "/api/v1/community/posts":
		case "/api/v1/reading/assets":
			uid = r.URL.Query().Get("author")
		default:
			parts := strings.Split(r.URL.Path, "/")
			if len(parts) != 9 || parts[5] != "character" || parts[7] != "dragon" || parts[8] != "lineage" {
				t.Errorf("unexpected resource path: %s", r.URL.Path)
				return
			}
			uid = parts[6]
		}
		if uid != "0" && uid != "1000" && uid != "9007199254740993" && uid != "9223372036854775807" && uid != "me" {
			t.Errorf("UID changed on the wire: %q", uid)
		}
		json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
			"items": []any{}, "page": map[string]any{"hasMore": false, "nextCursor": "", "endReason": "complete"},
		}})
	}))
	defer upstream.Close()
	handler, err := NewHandler(Config{BackendURL: upstream.URL, ExchangeSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "uid-test", Version: "1"}, nil).Connect(
		context.Background(), &mcp.StreamableClientTransport{
			Endpoint:   server.URL,
			HTTPClient: &http.Client{Transport: noStoreCheckingTransport{key, t}},
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	for _, tool := range []struct {
		name, field string
	}{
		{"community_list_posts", "authorId"},
		{"assets_search", "author"},
		{"assets_list_lineage", "owner"},
	} {
		args := map[string]any{"type": "character"}
		if tool.name == "community_list_posts" {
			args = map[string]any{"source": "latest"}
		}
		if tool.field == "owner" {
			args["slug"] = "dragon"
		}
		for _, uid := range []string{"0", "1000", "9007199254740993", "9223372036854775807"} {
			args[tool.field] = uid
			before := calls.Load()
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool.name, Arguments: args})
			if err != nil || result.IsError || calls.Load() != before+1 {
				t.Fatalf("%s UID %s failed: %+v %v", tool.name, uid, result, err)
			}
		}
		if tool.field == "authorId" {
			args[tool.field] = "me"
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool.name, Arguments: args})
			if err != nil || result.IsError {
				t.Fatalf("me filter failed: %+v %v", result, err)
			}
		}
		for _, uid := range []any{"user_old", "owner:1", "01", "+1000", "-1", "1e3", "１０００", "9223372036854775808", json.Number("9007199254740993")} {
			args[tool.field] = uid
			before := calls.Load()
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool.name, Arguments: args})
			if err == nil && !result.IsError {
				t.Fatalf("%s accepted invalid UID %v", tool.name, uid)
			}
			if calls.Load() != before {
				t.Fatalf("%s forwarded invalid UID %v", tool.name, uid)
			}
		}
	}
}
