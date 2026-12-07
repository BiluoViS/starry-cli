package assets

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

func TestDeliveryFactPreservesRequestKeyWithEmbeddedDots(t *testing.T) {
	const key = "a..b"
	const id = "12345678-1234-4234-8234-123456789abc"
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v1/reading/deliveries/character/"+key {
			t.Error("delivery fact address changed", r.Method, r.URL)
		}
		fmt.Fprintf(w, `{"success":true,"data":{"request_key":%q,"resource_type":"character","account_resource_id":%q,"source_revision_id":%q,"delivery_manifest_digest":%q,"committed_at":"2026-12-01T00:00:00Z"}}`,
			key, id, id, strings.Repeat("a", 64))
	}))
	defer server.Close()
	client, err := transport.NewClient(transport.Config{BackendURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	fact, err := GetDeliveryFact(context.Background(), client, "delegate",
		DeliveryFactInput{Type: "character", RequestKey: key})
	if err != nil || fact.RequestKey != key || calls != 1 {
		t.Fatalf("valid historical delivery key failed: %#v, %v, calls=%d", fact, err, calls)
	}
}
