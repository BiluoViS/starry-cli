package catalog

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

func TestCatalogReadingPagePolicyFollowsEndpoint(t *testing.T) {
	const id = "12345678-1234-7234-8234-123456789abc"
	for _, tt := range []struct {
		name, action, args, data string
		valid                    bool
	}{
		{"list missing page", "catalog_list_characters", `{}`, `{"items":[]}`, false},
		{"content missing page", "catalog_get_character", `{"id":"` + id + `","group":"basic"}`, `{"id":"` + id + `"}`, false},
		{"content with page", "catalog_get_character", `{"id":"` + id + `"}`, `{"items":[],"page":{"hasMore":false,"nextCursor":"","endReason":"complete"}}`, true},
		{"media delivery", "catalog_get_character", `{"id":"` + id + `","mediaRole":"avatar"}`, `{"assetId":"` + id + `"}`, true},
		{"use access", "catalog_check_use_access", `{"type":"character","id":"` + id + `"}`, `{"allowed":true}`, true},
		{"edit access", "catalog_check_edit_access", `{"type":"character","id":"` + id + `"}`, `{"allowed":true}`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(`{"success":true,"data":` + tt.data + `}`))
			}))
			defer server.Close()
			client, _ := transport.NewClient(transport.Config{BackendURL: server.URL})
			out, err := Call(t.Context(), client, "delegated", tt.action, json.RawMessage(tt.args))
			if tt.valid {
				if err != nil || string(out["data"].(json.RawMessage)) != tt.data {
					t.Fatalf("response changed: %v, %v", out, err)
				}
			} else if api, ok := err.(*transport.APIError); !ok || api.Code != "invalid_page" || out != nil {
				t.Fatalf("expected invalid_page, got %v, %v", out, err)
			}
		})
	}
}
