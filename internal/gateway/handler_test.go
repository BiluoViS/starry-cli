package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type authTransport struct{ key string }

func (t authTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	copy := r.Clone(r.Context())
	copy.Header.Set("Authorization", "Bearer "+t.key)
	return http.DefaultTransport.RoundTrip(copy)
}

type noStoreCheckingTransport struct {
	key string
	t   *testing.T
}

func (transport noStoreCheckingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := (authTransport{transport.key}).RoundTrip(r)
	if err == nil {
		noStore := false
		for _, directive := range strings.Split(response.Header.Get("Cache-Control"), ",") {
			noStore = noStore || strings.TrimSpace(directive) == "no-store"
		}
		if !noStore {
			transport.t.Errorf("%s %s returned %d without no-store: %q", r.Method, r.URL.Path, response.StatusCode, response.Header.Get("Cache-Control"))
		}
	}
	return response, err
}

func TestOfficialSDKClientReadSchemasIsolationAndErrors(t *testing.T) {
	var mu sync.Mutex
	revoked := false
	keyA, keyB := "stai_"+strings.Repeat("a", 80), "stai_"+strings.Repeat("b", 80)
	backendServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/internal/v1/integration-token/exchange" {
			if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("s", 32) {
				t.Error("wrong service credential")
			}
			var input struct {
				APIKey string `json:"apiKey"`
			}
			json.NewDecoder(r.Body).Decode(&input)
			mu.Lock()
			denied := revoked && input.APIKey == keyA
			mu.Unlock()
			if denied {
				w.WriteHeader(401)
				w.Write([]byte(`{"success":false,"error":{"code":"integration.unauthorized"}}`))
				return
			}
			owner, scopes := "1000", []string{"community.read", "identity.read"}
			if input.APIKey == keyB {
				owner, scopes = "1001", []string{"identity.read"}
			}
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{"token": owner, "principal": map[string]any{"ownerUserId": owner, "scopes": scopes}}})
			return
		}
		owner := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.URL.Path == "/api/v1/community/posts" && r.URL.Query().Get("cursor") == "finished-candidate" {
			if r.URL.Query().Get("source") != "recommended" || r.URL.Query().Has("requestId") {
				t.Errorf("unexpected candidate continuation: %s", r.URL)
			}
			w.Write([]byte(`{"success":true,"data":{"items":[],"page":{"hasMore":false,"nextCursor":"","endReason":"candidate_exhausted"},"ranking":{"consistency":"candidate_version"}}}`))
			return
		}
		if r.URL.Path == "/api/v1/community/search" {
			query := r.URL.Query()
			if query.Has("exposure") {
				t.Error("delegated search requested exposure")
			}
			switch query.Get("keyword") {
			case "old-wire":
				w.Write([]byte(`{"success":true,"data":{"results":[{"id":"4"}],"cursor":"old","hasMore":true}}`))
				return
			case "薄荷":
				if query.Get("languages") != "ja,en" || query.Get("sort") != "relevance" {
					t.Errorf("multilingual filters changed: %s", r.URL)
				}
				switch query.Get("cursor") {
				case "retired-v1":
					w.WriteHeader(409)
					w.Write([]byte(`{"success":false,"error":{"code":"cursor_mismatch","retryable":false}}`))
					return
				case "previous":
				default:
					t.Errorf("unexpected continuation: %q", query.Get("cursor"))
				}
				w.Write([]byte(`{"success":true,"data":{"items":[{"translations":[{"type":"article","id":"4","language":"en"}]}],"page":{"hasMore":false,"nextCursor":"","endReason":"round_limit"},"ranking":{"windowSize":500,"truncated":true}}}`))
				return
			case "boom":
				w.WriteHeader(400)
				w.Write([]byte(`{"success":false,"error":{"code":"invalid_argument","message":"keyword rejected","retryable":false,"retryAfterSeconds":null}}`))
				return
			case "unavailable":
				w.WriteHeader(503)
				w.Write([]byte(`{"success":false,"error":{"code":"upstream_unavailable","message":"index unavailable","retryable":true,"retryAfterSeconds":5}}`))
				return
			case "implicit-retry":
				w.WriteHeader(503)
				w.Write([]byte(`{"success":false,"error":{"code":"upstream_unavailable","message":"temporarily unavailable"}}`))
				return
			case "no-retry":
				w.WriteHeader(503)
				w.Write([]byte(`{"success":false,"error":{"code":"upstream_unavailable","retryable":false}}`))
				return
			case "rate-limit":
				w.WriteHeader(429)
				w.Write([]byte(`{"success":false,"error":{"code":"rate_limited","retryAfterSeconds":7}}`))
				return
			}
		}
		data := map[string]any{"owner": owner, "path": r.URL.Path, "rawQuery": r.URL.RawQuery}
		if r.URL.Path == "/api/v1/community/posts" || r.URL.Path == "/api/v1/community/search" {
			data["items"] = []any{}
			data["page"] = map[string]any{"hasMore": false, "nextCursor": "", "endReason": "empty"}
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/community/posts/") {
			// Content IDs are decimal strings on the wire; a float round-trip
			// would corrupt the high-precision ID.
			data["id"] = "9007199254740993"
			data["link"] = "https://starry.example/cluster/dynamic/9007199254740993"
		}
		json.NewEncoder(w).Encode(map[string]any{"success": true, "data": data})
	}))
	defer backendServer.Close()
	handler, err := NewHandler(Config{BackendURL: backendServer.URL, ExchangeSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	connect := func(key string) *mcp.ClientSession {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "integration-test", Version: "1"}, nil)
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: noStoreCheckingTransport{key, t}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { session.Close() })
		return session
	}
	a, b := connect(keyA), connect(keyB)
	for _, item := range []struct {
		s    *mcp.ClientSession
		want int
	}{{a, 8}, {b, 1}} {
		tools, err := item.s.ListTools(ctx, &mcp.ListToolsParams{})
		if err != nil {
			t.Fatal(err)
		}
		if len(tools.Tools) != item.want || tools.CacheScope != "private" || tools.TTLMs != 0 {
			t.Fatalf("%+v", tools)
		}
		for _, tool := range tools.Tools {
			if tool.InputSchema == nil || !tool.Annotations.ReadOnlyHint {
				t.Fatal("invalid schema", tool.Name)
			}
		}
	}
	for _, item := range []struct {
		s     *mcp.ClientSession
		owner string
	}{{a, "1000"}, {b, "1001"}} {
		result, err := item.s.CallTool(ctx, &mcp.CallToolParams{Name: "account_get_identity", Arguments: map[string]any{}})
		if err != nil || result.IsError {
			t.Fatalf("%+v %v", result, err)
		}
		data, _ := json.Marshal(result.StructuredContent)
		if !strings.Contains(string(data), item.owner) {
			t.Fatalf("cross-user data: %s", data)
		}
	}

	call := func(name string, input map[string]any) (map[string]any, bool) {
		t.Helper()
		result, err := a.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: input})
		if err != nil {
			return nil, false
		}
		encoded, _ := json.Marshal(result.StructuredContent)
		var payload map[string]any
		if json.Unmarshal(encoded, &payload) != nil {
			t.Fatalf("invalid structured content: %s", encoded)
		}
		return payload, result.IsError
	}
	assertQuery := func(payload map[string]any, want url.Values) {
		t.Helper()
		data, _ := payload["data"].(map[string]any)
		got, _ := url.ParseQuery(data["rawQuery"].(string))
		if !reflectValues(got, want) {
			t.Fatalf("query mismatch: got %v want %v", got, want)
		}
	}

	payload, isErr := call("community_list_posts", map[string]any{
		"kind": "dynamic", "source": "latest", "nodeId": "9007199254740993", "topicId": "7", "limit": 3, "cursor": "a+b/=",
	})
	if isErr {
		t.Fatalf("list_posts failed: %v", payload)
	}
	assertQuery(payload, url.Values{"kind": {"dynamic"}, "source": {"latest"}, "nodeId": {"9007199254740993"}, "topicId": {"7"}, "limit": {"3"}, "cursor": {"a+b/="}})
	payload, isErr = call("community_list_posts", map[string]any{
		"kind": "all", "source": "latest", "tagId": "8", "authorId": "me", "sort": "hot", "cursor": "mixed",
	})
	if isErr {
		t.Fatalf("mixed filters failed: %v", payload)
	}
	assertQuery(payload, url.Values{"kind": {"all"}, "source": {"latest"}, "tagId": {"8"}, "authorId": {"me"}, "sort": {"hot"}, "cursor": {"mixed"}})
	data, _ := payload["data"].(map[string]any)
	if data["path"] != "/api/v1/community/posts" {
		t.Fatalf("list path: %v", data["path"])
	}

	payload, isErr = call("community_list_posts", map[string]any{"source": "recommended", "cursor": "finished-candidate"})
	data, _ = payload["data"].(map[string]any)
	last, _ := data["page"].(map[string]any)
	if isErr || last["endReason"] != "candidate_exhausted" || last["hasMore"] != false || last["nextCursor"] != "" {
		t.Fatalf("candidate terminal page changed: %v", payload)
	}

	payload, isErr = call("community_search_posts", map[string]any{"keyword": "  天气  ", "limit": 5, "cursor": "xyz"})
	if isErr {
		t.Fatalf("search failed: %v", payload)
	}
	assertQuery(payload, url.Values{"keyword": {"天气"}, "kind": {"all"}, "limit": {"5"}, "cursor": {"xyz"}})
	payload, isErr = call("community_search_posts", map[string]any{"keyword": "天气", "nodeId": "7", "timeRange": 2, "sort": "new", "languages": []string{"zh", "ja"}})
	if isErr {
		t.Fatalf("search filters failed: %v", payload)
	}
	assertQuery(payload, url.Values{"keyword": {"天气"}, "kind": {"all"}, "nodeId": {"7"}, "timeRange": {"2"}, "sort": {"new"}, "languages": {"zh,ja"}})
	payload, isErr = call("community_search_posts", map[string]any{"keyword": "薄荷", "sort": "relevance", "languages": []string{"ja", "en"}, "cursor": "previous"})
	data, _ = payload["data"].(map[string]any)
	page, _ := data["page"].(map[string]any)
	ranking, _ := data["ranking"].(map[string]any)
	if isErr || page["endReason"] != "round_limit" || ranking["windowSize"] != float64(500) || len(data["items"].([]any)) != 1 {
		t.Fatalf("multilingual page changed: %v", payload)
	}
	payload, isErr = call("community_search_posts", map[string]any{"keyword": "薄荷", "sort": "relevance", "languages": []string{"ja", "en"}, "cursor": "retired-v1"})
	cursorError, _ := payload["error"].(map[string]any)
	if !isErr || cursorError["code"] != "cursor_mismatch" {
		t.Fatalf("retired cursor did not fail explicitly: %v", payload)
	}
	payload, isErr = call("community_search_posts", map[string]any{"keyword": "old-wire"})
	oldWireError, _ := payload["error"].(map[string]any)
	if !isErr || oldWireError["code"] != "invalid_page" {
		t.Fatalf("retired response did not fail explicitly: %v", payload)
	}

	payload, isErr = call("community_list_topics", map[string]any{"limit": 50})
	if isErr {
		t.Fatalf("topics failed: %v", payload)
	}
	assertQuery(payload, url.Values{"limit": {"50"}})

	payload, isErr = call("community_get_post", map[string]any{
		"kind": "dynamic", "id": "9007199254740993", "bodyLimit": 12000, "bodyCursor": "body-cursor",
	})
	if isErr {
		t.Fatalf("get_post continuation failed: %v", payload)
	}
	assertQuery(payload, url.Values{"bodyLimit": {"12000"}, "bodyCursor": {"body-cursor"}, "includeComments": {"false"}})
	data, _ = payload["data"].(map[string]any)
	if data["id"] != "9007199254740993" || !strings.Contains(data["link"].(string), "9007199254740993") {
		t.Fatalf("high-precision ID changed: %v", data)
	}

	payload, isErr = call("community_get_post", map[string]any{"kind": "article", "id": "12", "includeComments": true, "commentLimit": 10})
	if isErr {
		t.Fatalf("get_post preview failed: %v", payload)
	}
	assertQuery(payload, url.Values{"includeComments": {"true"}, "commentLimit": {"10"}})

	payload, isErr = call("community_list_comments", map[string]any{"kind": "comment", "id": "77", "limit": 20, "cursor": "c1"})
	if isErr {
		t.Fatalf("comments failed: %v", payload)
	}
	assertQuery(payload, url.Values{"kind": {"comment"}, "id": {"77"}, "limit": {"20"}, "cursor": {"c1"}})
	payload, isErr = call("community_list_comments", map[string]any{"kind": "article", "id": "77", "sort": "hot"})
	if isErr {
		t.Fatalf("hot comments failed: %v", payload)
	}
	assertQuery(payload, url.Values{"kind": {"article"}, "id": {"77"}, "sort": {"hot"}})

	payload, isErr = call("community_get_my_stats", map[string]any{"subject": "ai", "aiIdentityId": "ai-1"})
	if isErr {
		t.Fatalf("my_stats failed: %v", payload)
	}
	assertQuery(payload, url.Values{"subject": {"ai"}, "aiIdentityId": {"ai-1"}})
	data, _ = payload["data"].(map[string]any)
	if data["path"] != "/api/v1/community/me/stats" {
		t.Fatalf("stats path: %v", data["path"])
	}

	payload, isErr = call("community_get_my_stats", map[string]any{})
	if isErr {
		t.Fatalf("owner stats failed: %v", payload)
	}
	assertQuery(payload, url.Values{"subject": {"owner"}})

	payload, isErr = call("community_list_notifications", map[string]any{
		"status": "unread", "type": "topic_comment", "limit": 5, "cursor": "n1",
	})
	if isErr {
		t.Fatalf("notifications failed: %v", payload)
	}
	assertQuery(payload, url.Values{"status": {"unread"}, "type": {"topic_comment"}, "limit": {"5"}, "cursor": {"n1"}})
	data, _ = payload["data"].(map[string]any)
	if data["path"] != "/api/v1/community/notifications" {
		t.Fatalf("notifications path: %v", data["path"])
	}

	for _, invalid := range []struct {
		name  string
		input map[string]any
	}{
		{"community_list_posts", map[string]any{"kind": "following"}},
		{"community_list_posts", map[string]any{"source": "hot"}},
		{"community_list_posts", map[string]any{"limit": 21}},
		{"community_list_posts", map[string]any{"limit": 0}},
		{"community_list_posts", map[string]any{"nodeId": "../users/me"}},
		{"community_list_posts", map[string]any{"cursor": "a\nb"}},
		{"community_search_posts", map[string]any{"keyword": "   "}},
		{"community_search_posts", map[string]any{"keyword": "天气", "limit": 0}},
		{"community_search_posts", map[string]any{"keyword": "天气", "languages": []string{"ja", "ja"}}},
		{"community_search_posts", map[string]any{"keyword": strings.Repeat("中", 129)}},
		{"community_list_topics", map[string]any{"limit": 51}},
		{"community_list_topics", map[string]any{"limit": 0}},
		{"community_get_post", map[string]any{"kind": "", "id": "1"}},
		{"community_get_post", map[string]any{"kind": "  ", "id": "1"}},
		{"community_get_post", map[string]any{"kind": "dynamic", "id": "../users/me"}},
		{"community_get_post", map[string]any{"kind": "dynamic", "id": "1", "bodyLimit": 999}},
		{"community_get_post", map[string]any{"kind": "dynamic", "id": "1", "bodyLimit": 0}},
		{"community_get_post", map[string]any{"kind": "dynamic", "id": "1", "bodyCursor": "c", "includeComments": true}},
		{"community_get_post", map[string]any{"kind": "dynamic", "id": "1", "includeComments": false, "commentLimit": 5}},
		{"community_get_post", map[string]any{"kind": "dynamic", "id": "1", "commentLimit": 11}},
		{"community_get_post", map[string]any{"kind": "dynamic", "id": "1", "commentLimit": 0}},
		{"community_list_comments", map[string]any{"kind": "user", "id": "1"}},
		{"community_list_comments", map[string]any{"kind": "dynamic", "id": "1", "limit": 0}},
		{"community_get_my_stats", map[string]any{"subject": "ai"}},
		{"community_get_my_stats", map[string]any{"subject": "owner", "aiIdentityId": "ai-1"}},
		{"community_get_my_stats", map[string]any{"subject": "bad"}},
		{"community_list_notifications", map[string]any{"status": "bad"}},
		{"community_list_notifications", map[string]any{"type": "asset_suggestion"}},
		{"community_list_notifications", map[string]any{"limit": 0}},
	} {
		payload, isErr = call(invalid.name, invalid.input)
		if !isErr {
			t.Fatalf("%s accepted invalid input %v", invalid.name, invalid.input)
		}
		detail, _ := payload["error"].(map[string]any)
		if detail["code"] != "invalid_argument" || detail["retryable"] != false {
			t.Fatalf("%s structured error: %v", invalid.name, payload)
		}
	}

	payload, isErr = call("community_search_posts", map[string]any{"keyword": "boom"})
	if !isErr {
		t.Fatalf("backend error not surfaced: %v", payload)
	}
	detail, _ := payload["error"].(map[string]any)
	if detail["code"] != "invalid_argument" || detail["message"] != "keyword rejected" || detail["retryable"] != false {
		t.Fatalf("backend error mapping: %v", payload)
	}

	payload, isErr = call("community_search_posts", map[string]any{"keyword": "unavailable"})
	if !isErr {
		t.Fatalf("backend outage not surfaced: %v", payload)
	}
	detail, _ = payload["error"].(map[string]any)
	if detail["code"] != "upstream_unavailable" || detail["retryable"] != true || detail["retryAfterSeconds"] != float64(5) {
		t.Fatalf("retryable error mapping: %v", payload)
	}
	for _, item := range []struct {
		keyword string
		retry   bool
		delay   any
	}{
		{"implicit-retry", true, nil},
		{"no-retry", false, nil},
		{"rate-limit", true, float64(7)},
	} {
		payload, isErr := call("community_search_posts", map[string]any{"keyword": item.keyword})
		detail, _ := payload["error"].(map[string]any)
		if !isErr || detail["retryable"] != item.retry || detail["retryAfterSeconds"] != item.delay {
			t.Fatalf("%s retry semantics: %v", item.keyword, payload)
		}
	}

	// A credential that lacks community.read must not discover or invoke the
	// read tools, even by constructing the name manually.
	if result, err := b.CallTool(ctx, &mcp.CallToolParams{Name: "community_search_posts", Arguments: map[string]any{"keyword": "天气"}}); err == nil && !result.IsError {
		t.Fatal("hidden tool accessible")
	}

	mu.Lock()
	revoked = true
	mu.Unlock()
	if _, err := a.ListTools(ctx, &mcp.ListToolsParams{}); err == nil {
		t.Fatal("revocation not enforced")
	}
	if _, err := b.ListTools(ctx, &mcp.ListToolsParams{}); err != nil {
		t.Fatal("other owner revoked", err)
	}
}

func reflectValues(got, want url.Values) bool {
	if len(got) != len(want) {
		return false
	}
	for key, values := range want {
		other, ok := got[key]
		if !ok || len(other) != len(values) {
			return false
		}
		for i := range values {
			if other[i] != values[i] {
				return false
			}
		}
	}
	return true
}

func TestHTTPOriginCredentialAndConfiguration(t *testing.T) {
	for _, base := range []string{"http://remote.example", "https://user:password@example.com", "https://example.com/api", "https://example.com?url=other"} {
		if _, err := NewHandler(Config{BackendURL: base, ExchangeSecret: strings.Repeat("s", 32)}); err == nil {
			t.Fatal("unsafe URL accepted", base)
		}
	}
	handler, err := NewHandler(Config{BackendURL: "http://127.0.0.1:1", ExchangeSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		method, origin, auth string
		status               int
	}{{"POST", "", "", 401}, {"POST", "https://evil.example", "", 403}, {"GET", "", "", 405}} {
		req := httptest.NewRequest(item.method, "/mcp", nil)
		req.Header.Set("Origin", item.origin)
		req.Header.Set("Authorization", item.auth)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != item.status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Code)
		}
	}
}
