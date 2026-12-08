package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/actions"
	"github.com/allenvissong-source/starry-cli/pkg/community"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type requestKey struct{}

var Version = "development"

type requestIdentity struct {
	token     string
	principal community.Principal
	apiKey    string
	expiresAt time.Time
}

type noStoreResponseWriter struct{ http.ResponseWriter }

func (w noStoreResponseWriter) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.ResponseWriter.WriteHeader(status)
}
func (w noStoreResponseWriter) Write(body []byte) (int, error) {
	w.Header().Set("Cache-Control", "no-store, no-transform")
	return w.ResponseWriter.Write(body)
}
func (w noStoreResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type subscriptionSlots struct {
	mu    sync.Mutex
	count map[string]int
	total int
}

func (s *subscriptionSlots) acquire(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.total >= 256 || s.count[key] >= 4 {
		return false
	}
	s.count[key]++
	s.total++
	return true
}
func (s *subscriptionSlots) release(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count[key]--
	s.total--
	if s.count[key] == 0 {
		delete(s.count, key)
	}
}

func NewHandler(cfg Config) (http.Handler, error) {
	b, err := newBackend(cfg)
	if err != nil {
		return nil, err
	}
	metadataPath, metadataURL := "", ""
	if b.resource != "" {
		resource, _ := url.Parse(b.resource)
		metadataPath = "/.well-known/oauth-protected-resource" + strings.TrimRight(resource.Path, "/")
		metadataURL = resource.Scheme + "://" + resource.Host + metadataPath
	}
	challenge := func(w http.ResponseWriter, invalid bool) {
		if metadataURL != "" {
			value := `Bearer resource_metadata="` + metadataURL + `"`
			if invalid {
				value += `, error="invalid_token"`
			}
			w.Header().Set("WWW-Authenticate", value)
		}
	}
	slots := &subscriptionSlots{count: map[string]int{}}
	handler := mcp.NewStreamableHTTPHandler(func(req *http.Request) *mcp.Server {
		return newServer(b, req.Context().Value(requestKey{}).(requestIdentity), slots)
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Vary", "Authorization, Origin")
		if metadataURL != "" && (r.URL.Path == metadataPath || r.URL.Path == "/.well-known/oauth-protected-resource") {
			if r.Method != "GET" {
				w.Header().Set("Allow", "GET")
				http.Error(w, "method not allowed", 405)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{
				"resource": b.resource, "authorization_servers": []string{b.issuer},
				"bearer_methods_supported": []string{"header"}, "scopes_supported": community.AgentScopes,
			})
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && !slices.Contains(cfg.AllowedOrigins, origin) {
			http.Error(w, "origin not allowed", 403)
			return
		}
		if r.Method != "POST" {
			w.Header().Set("Allow", "POST")
			http.Error(w, "method not allowed", 405)
			return
		}
		header := r.Header.Get("Authorization")
		scheme, key, found := strings.Cut(header, " ")
		if !found || !strings.EqualFold(scheme, "Bearer") || key == "" || len(key) > 16<<10 ||
			strings.ContainsAny(key, " \t\r\n") {
			challenge(w, header != "")
			http.Error(w, "integration credential required", 401)
			return
		}
		result, err := b.authenticate(r.Context(), key)
		if err != nil {
			status := 503
			var api *community.APIError
			if errors.As(err, &api) && (api.Status == 401 || api.Status == 403) {
				status = api.Status
			}
			if status == 401 {
				challenge(w, true)
			}
			http.Error(w, "integration access unavailable", status)
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, (4<<20)+(64<<10)))
		if err != nil {
			http.Error(w, "invalid request body", 413)
			return
		}
		var envelope struct {
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		json.Unmarshal(data, &envelope)
		if len(data) > 64<<10 && (envelope.Method != "tools/call" || actions.InputLimit(envelope.Params.Name) <= 64<<10) {
			http.Error(w, "invalid request body", 413)
			return
		}
		if envelope.Method == "subscriptions/listen" {
			// 只对长订阅解除服务器写超时，普通 RPC 保持原有上限。
			if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
				http.Error(w, "stream unavailable", 503)
				return
			}
			w.Header().Set("X-Accel-Buffering", "no")
		}
		var expiresAt time.Time
		if result.Principal.CredentialKind == "oauth_refresh" {
			expiresAt = result.ExpiresAt
		}
		ctx := context.WithValue(r.Context(), requestKey{}, requestIdentity{token: result.Token, principal: result.Principal, apiKey: key, expiresAt: expiresAt})
		r.Body = io.NopCloser(bytes.NewReader(data))
		handler.ServeHTTP(noStoreResponseWriter{w}, r.WithContext(ctx))
	}), nil
}

func newServer(b *backend, identity requestIdentity, slots *subscriptionSlots) *mcp.Server {
	options := &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{},
			Resources: &mcp.ResourceCapabilities{},
		},
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) { c.CacheScope = "private"; c.TTLMs = 0 },
	}
	scopes := identity.principal.Scopes
	var server *mcp.Server
	var mu sync.Mutex
	type watchHandle struct{ cancel context.CancelFunc }
	watches := map[string]*watchHandle{}
	canWatchAssets := community.HasResourceScope(scopes, "notifications.read")
	domains := map[string]string{}
	if slices.Contains(scopes, "community.read") {
		domains[community.InboxURI] = "community"
	}
	if canWatchAssets {
		domains[community.AssetsInboxURI] = "assets"
	}
	if len(domains) > 0 {
		options.SubscribeHandler = func(ctx context.Context, req *mcp.SubscribeRequest) error {
			uri := req.Params.URI
			domain, exists := domains[uri]
			if !exists {
				return errors.New("unknown resource")
			}
			mu.Lock()
			defer mu.Unlock()
			slotKey := identity.principal.OwnerUserID + "/" + identity.principal.IntegrationID
			if watches[uri] != nil || !slots.acquire(slotKey) {
				return errors.New("subscription capacity reached")
			}
			watchCtx, cancel := context.WithCancel(ctx)
			if !identity.expiresAt.IsZero() {
				cancel()
				watchCtx, cancel = context.WithDeadline(ctx, identity.expiresAt)
			}
			handle := &watchHandle{cancel}
			watches[uri] = handle
			go func() {
				defer func() {
					mu.Lock()
					defer mu.Unlock()
					if watches[uri] == handle {
						delete(watches, uri)
					}
				}()
				defer slots.release(slotKey)
				defer cancel()
				err := community.WatchDomain(watchCtx, domain, "", 2*time.Second,
					func(ctx context.Context) (community.ExchangeResult, error) {
						return b.authenticate(ctx, identity.apiKey)
					},
					b.Client, identity.principal,
					func(community.InboxEvent) error {
						return server.ResourceUpdated(watchCtx, &mcp.ResourceUpdatedNotificationParams{URI: uri})
					})
				if err != nil && (watchCtx.Err() == nil || !identity.expiresAt.IsZero() && !time.Now().Before(identity.expiresAt)) {
					req.Session.Close()
				}
			}()
			return nil
		}
		options.UnsubscribeHandler = func(_ context.Context, req *mcp.UnsubscribeRequest) error {
			mu.Lock()
			defer mu.Unlock()
			if handle := watches[req.Params.URI]; handle != nil {
				handle.cancel()
				delete(watches, req.Params.URI)
			}
			return nil
		}
	}
	server = mcp.NewServer(&mcp.Implementation{Name: "starry-mcp", Version: Version}, options)

	for _, action := range protocolActions() {
		if action.definition.Visible(identity.principal) {
			addAction(server, b, identity, action)
		}
	}
	for uri := range domains {
		uri := uri
		name := "community_get_inbox"
		title := "Community inbox"
		if uri == community.AssetsInboxURI {
			name, title = "assets_get_inbox", "Resource inbox"
		}
		definition, _ := actions.Lookup(name)
		server.AddResource(&mcp.Resource{URI: uri, Name: title, MIMEType: "application/json", Description: definition.Description},
			func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				if req.Params.URI != uri {
					return nil, errors.New("unknown resource")
				}
				out, err := b.Call(ctx, identity.token, name, nil)
				if err != nil {
					return nil, err
				}
				data, _ := json.Marshal(out)
				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: "application/json", Text: string(data)}}}, nil
			})
	}
	return server
}

func toolError(err error) (*mcp.CallToolResult, map[string]any, error) {
	payload := community.ErrorPayload(err)
	api := payload["error"].(*community.APIError)
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: api.Code + ": " + api.Message}}}, payload, nil
}
