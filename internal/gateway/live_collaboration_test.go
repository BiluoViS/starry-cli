package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/community"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLiveResourceCollaborationSubscriptionProtocol(t *testing.T) {
	base, credential := os.Getenv("STARRY_COLLAB_BACKEND"), os.Getenv("STARRY_COLLAB_CREDENTIAL")
	if base == "" || credential == "" {
		t.Skip("disposable collaboration fixture not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var address map[string]any
	if json.Unmarshal([]byte(os.Getenv("STARRY_COLLAB_ADDRESS")), &address) != nil {
		t.Fatal("invalid fixture")
	}
	events := make(chan string, 16)
	connect := func() *mcp.ClientSession {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "live-collaboration", Version: "1"}, &mcp.ClientOptions{
			ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) { events <- req.Params.URI },
		})
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: os.Getenv("STARRY_COLLAB_ENDPOINT"),
			HTTPClient: &http.Client{Transport: authTransport{credential}}}, nil)
		if err != nil {
			t.Fatal("initialize", err)
		}
		return session
	}
	session := connect()
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range tools.Tools {
		names[tool.Name] = true
	}
	for _, name := range []string{"assets_get_suggestion", "assets_list_suggestions", "assets_create_comment", "assets_list_notifications", "assets_get_operation"} {
		if !names[name] {
			t.Fatal("missing tool", name)
		}
	}
	call := func(name string, args map[string]any) {
		t.Helper()
		out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || out.IsError {
			t.Fatal("tool", name, err)
		}
	}
	call("assets_get_suggestion", address)
	side := map[string]any{}
	for k, v := range address {
		side[k] = v
	}
	side["side"], side["bodyLimit"] = "proposal", 1000
	call("assets_get_suggestion", side)
	for _, uri := range []string{community.InboxURI, community.AssetsInboxURI} {
		if err := session.Subscribe(ctx, &mcp.SubscribeParams{URI: uri}); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(wanted string) {
		t.Helper()
		for {
			select {
			case got := <-events:
				if got == wanted {
					return
				}
			case <-ctx.Done():
				t.Fatal("missing subscription event", wanted)
			}
		}
	}
	seen := map[string]bool{}
	for len(seen) < 2 {
		select {
		case uri := <-events:
			seen[uri] = true
		case <-ctx.Done():
			t.Fatal("two inbox subscriptions unavailable")
		}
	}
	sdk, err := community.NewClient(community.Config{BackendURL: base})
	if err != nil {
		t.Fatal(err)
	}
	comment := json.RawMessage(os.Getenv("STARRY_COLLAB_COMMENT"))
	first, err := sdk.Call(ctx, os.Getenv("STARRY_COLLAB_ACTOR_TOKEN"), "assets_create_comment", comment)
	if err != nil {
		t.Fatal("comment", err)
	}
	again, err := sdk.Call(ctx, os.Getenv("STARRY_COLLAB_ACTOR_TOKEN"), "assets_create_comment", comment)
	if err != nil {
		t.Fatal("comment replay", err)
	}
	a, _ := json.Marshal(first["data"])
	b, _ := json.Marshal(again["data"])
	if string(a) != string(b) {
		t.Fatal("comment replay changed")
	}
	wait(community.AssetsInboxURI)
	read, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: community.AssetsInboxURI})
	if err != nil || len(read.Contents) != 1 {
		t.Fatal("resource read", err)
	}
	call("assets_list_notifications", map[string]any{"type": address["type"], "limit": 1})
	session.Close()
	for len(events) > 0 {
		<-events
	}
	session = connect()
	defer session.Close()
	if err := session.Subscribe(ctx, &mcp.SubscribeParams{URI: community.AssetsInboxURI}); err != nil {
		t.Fatal(err)
	}
	wait(community.AssetsInboxURI)
	if _, err := sdk.Request(ctx, "DELETE", "/api/v1/integrations/"+os.Getenv("STARRY_COLLAB_CONNECTION"), os.Getenv("STARRY_COLLAB_OWNER_TOKEN"), nil); err != nil {
		t.Fatal("revoke", err)
	}
	if _, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: community.AssetsInboxURI}); err == nil {
		t.Fatal("revoked resource remained readable")
	}
}
