package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/community"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type streamObserver struct {
	key  string
	done chan struct{}
}
type observedBody struct {
	io.ReadCloser
	done chan struct{}
}

func (b observedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		select {
		case b.done <- struct{}{}:
		default:
		}
	}
	return n, err
}
func (s streamObserver) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := (authTransport{s.key}).RoundTrip(r)
	if err == nil && strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		resp.Body = observedBody{resp.Body, s.done}
	}
	return resp, err
}

func TestSDKSubscriptionUpdateReconnectRevocationAndIsolation(t *testing.T) {
	for _, domain := range []struct{ name, uri, path string }{
		{"community", community.InboxURI, "/api/v1/community/inbox"},
		{"assets", community.AssetsInboxURI, "/api/v1/inbox/unread-count"},
	} {
		t.Run(domain.name, func(t *testing.T) {
			var mu sync.Mutex
			revision := "one"
			assetsRev := int64(1)
			revoked := false
			polls := 0
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.URL.Path == "/internal/v1/integration-token/exchange" {
					var input struct {
						APIKey string `json:"apiKey"`
					}
					json.NewDecoder(r.Body).Decode(&input)
					if revoked && input.APIKey == "stai_a" {
						w.WriteHeader(401)
						w.Write([]byte(`{"success":false,"error":{"code":"integration.unauthorized"}}`))
						return
					}
					owner := "1000"
					scopes := []string{"community.read", "assets.character.read", "assets.character.notifications.read"}
					if input.APIKey == "stai_b" {
						owner = "1001"
						scopes = []string{"identity.read"}
					}
					json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"token": input.APIKey, "principal": community.Principal{OwnerUserID: owner, Scopes: scopes}}})
					return
				}
				if r.URL.Path == domain.path {
					polls++
					if domain.name == "assets" {
						json.NewEncoder(w).Encode(map[string]any{"unreadCount": 1, "revision": assetsRev})
					} else {
						json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]string{"cursor": revision}})
					}
					return
				}
				t.Error("unexpected API path", r.URL.Path)
			}))
			defer backend.Close()
			handler, err := NewHandler(Config{BackendURL: backend.URL, ExchangeSecret: strings.Repeat("s", 32)})
			if err != nil {
				t.Fatal(err)
			}
			// 短服务器写超时验证 subscriptions/listen 单独解除 deadline。
			server := httptest.NewUnstartedServer(handler)
			server.Config.WriteTimeout = time.Second
			server.Start()
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
			defer cancel()
			connect := func(key string) (*mcp.ClientSession, <-chan string, <-chan struct{}) {
				t.Helper()
				events := make(chan string, 8)
				closed := make(chan struct{}, 8)
				client := mcp.NewClient(&mcp.Implementation{Name: "subscriber", Version: "1"}, &mcp.ClientOptions{
					ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) { events <- req.Params.URI },
				})
				session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: streamObserver{key, closed}}}, nil)
				if err != nil {
					t.Fatal(err)
				}
				return session, events, closed
			}
			a, events, _ := connect("stai_a")
			defer a.Close()
			b, _, _ := connect("stai_b")
			defer b.Close()
			resources, err := b.ListResources(ctx, nil)
			if err != nil || len(resources.Resources) != 0 {
				t.Fatal("read resource leaked", resources, err)
			}
			// SDK 对无权限资源订阅协商空集合；不能读取资源或启动后端轮询。
			b.Subscribe(ctx, &mcp.SubscribeParams{URI: domain.uri})
			if _, err := b.ReadResource(ctx, &mcp.ReadResourceParams{URI: domain.uri}); err == nil {
				t.Fatal("unapproved resource readable")
			}
			if err := a.Subscribe(ctx, &mcp.SubscribeParams{URI: domain.uri}); err != nil {
				t.Fatal(err)
			}
			wait := func(ch <-chan string) {
				t.Helper()
				select {
				case uri := <-ch:
					if uri != domain.uri {
						t.Fatal(uri)
					}
				case <-ctx.Done():
					t.Fatal("missing resource update", ctx.Err())
				}
			}
			wait(events)
			mu.Lock()
			revision = "two"
			assetsRev = 2
			mu.Unlock()
			wait(events)
			read, err := a.ReadResource(ctx, &mcp.ReadResourceParams{URI: domain.uri})
			expectedToken := "two"
			if domain.name == "assets" {
				expectedToken = `"revision":2`
			}
			if err != nil || !strings.Contains(read.Contents[0].Text, expectedToken) {
				t.Fatal(read, err)
			}
			a.Close()
			a2, events2, closed := connect("stai_a")
			defer a2.Close()
			if err := a2.Subscribe(ctx, &mcp.SubscribeParams{URI: domain.uri}); err != nil {
				t.Fatal(err)
			}
			wait(events2)
			mu.Lock()
			revoked = true
			mu.Unlock()
			select {
			case <-closed:
			case <-ctx.Done():
				t.Fatal("revoked subscription did not close")
			}
			mu.Lock()
			before := polls
			mu.Unlock()
			if _, err := a2.ReadResource(ctx, &mcp.ReadResourceParams{URI: domain.uri}); err == nil {
				t.Fatal("revoked resource still readable")
			}
			mu.Lock()
			after := polls
			mu.Unlock()
			if after != before {
				t.Fatal("revoked client polled content")
			}
		})
	}
}
