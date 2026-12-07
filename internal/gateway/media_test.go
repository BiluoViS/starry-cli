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
		for _, name := range []string{"assets_prepare_upload", "assets_finalize_upload", "assets_get_upload"} {
			if names[name] != granted {
				t.Fatal("scope leakage", name, granted)
			}
			if granted {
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

func TestMediaToolsUseConfiguredEdgeForFreshBytes(t *testing.T) {
	for _, tc := range []struct {
		name, configured, advertised string
		valid                        bool
	}{
		{"production default", "", "https://upload.dustarry.com", true},
		{"self hosted", "https://media.example.test", "https://media.example.test", true},
		{"different origin", "https://media.example.test", "https://upload.dustarry.com", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const ticket = "signed-ticket"
			const receipt = "edge-receipt"
			const assetID = "12345678-1234-4234-8234-123456789abc"
			digest := strings.Repeat("a", 64)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/internal/v1/integration-token/exchange":
					fmt.Fprint(w, `{"success":true,"data":{"token":"delegate","principal":{"ownerUserId":"1000","scopes":["media.upload"]}}}`)
				case r.Method == "GET":
					w.WriteHeader(404)
					fmt.Fprint(w, `{"success":false,"error":{"code":"cas.blob_not_found"}}`)
				case strings.HasSuffix(r.URL.Path, "/prepare"):
					fmt.Fprintf(w, `{"success":true,"data":{"upload_url":%q,"method":"PUT","ticket":%q}}`, tc.advertised+"/uploads/"+ticket, ticket)
				case strings.HasSuffix(r.URL.Path, "/complete"):
					var body map[string]any
					if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer delegate" ||
						json.NewDecoder(r.Body).Decode(&body) != nil || body["ticket"] != ticket || body["receipt"] != receipt {
						t.Error("edge receipt not sent to the control plane")
					}
					fmt.Fprintf(w, `{"success":true,"data":{"sha256":%q,"byte_size":20}}`, digest)
				case r.URL.Path == "/api/v1/authoring/cas/assets" && r.Method == "POST":
					fmt.Fprintf(w, `{"success":true,"data":{"asset_id":%q,"sha256":%q}}`, assetID, digest)
				default:
					t.Error("unexpected upstream call", r.Method, r.URL.Path)
					w.WriteHeader(500)
				}
			}))
			defer upstream.Close()
			handler, err := NewHandler(Config{BackendURL: upstream.URL, ExchangeSecret: strings.Repeat("s", 32),
				CASDirectUploadOrigin: tc.configured})
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(handler)
			defer server.Close()
			ctx := context.Background()
			session, err := mcp.NewClient(&mcp.Implementation{Name: "media-edge-test", Version: "1"}, nil).Connect(ctx,
				&mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{
					Transport: noStoreCheckingTransport{"stai_" + strings.Repeat("b", 80), t},
				}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			args := map[string]any{"sha256": digest, "mediaType": "image/png", "byteSize": 20, "requestKey": "stable-media"}
			plan, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "assets_prepare_upload", Arguments: args})
			if err != nil || plan == nil || plan.IsError == tc.valid {
				t.Fatal(plan, err)
			}
			if !tc.valid {
				return
			}
			raw, _ := json.Marshal(plan.StructuredContent)
			var prepared struct {
				Data struct {
					Present   bool
					UploadURL string
					Method    string
					Ticket    string
				}
			}
			if json.Unmarshal(raw, &prepared) != nil || prepared.Data.Present || prepared.Data.Method != "PUT" ||
				prepared.Data.UploadURL != tc.advertised+"/uploads/"+ticket || prepared.Data.Ticket != ticket {
				t.Fatal("unexpected upload plan:", string(raw))
			}
			args["ticket"], args["receipt"] = prepared.Data.Ticket, receipt
			finalized, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "assets_finalize_upload", Arguments: args})
			if err != nil || finalized == nil || finalized.IsError {
				t.Fatal(finalized, err)
			}
			raw, _ = json.Marshal(finalized.StructuredContent)
			if !strings.Contains(string(raw), assetID) {
				t.Fatal("missing registered asset:", string(raw))
			}
		})
	}
}
