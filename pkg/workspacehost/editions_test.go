package workspacehost

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestInstallSubmitsExactHeldIntentAndDoesNotReportPendingAsReady(t *testing.T) {
	components := map[string]string{"release": "candidate"}
	raw, _ := json.Marshal(components)
	signature := fmt.Sprintf("%x", sha256.Sum256(raw))
	intent := InstallIntent{OperationID: "same-operation", RequestKey: "old-commit", ResourceType: "character", EditionID: strings.Repeat("a", 64), AccountID: "123", ContextID: "bound-context"}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(componentHeader, signature)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == basePath+"identity" {
			if r.Header.Get("Authorization") != "" {
				t.Error("grant leaked in identity request")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"protocol": "starry-workspace", "version": 1, "workspace_id": "W", "instance_id": "I", "components": components})
			return
		}
		attempt := calls.Add(1)
		var sent InstallIntent
		if r.URL.Path != basePath+"library/editions/install" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer granted" || json.NewDecoder(r.Body).Decode(&sent) != nil || sent != intent {
			t.Error("unexpected install request")
			w.WriteHeader(400)
			return
		}
		state := "pending"
		if attempt > 1 {
			state = "ready"
		}
		_ = json.NewEncoder(w).Encode(Edition{ID: intent.EditionID, Status: state})
	}))
	defer srv.Close()
	client, err := New(Config{Origin: srv.URL, WorkspaceID: "W", InstanceID: "I", ComponentsDigest: signature})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err = client.Install(ctx, "granted", intent); err == nil {
		t.Fatal("pending claimed as ready")
	}
	if out, err := client.Install(ctx, "granted", intent); err != nil || out.ID != intent.EditionID || out.Status != "ready" {
		t.Fatal(out, err)
	}
	invalid := intent
	invalid.RequestKey = "other/path"
	if _, err = client.Install(ctx, "granted", invalid); err == nil || calls.Load() != 2 {
		t.Fatal("invalid intent reached Host")
	}
}

func TestDeviceOnlyPairingAndDigestBoundReads(t *testing.T) {
	ctx := context.Background()
	components := map[string]string{"release": "candidate"}
	raw, _ := json.Marshal(components)
	signature := fmt.Sprintf("%x", sha256.Sum256(raw))
	body := []byte(`{"schema":"fixed"}`)
	id := fmt.Sprintf("%x", sha256.Sum256(body))
	pairs, reads, leaks := 0, 0, 0
	identity := map[string]any{"protocol": "starry-workspace", "version": 1, "workspace_id": "device-A", "instance_id": "instance-A", "components": components}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(componentHeader, signature)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case basePath + "identity":
			if r.Header.Get("Authorization") != "" {
				leaks++
			}
			json.NewEncoder(w).Encode(identity)
		case basePath + "pair":
			pairs++
			var value map[string]string
			json.NewDecoder(r.Body).Decode(&value)
			if value["ticket"] != "local-ticket" || value["workspace_id"] != "device-A" {
				w.WriteHeader(403)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"protocol": "starry-workspace", "version": 1, "workspace_id": "device-A", "instance_id": "instance-A", "components": components, "grant": "local-grant"})
		case basePath + "library/editions":
			reads++
			if r.Header.Get("Authorization") != "Bearer local-grant" {
				w.WriteHeader(403)
				return
			}
			json.NewEncoder(w).Encode(Page{Items: []EditionIndex{{ID: id, Committed: true, LastCheck: "ready"}}})
		case basePath + "library/editions/" + id + "/manifest":
			if r.Header.Get("Authorization") != "Bearer local-grant" {
				w.WriteHeader(403)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(body)
		case basePath + "library/editions/" + id + "/blobs/" + strings.Repeat("1", 64):
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(body)
		case basePath + "library/editions/" + id + "/blobs/" + strings.Repeat("2", 64):
			http.Redirect(w, r, basePath+"identity", http.StatusTemporaryRedirect)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	cfg := Config{Origin: srv.URL, WorkspaceID: "device-A", InstanceID: "instance-A", ComponentsDigest: signature}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := c.Pair(ctx, "local-ticket")
	if err != nil || grant != "local-grant" {
		t.Fatal("pair did not return local grant", err)
	}
	page, err := c.List(ctx, grant, "", 25)
	if err != nil || len(page.Items) != 1 {
		t.Fatal(page, err)
	}
	got, err := c.Read(ctx, grant, id, "")
	if err != nil || string(got) != string(body) {
		t.Fatal(string(got), err)
	}
	if _, err := c.Read(ctx, grant, id, strings.Repeat("1", 64)); err == nil {
		t.Fatal("accepted corrupt response")
	}
	if _, err := c.Read(ctx, grant, id, strings.Repeat("2", 64)); err == nil {
		t.Fatal("accepted redirect")
	}
	cfg.InstanceID = "another-instance"
	bad, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.Pair(ctx, "not-sent"); err == nil {
		t.Fatal("accepted different instance")
	}
	if _, err := bad.List(ctx, grant, "", 25); err == nil {
		t.Fatal("accepted wrong instance for data read")
	}
	if pairs != 1 || reads != 1 || leaks != 0 {
		t.Fatal(pairs, reads, leaks)
	}
	cfg.Origin = "http://127.0.0.1.example.test:8090"
	if _, err := New(cfg); err == nil {
		t.Fatal("allowed external Host")
	}
}

func TestIndexDoesNotAcceptRuntimeClaimsOrInvalidPageOrder(t *testing.T) {
	components := map[string]string{"release": "index"}
	raw, _ := json.Marshal(components)
	signature := fmt.Sprintf("%x", sha256.Sum256(raw))
	row := func(id, check string) map[string]any {
		return map[string]any{"edition_id": strings.Repeat(id, 64), "committed": true, "last_check": check}
	}
	for _, sample := range []struct {
		name  string
		items []map[string]any
		next  string
		valid bool
	}{
		{"committed last checks", []map[string]any{row("1", "ready"), row("2", "damaged"), row("3", "unknown")}, strings.Repeat("3", 64), true},
		{"runtime claim", []map[string]any{{"edition_id": strings.Repeat("1", 64), "status": "ready"}}, "", false},
		{"mixed runtime claim", []map[string]any{{"edition_id": strings.Repeat("1", 64), "committed": true, "last_check": "ready", "status": "ready"}}, "", false},
		{"duplicate", []map[string]any{row("1", "ready"), row("1", "ready")}, "", false},
		{"unordered", []map[string]any{row("2", "ready"), row("1", "ready")}, "", false},
		{"skipped cursor", []map[string]any{row("1", "ready")}, strings.Repeat("2", 64), false},
		{"empty cursor", []map[string]any{}, strings.Repeat("1", 64), false},
		{"unknown status", []map[string]any{row("1", "runtime_ready")}, "", false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(componentHeader, signature)
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == basePath+"identity" {
					json.NewEncoder(w).Encode(map[string]any{"protocol": "starry-workspace", "version": 1,
						"workspace_id": "W", "instance_id": "I", "components": components})
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"items": sample.items, "next_cursor": sample.next})
			}))
			defer server.Close()
			client, err := New(Config{Origin: server.URL, WorkspaceID: "W", InstanceID: "I", ComponentsDigest: signature})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.List(context.Background(), "grant", "", 25)
			if (err == nil) != sample.valid {
				t.Fatalf("valid=%v, error=%v", sample.valid, err)
			}
		})
	}
}
