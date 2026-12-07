package workspacehost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/allenvissong-source/starry-cli/internal/editionbackup"
)

func TestRestoreChecksArchiveAndWriterAndKeepsImmutableOperation(t *testing.T) {
	hash := func(raw []byte) string { s := sha256.Sum256(raw); return hex.EncodeToString(s[:]) }
	payload := []byte(`{"resource_type":"worldbook","schema_version":1,"data":{"id":"book","name":"private original"}}`)
	manifest, _ := json.Marshal(map[string]any{
		"schema":     "starry.local-manifest.v1",
		"root":       map[string]string{"resource_id": "book", "revision": hash(payload)},
		"provenance": map[string]string{"kind": "device_draft"},
		"nodes": []any{map[string]any{
			"address":       map[string]string{"resource_id": "book", "revision": hash(payload)},
			"resource_type": "worldbook", "format": "durable", "dependencies": []any{}, "media": []any{},
			"payload": map[string]any{"sha256": hash(payload), "size": len(payload)},
		}},
	})
	id := hash(manifest)
	var archive bytes.Buffer
	if _, err := editionbackup.Write(context.Background(), &archive, id, func(_ context.Context, h string) ([]byte, error) {
		if h == "" {
			return manifest, nil
		}
		return payload, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"writer", "reader", "corrupt", "official-result", "original-id", "wrong-status"} {
		t.Run(mode, func(t *testing.T) {
			source := bytes.Clone(archive.Bytes())
			if mode == "corrupt" {
				source[len(source)-1] ^= 1
			}
			component := hash([]byte(`{"release":"v1"}`))
			requests, uploads := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.Header().Set(componentHeader, component)
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case basePath + "identity":
					json.NewEncoder(w).Encode(map[string]any{"protocol": "starry-workspace", "version": 1,
						"workspace_id": "w", "instance_id": "i", "components": map[string]string{"release": "v1"}})
				case basePath + "session":
					scopes := []string{"read", "write"}
					if mode == "reader" {
						scopes = []string{"editionRead"}
					}
					// Once captured, mutation of the source must not affect upload.
					source[0] ^= 1
					json.NewEncoder(w).Encode(map[string]any{"scopes": scopes})
				case basePath + "library/editions/" + id + "/restore":
					uploads++
					raw, err := io.ReadAll(r.Body)
					if err != nil || !bytes.Equal(raw, archive.Bytes()) || r.Header.Get("X-Starry-Operation-ID") != "restore-one" ||
						r.Header.Get("Content-Type") != "application/zip" || r.Header.Get("Authorization") != "Bearer writer-fixture" {
						t.Error("restore upload changed content, operation or authorization")
					}
					result := map[string]string{"edition_id": hash([]byte("restored personal content")), "origin": "local", "status": "ready"}
					if mode == "official-result" {
						result["origin"] = "official_delivery"
					}
					if mode == "original-id" {
						result["edition_id"] = id
					}
					if mode == "wrong-status" {
						result["status"] = "pending"
					}
					json.NewEncoder(w).Encode(result)
				default:
					t.Error("unexpected restore path")
				}
			}))
			defer server.Close()
			client, err := New(Config{Origin: server.URL, WorkspaceID: "w", InstanceID: "i", ComponentsDigest: component})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Restore(context.Background(), "writer-fixture", id, "restore-one", bytes.NewReader(source), int64(len(source)))
			if (err == nil) != (mode == "writer") {
				t.Fatalf("restore mode=%s err=%v", mode, err)
			}
			if mode == "corrupt" && requests != 0 {
				t.Fatal("invalid archive contacted Host")
			}
			if (mode == "reader" || mode == "corrupt") && uploads != 0 {
				t.Fatal("restore uploaded without verified bytes and writer")
			}
		})
	}
}
