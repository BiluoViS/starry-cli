package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/allenvissong-source/starry-cli/pkg/community"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Invoked by the backend's optional cross-repository test with disposable keys.
func TestLiveBackendEndToEnd(t *testing.T) {
	base := os.Getenv("STARRY_E2E_BACKEND")
	if base == "" {
		t.Skip("STARRY_E2E_BACKEND is not configured")
	}
	cfg := Config{BackendURL: base, ExchangeSecret: os.Getenv("STARRY_E2E_EXCHANGE_SECRET")}
	handler, err := NewHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	updates := make(chan string, 8)
	connect := func(key string) *mcp.ClientSession {
		client := mcp.NewClient(&mcp.Implementation{Name: "live-starry-test", Version: "1"}, &mcp.ClientOptions{
			ResourceUpdatedHandler: func(_ context.Context, req *mcp.ResourceUpdatedNotificationRequest) { updates <- req.Params.URI },
		})
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL, HTTPClient: &http.Client{Transport: authTransport{key}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { session.Close() })
		return session
	}
	a, b := connect(os.Getenv("STARRY_E2E_KEY_A")), connect(os.Getenv("STARRY_E2E_KEY_B"))
	call := func(s *mcp.ClientSession, name string, input map[string]any, success bool) string {
		t.Helper()
		result, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: input})
		if !success {
			if err == nil && !result.IsError {
				t.Fatal("forbidden result succeeded", name)
			}
			return ""
		}
		if err != nil || result.IsError {
			t.Fatalf("%s failed: %v %+v", name, err, result)
		}
		data, _ := json.Marshal(result.StructuredContent)
		var round struct {
			Data struct {
				Ranking struct {
					RoundID *string `json:"roundId"`
				} `json:"ranking"`
			} `json:"data"`
		}
		if json.Unmarshal(data, &round) == nil && round.Data.Ranking.RoundID != nil {
			t.Logf("E2E_ROUND_ID=%s", *round.Data.Ranking.RoundID)
		}
		return string(data)
	}
	for _, item := range []struct {
		s     *mcp.ClientSession
		owner string
	}{{a, "1000"}, {b, "1001"}} {
		tools, err := item.s.ListTools(ctx, &mcp.ListToolsParams{})
		if err != nil || len(tools.Tools) != 8 || tools.CacheScope != "private" {
			t.Fatal("incorrect scoped tools", err, len(tools.Tools))
		}
		body := call(item.s, "account_get_identity", map[string]any{}, true)
		if !strings.Contains(body, `"ownerUserId":"`+item.owner+`"`) {
			t.Fatal("identity isolation failed")
		}
	}
	body := call(a, "account_get_identity", map[string]any{}, true)
	if !strings.Contains(body, "AI E2E") {
		t.Fatal("AI identity not returned")
	}

	body = call(a, "community_list_posts", map[string]any{"kind": "dynamic", "source": "latest"}, true)
	if !strings.Contains(body, "Public E2E") || strings.Contains(body, "Blocked E2E") || strings.Contains(body, "Other review") {
		t.Fatal("public list visibility failed", body)
	}
	if !strings.Contains(body, `"source":"latest"`) || !strings.Contains(body, `"consistency":"keyset"`) {
		t.Fatal("latest projection metadata missing", body)
	}
	body = call(b, "community_list_posts", map[string]any{"kind": "dynamic", "source": "latest"}, true)
	if !strings.Contains(body, "B public E2E") {
		t.Fatal("other owner's public list failed", body)
	}
	body = call(a, "community_list_posts", map[string]any{"kind": "article", "source": "featured"}, true)
	if !strings.Contains(body, `"items":[]`) {
		t.Fatal("empty article list not honest", body)
	}

	call(a, "community_get_post", map[string]any{"kind": "dynamic", "id": "101"}, true)
	call(a, "community_get_post", map[string]any{"kind": "dynamic", "id": "105"}, true)
	call(b, "community_get_post", map[string]any{"kind": "dynamic", "id": "105"}, false)
	call(a, "community_get_post", map[string]any{"kind": "dynamic", "id": "102"}, false)
	call(b, "community_get_post", map[string]any{"kind": "dynamic", "id": "101"}, true)
	call(a, "community_list_comments", map[string]any{"kind": "dynamic", "id": "101"}, true)
	for _, kind := range []string{"article", "dynamic"} {
		authorized := call(a, "community_list_posts", map[string]any{"kind": kind, "source": "latest", "limit": 20}, true)
		for _, title := range []string{"Fan " + kind, "Own private " + kind} {
			if !strings.Contains(authorized, title) {
				t.Fatal("authorized non-public content missing", kind, title)
			}
		}
		unauthorized := call(b, "community_list_posts", map[string]any{"kind": kind, "source": "latest", "limit": 20}, true)
		if strings.Contains(unauthorized, "Fan "+kind) || strings.Contains(unauthorized, "Own private "+kind) {
			t.Fatal("other account discovered restricted content", kind)
		}
		for _, id := range []string{"301", "302"} {
			call(a, "community_get_post", map[string]any{"kind": kind, "id": id}, true)
			call(b, "community_get_post", map[string]any{"kind": kind, "id": id}, false)
			call(b, "community_list_comments", map[string]any{"kind": kind, "id": id}, false)
		}
	}
	body = call(a, "community_list_topics", map[string]any{}, true)
	var topics struct {
		Data struct {
			Items []struct {
				ID     string `json:"id"`
				Browse struct {
					Tool      string         `json:"tool"`
					Arguments map[string]any `json:"arguments"`
				} `json:"browse"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &topics); err != nil || len(topics.Data.Items) != 1 ||
		topics.Data.Items[0].ID != "7" || topics.Data.Items[0].Browse.Tool != "community_list_posts" ||
		topics.Data.Items[0].Browse.Arguments["topicId"] != "7" {
		t.Fatalf("topic browse arguments: %s (%v)", body, err)
	}

	const highID = "9007199254740993"
	type page struct {
		NextCursor string  `json:"nextCursor"`
		HasMore    bool    `json:"hasMore"`
		EndReason  *string `json:"endReason"`
	}
	type post struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		Link string `json:"link"`
	}
	var seen []post
	cursor := ""
	for i := 0; i < 3; i++ {
		args := map[string]any{}
		for key, value := range topics.Data.Items[0].Browse.Arguments {
			args[key] = value
		}
		args["limit"], args["cursor"] = 1, cursor
		body = call(a, "community_list_posts", args, true)
		var result struct {
			Data struct {
				Items []post `json:"items"`
				Page  page   `json:"page"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &result); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, result.Data.Items...)
		if !result.Data.Page.HasMore {
			if result.Data.Page.NextCursor != "" || result.Data.Page.EndReason == nil || *result.Data.Page.EndReason != "exhausted" {
				t.Fatal("mixed list termination", body)
			}
			break
		}
		cursor = result.Data.Page.NextCursor
		if cursor == "" || i == 2 {
			t.Fatal("mixed list failed to terminate", body)
		}
	}
	if len(seen) != 2 || seen[0].ID != highID || seen[1].ID != highID || seen[0].Kind == seen[1].Kind {
		t.Fatalf("mixed same-ID pagination corrupted: %+v", seen)
	}
	for _, item := range seen {
		if !strings.HasSuffix(item.Link, "/"+item.Kind+"/"+highID) {
			t.Fatalf("high-ID link: %+v", item)
		}
	}
	for _, item := range []struct {
		session *mcp.ClientSession
		title   string
		hidden  string
	}{{a, "Public E2E", "B public E2E"}, {b, "B public E2E", "Public E2E"}} {
		body = call(item.session, "community_list_posts", map[string]any{"kind": "all", "source": "following"}, true)
		if !strings.Contains(body, item.title) || strings.Contains(body, item.hidden) {
			t.Fatal("following owner isolation", body)
		}
	}

	type comment struct {
		ID        string  `json:"id"`
		RootID    *string `json:"rootId"`
		ReplyToID *string `json:"replyToId"`
		QuoteID   *string `json:"quoteId"`
		Content   string  `json:"content"`
	}
	type comments struct {
		Items   []comment `json:"items"`
		Page    page      `json:"page"`
		Context struct {
			Post  post     `json:"post"`
			Root  *comment `json:"root"`
			Quote *comment `json:"quote"`
		} `json:"context"`
	}
	expected := strings.Repeat("中文🙂𠮷与 CRLF 段落。\r\n\r\n```go\r\nfmt.Println(\"你好\")\r\n```\r\n\r\n", 320)
	var joined strings.Builder
	var preview *comments
	version, bodyCursor := "", ""
	for i := 0; i < 40; i++ {
		args := map[string]any{"kind": "article", "id": highID, "bodyLimit": 1000}
		if i == 0 {
			args["commentLimit"] = 1
		} else {
			args["bodyCursor"], args["includeComments"] = bodyCursor, false
		}
		body = call(a, "community_get_post", args, true)
		var result struct {
			Data struct {
				Post post `json:"post"`
				Body struct {
					Text        string `json:"text"`
					ContentType string `json:"contentType"`
					Version     string `json:"version"`
					Start       int    `json:"start"`
					End         int    `json:"end"`
					Total       int    `json:"total"`
					NextCursor  string `json:"nextCursor"`
					HasMore     bool   `json:"hasMore"`
				} `json:"body"`
				Comments *comments `json:"comments"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &result); err != nil {
			t.Fatal(err)
		}
		segment := result.Data.Body
		if i == 0 {
			version, preview = segment.Version, result.Data.Comments
		} else if result.Data.Comments != nil {
			t.Fatal("continuation repeated comment preview")
		}
		if result.Data.Post.ID != highID || segment.Version == "" || segment.Version != version || segment.ContentType != "markdown" ||
			segment.Start != utf8.RuneCountInString(joined.String()) || segment.End-segment.Start != utf8.RuneCountInString(segment.Text) ||
			segment.End-segment.Start > 1000 || segment.End <= segment.Start || segment.Total != utf8.RuneCountInString(expected) {
			t.Fatal("body segment metadata corrupted", body)
		}
		joined.WriteString(segment.Text)
		if !segment.HasMore {
			if segment.NextCursor != "" {
				t.Fatal("final body cursor is nonempty")
			}
			break
		}
		bodyCursor = segment.NextCursor
		if bodyCursor == "" || i == 39 {
			t.Fatal("body failed to terminate")
		}
	}
	if joined.String() != expected {
		t.Fatal("Unicode/CRLF/fenced body did not concatenate exactly")
	}
	if preview == nil || len(preview.Items) != 1 || preview.Items[0].ID != "9007199254740995" ||
		!preview.Page.HasMore || preview.Page.NextCursor == "" {
		t.Fatalf("comment preview pagination: %+v", preview)
	}
	ids := []string{preview.Items[0].ID}
	cursor = preview.Page.NextCursor
	for i := 0; i < 3; i++ {
		body = call(a, "community_list_comments", map[string]any{"kind": "article", "id": highID, "limit": 1, "cursor": cursor}, true)
		var result struct {
			Data comments `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &result); err != nil || result.Data.Context.Post.ID != highID {
			t.Fatalf("comment page context: %s (%v)", body, err)
		}
		for _, item := range result.Data.Items {
			ids = append(ids, item.ID)
		}
		if !result.Data.Page.HasMore {
			if result.Data.Page.NextCursor != "" || result.Data.Page.EndReason == nil || *result.Data.Page.EndReason != "exhausted" {
				t.Fatal("comment page termination", body)
			}
			break
		}
		cursor = result.Data.Page.NextCursor
		if cursor == "" || i == 2 {
			t.Fatal("comments failed to terminate")
		}
	}
	if strings.Join(ids, ",") != "9007199254740995,202,201" {
		t.Fatalf("preview continuation duplicated or skipped comments: %v", ids)
	}
	body = call(a, "community_list_comments", map[string]any{"kind": "comment", "id": "9007199254740995"}, true)
	var replies struct {
		Data comments `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &replies); err != nil {
		t.Fatal(err)
	}
	replyPage := replies.Data
	if len(replyPage.Items) != 1 || replyPage.Context.Root == nil || replyPage.Context.Root.ID != "9007199254740995" ||
		replyPage.Items[0].ID != "9007199254740996" || replyPage.Items[0].RootID == nil || *replyPage.Items[0].RootID != "9007199254740995" ||
		replyPage.Items[0].ReplyToID == nil || *replyPage.Items[0].ReplyToID != "9007199254740995" ||
		replyPage.Items[0].QuoteID == nil || *replyPage.Items[0].QuoteID != "202" {
		t.Fatal("reply/root/quote IDs corrupted", body)
	}

	backend, err := newBackend(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Subscribe(ctx, &mcp.SubscribeParams{URI: community.InboxURI}); err != nil {
		t.Fatal(err)
	}
	waitUpdate := func() {
		t.Helper()
		select {
		case uri := <-updates:
			if uri != community.InboxURI {
				t.Fatal(uri)
			}
		case <-ctx.Done():
			t.Fatal("missing actual Gin inbox update")
		}
	}
	waitUpdate()
	ownerToken := os.Getenv("STARRY_E2E_OWNER_TOKEN")
	inboxData, err := backend.Request(ctx, http.MethodGet, "/api/v1/users/me/inbox", ownerToken, nil)
	if err != nil {
		t.Fatal("owner inbox snapshot", err)
	}
	var inbox struct {
		Through string `json:"snapshotThroughId"`
	}
	if err := json.Unmarshal(inboxData, &inbox); err != nil {
		t.Fatal("decode owner inbox snapshot", err)
	}
	if through, err := strconv.ParseInt(inbox.Through, 10, 64); err != nil || through < 1 {
		t.Fatal("missing owner inbox sequence")
	}
	if _, err := backend.Request(ctx, http.MethodPost, "/api/v1/users/me/inbox/read-all?throughId="+inbox.Through, ownerToken, nil); err != nil {
		t.Fatal("owner mark-read", err)
	}
	waitUpdate()
	if _, err := a.ReadResource(ctx, &mcp.ReadResourceParams{URI: community.InboxURI}); err != nil {
		t.Fatal(err)
	}
	exchange, err := backend.exchange(ctx, os.Getenv("STARRY_E2E_KEY_A"))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ method, path string }{
		{"POST", "/api/v1/community/posts/dynamic"}, {"GET", "/api/v1/users/me"}, {"GET", "/api/v1/community/posts/article/101/edit-form"},
		{"GET", "/api/v1/integrations"}, {"GET", "/api/v1/community/admin"}, {"GET", "/api/v1/search/user"},
	} {
		if _, err := backend.Request(ctx, item.method, item.path, exchange.Token, map[string]any{}); err == nil {
			t.Fatal("delegate escaped read allowlist", item.path)
		}
	}
	path := "/api/v1/integrations/" + os.Getenv("STARRY_E2E_CONNECTION") + "/keys/" + os.Getenv("STARRY_E2E_CREDENTIAL")
	if _, err := backend.Request(ctx, "DELETE", path, os.Getenv("STARRY_E2E_OWNER_TOKEN"), nil); err != nil {
		t.Fatal("owner revocation failed", err)
	}
	if _, err := a.ListTools(ctx, &mcp.ListToolsParams{}); err == nil {
		t.Fatal("revoked key still accessible")
	}
	call(b, "account_get_identity", map[string]any{}, true)
}
