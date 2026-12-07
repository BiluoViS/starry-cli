package workspacehost

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPersistentLocalRenewalPreservesScopeAndIdentity(t *testing.T) {
	components := map[string]any{"service": map[string]any{"version": 1}}
	raw, _ := json.Marshal(components)
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	pairs, renews := 0, 0
	scope := []string{"editionRead"}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(componentHeader, digest)
		w.Header().Set("Content-Type", "application/json")
		out := map[string]any{"protocol": "starry-workspace", "version": 1, "workspace_id": "W", "instance_id": "I", "components": components}
		switch r.URL.Path {
		case basePath + "identity":
			if r.Header.Get("Authorization") != "" {
				t.Error("credentials sent to identity")
			}
		case basePath + "local-clients/pair":
			pairs++
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in["ticket"] != "ticket" || in["scope"] != "editionRead" || in["workspace_id"] != "W" || in["instance_id"] != "I" {
				t.Error("incorrect pairing identity or scope")
			}
			out["client_id"], out["credential"], out["grant"], out["scopes"] = "client", "credential", "expired-later", []string{"editionRead"}
		case basePath + "local-clients/renew":
			renews++
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			if len(in) != 4 || in["client_id"] != "client" || in["credential"] != "credential" || in["workspace_id"] != "W" || in["instance_id"] != "I" || r.Header.Get("Authorization") != "" {
				t.Error("renewal used an expired grant or changed identity")
			}
			out["client_id"], out["grant"], out["scopes"] = "client", "new-grant", scope
		default:
			t.Error("unexpected endpoint")
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer s.Close()
	c, err := New(Config{Origin: s.URL, WorkspaceID: "W", InstanceID: "I", ComponentsDigest: digest})
	if err != nil {
		t.Fatal(err)
	}
	held, err := c.PairLocal(context.Background(), "ticket", true)
	if err != nil {
		t.Fatal(err)
	}
	current, err := c.RenewLocal(context.Background(), held)
	if err != nil || current.Grant != "new-grant" || current.Credential != held.Credential {
		t.Fatal("renewal failed", err)
	}
	scope = []string{"read", "administer"}
	if _, err := c.RenewLocal(context.Background(), held); err == nil {
		t.Fatal("scope escalation accepted")
	}
	if pairs != 1 || renews != 2 {
		t.Fatal(pairs, renews)
	}
}
