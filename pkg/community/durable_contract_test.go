package community_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/allenvissong-source/starry-cli/pkg/community"
)

// Exercise the public dispatcher, not the generic HTTP client. A successful raw
// HTTP request alone does not show that MCP can bind the new release contract.
func TestDurableDispatchContract(t *testing.T) {
	const id = "12345678-1234-4234-8234-123456789abc"
	const key = "gate-request"
	digest := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, method, path string
		input              map[string]any
		reject             bool
	}{
		{"assets_plan_acquisition", "POST", "/api/v1/authoring/assets/character/acquisition-plan", map[string]any{"type": "character", "owner": "1000", "slug": "card", "mode": "durable", "revision": id}, false},
		{"assets_acquire", "POST", "/api/v1/authoring/assets/character/collaboration/acquire", map[string]any{"type": "character", "owner": "1000", "slug": "card", "mode": "durable", "expectedRevision": id, "requestKey": key, "planHash": digest}, false},
		{"assets_publish", "POST", "/api/v1/authoring/assets/character/publish", map[string]any{"type": "character", "requestKey": key, "draftId": id, "slug": "card", "publishAs": "owner", "previewId": id, "snapshot": digest, "deliveryTermsVersion": "local-copy-v1"}, false},
		{"assets_preview_publish", "", "", map[string]any{"type": "character", "requestKey": key, "draftId": id, "slug": "card", "publishAs": "owner", "deliveryTermsVersion": "local-copy-v1"}, true},
		{"assets_get_delivery_fact", "GET", "/api/v1/reading/deliveries/character/" + key, map[string]any{"type": "character", "requestKey": key}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != tc.method || r.URL.RequestURI() != tc.path || r.Header.Get("Authorization") != "Bearer synthetic" {
					t.Errorf("unexpected HTTP request: %s %s", r.Method, r.URL.Path)
				}
				if r.Method == "GET" {
					fmt.Fprintf(w, `{"success":true,"data":{"request_key":%q,"resource_type":"character","account_resource_id":%q,"source_revision_id":%q,"delivery_manifest_digest":%q,"committed_at":"2026-12-01T00:00:00Z","url":"not-for-history","dependencies":["hidden"]}}`, key, id, id, digest)
					return
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				for _, field := range []string{"mode", "planHash", "deliveryTermsVersion"} {
					if val, expected := tc.input[field]; expected && body[field] != val {
						t.Errorf("lost %s", field)
					}
				}
				fmt.Fprint(w, `{"success":true,"data":{"state":"account_committed"}}`)
			}))
			defer srv.Close()
			client, err := community.NewClient(community.Config{BackendURL: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			out, err := client.Call(context.Background(), "synthetic", tc.name, raw)
			if tc.reject {
				if err == nil || calls != 0 {
					t.Fatal("preview accepted terms")
				}
				return
			}
			if err != nil || calls != 1 {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
			if tc.name == "assets_get_delivery_fact" {
				wire, err := json.Marshal(out["data"])
				var obj map[string]any
				if err != nil || json.Unmarshal(wire, &obj) != nil || len(obj) != 6 || obj["request_key"] != key || obj["delivery_manifest_digest"] != digest {
					t.Fatal("SDK did not return a minimal root fact")
				}
			}
		})
	}
}
