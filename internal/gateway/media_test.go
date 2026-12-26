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

func TestMediaToolsRequireUploadGrantAndUseHostHandleOnly(t *testing.T) {
	for _, granted := range []bool{false, true} {
		key := "stai_" + strings.Repeat("b", 80)
		calls := 0
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/internal/v1/integration-token/exchange" {
				scopes := []string{"identity.read"}
				if granted {
					scopes = append(scopes, "media.upload")
				}
				json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"token": "delegate", "principal": map[string]any{"ownerUserId": "1000", "scopes": scopes}}})
				return
			}
			calls++
			if r.Header.Get("Authorization") != "Bearer delegate" {
				t.Error("wrong media credential")
			}
			if r.Method == "POST" {
				var body map[string]any
				json.NewDecoder(r.Body).Decode(&body)
				if body["client_mutation_id"] != "stable-media" || body["sha256"] != strings.Repeat("a", 64) {
					t.Error("handle or intent changed")
				}
				w.WriteHeader(201)
			}
			if strings.Contains(r.URL.Path, "/blobs/") {
				w.Write([]byte(`{"success":true,"data":{"sha256":"` + strings.Repeat("a", 64) + `","byte_size":20}}`))
			} else {
				w.Write([]byte(`{"success":true,"data":{"asset_id":"12345678-1234-4234-8234-123456789abc","sha256":"` + strings.Repeat("a", 64) + `"}}`))
			}
		}))
		handler, _ := NewHandler(Config{BackendURL: upstream.URL, ExchangeSecret: strings.Repeat("s", 32)})
		server := httptest.NewServer(handler)
		ctx := context.Background()
		session, err := mcp.NewClient(&mcp.Implementation{Name: "media-test", Version: "1"}, nil).Connect(ctx,
			&mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: noStoreCheckingTransport{key, t}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		list, _ := session.ListTools(ctx, &mcp.ListToolsParams{})
		names := map[string]bool{}
		for _, tool := range list.Tools {
			names[tool.Name] = true
		}
		for _, name := range []string{"assets_prepare_upload", "assets_finalize_upload", "assets_get_upload", "assets_upload_status", "assets_upload_grant", "assets_cancel_upload"} {
			if names[name] != granted {
				t.Fatal("scope leakage", name, granted)
			}
			if granted && name == "assets_get_upload" {
				out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{
					"sha256": strings.Repeat("a", 64), "mediaType": "image/png", "byteSize": 20, "requestKey": "stable-media"}})
				if err != nil || out.IsError {
					t.Fatal(out, err)
				}
			}
		}
		if names["catalog_set_character_media"] || names["assets_publish"] {
			t.Fatal("upload implies write/publish")
		}
		if granted {
			before := calls
			out, _ := session.CallTool(ctx, &mcp.CallToolParams{Name: "assets_finalize_upload", Arguments: map[string]any{"file": "/private/local.png"}})
			if out == nil || !out.IsError || calls != before {
				t.Fatal("server path accepted", out)
			}
		}
		session.Close()
		server.Close()
		upstream.Close()
	}
}
