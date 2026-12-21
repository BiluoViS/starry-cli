package workspacehost

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestDraftImportStopsBeforeWriteWithoutAuthorityOrTrustedAttachment(t *testing.T) {
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(`{"v":1}`)))
	for _, tc := range []struct {
		name, scopes string
		want         []string
	}{
		{"reader", `["read"]`, []string{"/api/workspace/v1/identity", "/api/workspace/v1/session"}},
		{"untrusted-attachment", `["read","write"]`, []string{"/api/workspace/v1/identity", "/api/workspace/v1/session", "/api/workspace/v1/attachments"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := make(chan string, 4)
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got <- r.URL.Path
				w.Header().Set(componentHeader, digest)
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/workspace/v1/identity":
					fmt.Fprint(w, `{"protocol":"starry-workspace","version":1,"workspace_id":"w","instance_id":"i","components":{"v":1}}`)
				case "/api/workspace/v1/session":
					fmt.Fprintf(w, `{"scopes":%s}`, tc.scopes)
				case "/api/workspace/v1/attachments":
					fmt.Fprintf(w, `{"id":"%s","size":2,"scope":"account","uploaded_to_official":false}`, fmt.Sprintf("%x", sha256.Sum256([]byte("{}"))))
				default:
					t.Error("untrusted input reached a draft commit")
				}
			}))
			c, err := New(Config{s.URL, "w", "i", digest})
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.ImportDraft(context.Background(), "fixture-grant", DraftIntent{Type: "character", Format: "json", OperationID: "fixture-key"}, strings.NewReader("{}"), 2)
			s.Close()
			close(got)
			if err == nil {
				t.Fatal("invalid draft import accepted")
			}
			var paths []string
			for path := range got {
				paths = append(paths, path)
			}
			if !reflect.DeepEqual(paths, tc.want) {
				t.Fatalf("unexpected request sequence: %v", paths)
			}
		})
	}
}
