package assets

import (
	"context"
	"encoding/json"
	"github.com/allenvissong-source/starry-cli/pkg/transport"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMediaRejectsLegacyTicketAndServerPath(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(500) }))
	defer server.Close()
	c, _ := transport.NewClient(transport.Config{BackendURL: server.URL})
	for _, raw := range []string{
		`{"file":"/private/local.png"}`,
		`{"sha256":"` + strings.Repeat("a", 64) + `","mediaType":"image/png","byteSize":3,"requestKey":"intent","ticket":"legacy"}`,
		`{"sha256":"` + strings.Repeat("a", 64) + `","mediaType":"image/png","byteSize":3,"requestKey":"intent"}`,
	} {
		if _, e := Media(context.Background(), c, "token", "assets_finalize_upload", json.RawMessage(raw)); e == nil {
			t.Fatal("legacy/local/missing task accepted")
		}
	}
	if calls != 0 {
		t.Fatal("invalid input reached backend")
	}
}
func TestMediaDownloadRejectsHrefAndWrongFixedSelector(t *testing.T) {
	for _, fixed := range []bool{false, true} {
		t.Run(map[bool]string{false: "workspace", true: "published"}[fixed], func(t *testing.T) {
			const id = "12345678-1234-4234-8234-123456789abc"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if fixed {
					json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"fileRefId": "wrong", "mediaAssetId": id, "href": "https://foreign.invalid/bytes"}})
				} else {
					json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"role": "avatar", "assetId": id, "href": "https://foreign.invalid/bytes"}})
				}
			}))
			defer server.Close()
			c, _ := transport.NewClient(transport.Config{BackendURL: server.URL})
			in := DownloadInput{Source: "workspace", Type: "character", ID: id, MediaRole: "avatar", Output: t.TempDir() + "/target"}
			if fixed {
				in = DownloadInput{Source: "published", Type: "character", Owner: "1000", Slug: "asset", Revision: id, FileRefID: id, Output: t.TempDir() + "/target"}
			}
			if _, e := Download(context.Background(), c, "token", in); e == nil {
				t.Fatal("old or mismatched delivery accepted")
			}
		})
	}
}
