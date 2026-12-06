package workspacehost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestLocalEditionOperationsPinIntentAndValidateResults(t *testing.T) {
	components := map[string]any{"release": "v1"}
	encoded, _ := json.Marshal(components)
	sum := sha256.Sum256(encoded)
	componentDigest := hex.EncodeToString(sum[:])
	edition := hex.EncodeToString(sum[:])
	revision := edition
	invalidOrigin := false
	var seen FreezeIntent
	var lock sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(componentHeader, componentDigest)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == basePath+"identity" {
			json.NewEncoder(w).Encode(map[string]any{
				"protocol": "starry-workspace", "version": 1,
				"workspace_id": "workspace", "instance_id": "instance", "components": components,
			})
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-writer" {
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(map[string]string{"error": "forbidden"})
			return
		}
		switch r.URL.Path {
		case basePath + "library/editions/freeze":
			lock.Lock()
			defer lock.Unlock()
			if err := json.NewDecoder(r.Body).Decode(&seen); err != nil {
				t.Error(err)
				return
			}
			origin := "local"
			if invalidOrigin {
				origin = "official_delivery"
			}
			json.NewEncoder(w).Encode(map[string]string{
				"edition_id": edition, "status": "ready", "origin": origin,
			})
		case basePath + "library/editions/copy-to-draft":
			json.NewEncoder(w).Encode(map[string]any{
				"id": "independent", "id_mapping": map[string]string{"old": "independent"},
				"source_edition_id": edition, "scope": "device_only", "uploaded_to_official": false,
			})
		case basePath + "library/editions/operations/freeze-one":
			json.NewEncoder(w).Encode(map[string]string{
				"state": "committed", "edition_id": edition, "request_hash": revision,
			})
		case basePath + "library/editions/operations/pending":
			json.NewEncoder(w).Encode(map[string]any{
				"state": "pending", "edition_id": edition, "request_hash": revision,
				"stage": "transferring", "completed_bytes": 4, "total_bytes": 8,
			})
		case basePath + "library/editions/operations/upload":
			json.NewEncoder(w).Encode(map[string]any{
				"state": "receiving", "stage": "receiving", "completed_bytes": 32, "total_bytes": 8192,
			})
		case basePath + "library/editions/operations/freeze-one/cancel":
			if r.Method != http.MethodPost || r.ContentLength > 0 {
				t.Error("cancellation did not preserve the explicit operation route")
			}
			json.NewEncoder(w).Encode(map[string]any{"state": "committed", "edition_id": edition, "result": map[string]string{"edition_id": edition}})
		case basePath + "library/source-graph":
			json.NewEncoder(w).Encode(map[string]any{
				"revision": revision, "scope": "device_only", "resources": []any{},
			})
		default:
			t.Errorf("unexpected local route: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client, err := New(Config{
		Origin: server.URL, WorkspaceID: "workspace", InstanceID: "instance", ComponentsDigest: componentDigest,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	input := FreezeIntent{OperationID: "freeze-one", ID: "draft", Revision: revision}
	result, err := client.Freeze(ctx, "test-writer", input)
	lock.Lock()
	observed := seen
	lock.Unlock()
	if err != nil || result.ID != edition || observed != input {
		t.Fatalf("freeze did not preserve intent: result=%+v seen=%+v err=%v", result, observed, err)
	}
	if _, err := client.CopyToDraft(ctx, "test-writer", edition, "copy-one"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.FixedOperation(ctx, "test-writer", "freeze-one"); err != nil {
		t.Fatal(err)
	}
	if progress, err := client.FixedOperation(ctx, "test-writer", "pending"); err != nil ||
		progress.State != "pending" || progress.Stage != "transferring" || progress.Completed != 4 || progress.Total != 8 {
		t.Fatalf("pending progress was lost: %+v %v", progress, err)
	}
	if progress, err := client.FixedOperation(ctx, "test-writer", "upload"); err != nil ||
		progress.State != "receiving" || progress.Completed != 32 || progress.Total != 8192 {
		t.Fatalf("upload progress was lost: %+v %v", progress, err)
	}
	if cancelled, err := client.CancelFixedOperation(ctx, "test-writer", "freeze-one"); err != nil ||
		cancelled.State != "committed" || len(cancelled.Result) == 0 {
		t.Fatalf("committed cancellation lost the receipt: %+v %v", cancelled, err)
	}
	if _, err := client.CancelFixedOperation(ctx, "test-reader", "freeze-one"); err == nil {
		t.Fatal("reader cancelled a writer operation")
	}
	if _, err := client.SourceGraph(ctx, "test-writer", "draft"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Freeze(ctx, "test-reader", input); err == nil {
		t.Fatal("reader authorization unexpectedly mutated a local edition")
	}
	lock.Lock()
	invalidOrigin = true
	lock.Unlock()
	if _, err := client.Freeze(ctx, "test-writer", input); err == nil {
		t.Fatal("an official origin was accepted for local freezing")
	}
}
