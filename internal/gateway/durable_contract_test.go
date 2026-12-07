package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/allenvissong-source/starry-cli/pkg/community"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDurableToolsDiscoveryAndHTTPContract(t *testing.T) {
	const id = "12345678-1234-4234-8234-123456789abc"
	const key = "durable-intent"
	digest := strings.Repeat("a", 64)
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/v1/integration-token/exchange" {
			var input struct {
				APIKey string `json:"apiKey"`
			}
			json.NewDecoder(r.Body).Decode(&input)
			var scopes []string
			switch input.APIKey {
			case "stai_full":
				scopes = []string{"assets.character.read", "assets.character.package.read", "assets.character.publish", "assets.publish.as_owner", "catalog.character.read"}
			case "stai_library":
				scopes = []string{"catalog.character.read"}
			case "stai_public":
				scopes = []string{"assets.character.read"}
			}
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": community.ExchangeResult{
				Token: "delegate", Principal: community.Principal{OwnerUserID: "1000", Scopes: scopes},
			}})
			return
		}
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer delegate" {
			t.Error("incorrect delegated credential")
		}
		if r.URL.Path == "/api/v1/reading/deliveries/character/"+key {
			if r.Method != "GET" {
				t.Error("delivery fact must be a read")
			}
			fmt.Fprintf(w, `{"success":true,"data":{"request_key":%q,"resource_type":"character","account_resource_id":%q,"source_revision_id":%q,"delivery_manifest_digest":%q,"committed_at":"2026-12-01T00:00:00Z","url":"hidden","dependencies":["hidden"]}}`, key, id, id, digest)
			return
		}
		if r.Method != "POST" {
			t.Error("incorrect write method")
		}
		var input map[string]any
		json.NewDecoder(r.Body).Decode(&input)
		switch r.URL.Path {
		case "/api/v1/authoring/assets/character/acquisition-plan":
			if input["mode"] != "durable" || input["expectedRevision"] != id {
				t.Error("lost durable plan input")
			}
		case "/api/v1/authoring/assets/character/collaboration/acquire":
			if input["mode"] != "durable" || input["planHash"] != digest || input["expectedRevision"] != id {
				t.Error("lost reviewed durable intent")
			}
		case "/api/v1/authoring/assets/character/publish":
			if input["deliveryTermsVersion"] != "local-copy-v1" || input["snapshot"] != digest {
				t.Error("lost explicit publication consent")
			}
		default:
			t.Error("unexpected HTTP route", r.URL.Path)
		}
		if r.URL.Path != "/api/v1/authoring/assets/character/acquisition-plan" && r.Header.Get("Idempotency-Key") != key {
			t.Error("lost stable request key")
		}
		fmt.Fprint(w, `{"success":true,"data":{"state":"account_committed"}}`)
	}))
	defer upstream.Close()
	handler, err := NewHandler(Config{BackendURL: upstream.URL, ExchangeSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx := context.Background()
	for _, credential := range []string{"stai_full", "stai_library", "stai_public"} {
		session, err := mcp.NewClient(&mcp.Implementation{Name: "durable-test", Version: "1"}, nil).Connect(ctx,
			&mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: authTransport{credential}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		list, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		tools := map[string]*mcp.Tool{}
		for _, tool := range list.Tools {
			tools[tool.Name] = tool
			if strings.HasPrefix(tool.Name, "device") || strings.HasPrefix(tool.Name, "local_") {
				t.Fatal("local device operation exposed", tool.Name)
			}
		}
		if (tools["assets_get_delivery_fact"] != nil) != (credential != "stai_public") {
			t.Fatal("delivery fact discovery must require catalog read")
		}
		if credential != "stai_full" {
			if tools["assets_acquire"] != nil || tools["assets_publish"] != nil {
				t.Fatal("ungranted write tool exposed")
			}
			continue
		}
		for _, name := range []string{"assets_plan_acquisition", "assets_acquire", "assets_publish", "assets_preview_publish", "assets_get_delivery_fact"} {
			if tools[name] == nil {
				t.Fatal("missing durable tool", name)
			}
		}
		for name, required := range map[string][]string{
			"assets_plan_acquisition": {"type", "owner", "slug", "revision", "mode"},
			"assets_acquire":          {"type", "owner", "slug", "expectedRevision", "mode", "requestKey", "planHash"},
		} {
			var schema struct {
				Required   []string                   `json:"required"`
				Properties map[string]json.RawMessage `json:"properties"`
			}
			raw, _ := json.Marshal(tools[name].InputSchema)
			if err := json.Unmarshal(raw, &schema); err != nil {
				t.Fatal(err)
			}
			for _, field := range required {
				if !slices.Contains(schema.Required, field) {
					t.Fatal("schema omitted required field", name, field)
				}
			}
			for _, field := range []string{"selection", "skillUpdate", "suggestionId", "publishAs"} {
				if schema.Properties[field] != nil {
					t.Fatal("unrelated acquisition schema field", name, field)
				}
			}
		}
		for _, row := range []struct {
			name, input string
			reject      bool
		}{
			{"assets_plan_acquisition", fmt.Sprintf(`{"type":"character","owner":"1000","slug":"card","revision":%q,"mode":"durable"}`, id), false},
			{"assets_acquire", fmt.Sprintf(`{"type":"character","owner":"1000","slug":"card","expectedRevision":%q,"mode":"durable","requestKey":%q,"planHash":%q}`, id, key, digest), false},
			{"assets_publish", fmt.Sprintf(`{"type":"character","draftId":%q,"slug":"card","publishAs":"owner","previewId":%q,"snapshot":%q,"requestKey":%q,"deliveryTermsVersion":"local-copy-v1"}`, id, id, digest, key), false},
			{"assets_get_delivery_fact", fmt.Sprintf(`{"type":"character","requestKey":%q}`, key), false},
			{"assets_preview_publish", fmt.Sprintf(`{"type":"character","draftId":%q,"slug":"card","publishAs":"owner","requestKey":%q,"deliveryTermsVersion":"local-copy-v1"}`, id, key), true},
			{"assets_publish", fmt.Sprintf(`{"type":"character","draftId":%q,"slug":"card","publishAs":"owner","previewId":%q,"snapshot":%q,"requestKey":%q,"deliveryTermsVersion":null}`, id, id, digest, key), true},
			{"assets_plan_acquisition", fmt.Sprintf(`{"type":"character","owner":"1000","slug":"card","revision":%q,"mode":"durable","selection":null}`, id), true},
			{"assets_plan_acquisition", fmt.Sprintf(`{"type":"character","owner":"1000","slug":"card","revision":%q,"mode":"read_only"}`, id), true},
			{"assets_plan_acquisition", fmt.Sprintf(`{"type":"character","owner":"1000","slug":"card","revision":%q}`, id), true},
			{"assets_acquire", fmt.Sprintf(`{"type":"character","owner":"1000","slug":"card","expectedRevision":%q,"mode":"durable","requestKey":%q,"planHash":%q,"skillUpdate":{}}`, id, key, digest), true},
		} {
			t.Run(row.name+"/"+fmt.Sprint(row.reject)+"/"+row.input, func(t *testing.T) {
				before := calls.Load()
				result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: row.name, Arguments: json.RawMessage(row.input)})
				if row.reject {
					if err == nil && !result.IsError || calls.Load() != before {
						t.Fatal("invalid intent reached upstream", result, err)
					}
					return
				}
				if err != nil || result.IsError || calls.Load() != before+1 {
					t.Fatal("durable intent failed", result, err)
				}
				if row.name == "assets_get_delivery_fact" {
					raw, _ := json.Marshal(result.StructuredContent)
					var output struct {
						Data map[string]any `json:"data"`
					}
					if json.Unmarshal(raw, &output) != nil || len(output.Data) != 6 || output.Data["request_key"] != key || output.Data["delivery_manifest_digest"] != digest {
						t.Fatal("delivery fact leaked extra data or lost root proof", string(raw))
					}
				}
			})
		}
	}
}
