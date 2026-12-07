package workspacehost

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

func TestRemovalCarriesReviewAndPreservesReferenceRefusals(t *testing.T) {
	components := map[string]string{"release": "candidate"}
	raw, _ := json.Marshal(components)
	signature := fmt.Sprintf("%x", sha256.Sum256(raw))
	edition, revision := strings.Repeat("a", 64), strings.Repeat("b", 64)
	intent := RemovalIntent{OperationID: "remove-A", ExpectedRevision: revision}
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(componentHeader, signature)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == basePath+"identity" {
			if r.Header.Get("Authorization") != "" {
				t.Error("identity leaked credentials")
			}
			json.NewEncoder(w).Encode(map[string]any{"protocol": "starry-workspace", "version": 1, "workspace_id": "W", "instance_id": "I", "components": components})
			return
		}
		calls++
		if r.Header.Get("Authorization") != "Bearer writer" {
			t.Error("missing explicit manager authorization")
		}
		switch r.URL.Path {
		case basePath + "library/editions/" + edition + "/removal-preview":
			json.NewEncoder(w).Encode(RemovalPreview{
				EditionID: edition, Revision: revision, Installed: true,
				References:        []EditionReference{{Kind: "external", ReferenceKey: "session"}},
				PendingOperations: []string{}, External: "unconfirmed",
			})
		case basePath + "library/editions/" + edition + "/remove":
			var got RemovalIntent
			if json.NewDecoder(r.Body).Decode(&got) != nil || got != intent {
				t.Error("removal changed the reviewed intent")
			}
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]string{"error": "edition_referenced"})
		default:
			t.Error("unexpected request", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := New(Config{Origin: server.URL, WorkspaceID: "W", InstanceID: "I", ComponentsDigest: signature})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := client.RemovalPreview(context.Background(), "writer", edition)
	if err != nil || preview.External != "unconfirmed" || len(preview.References) != 1 {
		t.Fatal(preview, err)
	}
	_, err = client.RemoveEdition(context.Background(), "writer", edition, intent)
	failure, ok := err.(*transport.APIError)
	if !ok || failure.Code != "edition_referenced" {
		t.Fatal("lost stable refusal", err)
	}
	intent.ExpectedRevision = "unreviewed"
	if _, err := client.RemoveEdition(context.Background(), "writer", edition, intent); err == nil || calls != 2 {
		t.Fatal("invalid preview reached Host")
	}
}
