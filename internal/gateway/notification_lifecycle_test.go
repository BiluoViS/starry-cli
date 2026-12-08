package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestListNotificationRequestsCannotKeepStreamsOpen(t *testing.T) {
	var authenticationCalls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/integration-token/exchange" {
			t.Errorf("unexpected notification side effect: %s", r.URL.Path)
		}
		authenticationCalls.Add(1)
		io.WriteString(w, `{"success":true,"data":{"token":"delegate","principal":{"ownerUserId":"1000","integrationId":"connection","scopes":["identity.read","community.read"]}}}`)
	}))
	defer backend.Close()
	handler, err := NewHandler(Config{BackendURL: backend.URL, ExchangeSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "notification-test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: server.URL, HTTPClient: &http.Client{Transport: authTransport{"stai_manual"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	caps := session.InitializeResult().Capabilities
	if caps.Tools.ListChanged || caps.Resources.ListChanged || caps.Prompts != nil && caps.Prompts.ListChanged || !caps.Resources.Subscribe {
		t.Fatalf("unsupported list notifications or missing resource subscriptions: %+v", caps)
	}
	for _, notifications := range []map[string]bool{
		{"toolsListChanged": true},
		{"resourcesListChanged": true},
		{"promptsListChanged": true},
		{"toolsListChanged": true, "resourcesListChanged": true, "promptsListChanged": true},
	} {
		data, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "subscriptions/listen",
			"params": map[string]any{"notifications": notifications, "_meta": map[string]any{
				mcp.MetaKeyProtocolVersion:    "2026-07-28",
				mcp.MetaKeyClientInfo:         map[string]any{"name": "notification-test", "version": "1"},
				mcp.MetaKeyClientCapabilities: map[string]any{},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		request, err := http.NewRequestWithContext(ctx, "POST", server.URL, strings.NewReader(string(data)))
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer stai_manual")
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept", "application/json, text/event-stream")
		request.Header.Set("MCP-Protocol-Version", "2026-07-28")
		request.Header.Set("Mcp-Method", "subscriptions/listen")
		before := authenticationCalls.Load()
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 16<<10))
		response.Body.Close()
		cancel()
		if readErr != nil || response.StatusCode != 200 ||
			!strings.Contains(string(body), `"notifications":{}`) ||
			!strings.Contains(string(body), `"result":`) || authenticationCalls.Load() != before+1 {
			t.Fatalf("list-only stream did not finish without side effects: status=%d body=%s err=%v", response.StatusCode, body, readErr)
		}
	}
}
