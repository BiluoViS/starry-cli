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

func TestActionDispatchPreservesLargeVersionsAndExplicitNull(t *testing.T) {
	const version = "9007199254740993"
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/v1/integration-token/exchange" {
			fmt.Fprint(w, `{"success":true,"data":{"token":"delegate","principal":{"ownerUserId":"1000","scopes":["catalog.character.write"]}}}`)
			return
		}
		calls++
		if r.URL.Path != "/api/v1/authoring/catalog/character.update" {
			t.Error("incorrect action route")
		}
		var input struct {
			ExpectedVersion json.Number                `json:"expectedVersion"`
			Fields          map[string]json.RawMessage `json:"fields"`
		}
		if json.NewDecoder(r.Body).Decode(&input) != nil || input.ExpectedVersion.String() != version || string(input.Fields["description"]) != "null" {
			t.Error("original version or explicit null was changed", input)
		}
		fmt.Fprint(w, `{"success":true,"data":{"result":{"state":"saved"}}}`)
	}))
	defer upstream.Close()
	handler, err := NewHandler(Config{BackendURL: upstream.URL, ExchangeSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx := context.Background()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "preservation-test", Version: "1"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: authTransport{"stai_manual"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "catalog_update_character", Arguments: json.RawMessage(
		`{"requestKey":"exact-intent","id":"12345678-1234-4234-8234-123456789abc","expectedVersion":` + version + `,"expectedReadingVersion":"fixed-version","fields":{"description":null}}`)})
	if err != nil || result.IsError || calls != 1 {
		t.Fatal("original intent failed", result, err, calls)
	}
}
