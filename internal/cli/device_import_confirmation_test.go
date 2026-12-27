package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDeviceCLIImportConfirmationAndNoSilentRenewal(t *testing.T) {
	var requests atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer s.Close()
	for _, args := range [][]string{
		{"import-draft", "--origin", s.URL, "--workspace", "w", "--instance", "i", "--components", strings.Repeat("a", 64)},
		{"import-draft", "--confirm-device-import", "--workspace-root", "test-root", "--credential-file", "test-credential"},
		{"import-status", "--origin", s.URL, "--workspace", "w", "--instance", "i", "--components", strings.Repeat("a", 64), "--input", "should-not-be-read"},
		{"import-status", "--workspace-root", "test-root", "--credential-file", "test-credential"},
	} {
		var out, err bytes.Buffer
		if code := runDevice(context.Background(), args, &out, &err); code == 0 || out.Len() != 0 || err.Len() == 0 {
			t.Fatalf("invalid confirmation produced success: %s %s", &out, &err)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("invalid selection contacted the device")
	}
}

func TestDeviceCLICancelledImportReadsOriginalWithoutRetry(t *testing.T) {
	t.Setenv("STARRY_DEVICE_GRANT", "fixture-grant")
	source := filepath.Join(t.TempDir(), "card.json")
	body := []byte("{}")
	if err := os.WriteFile(source, body, 0600); err != nil {
		t.Fatal(err)
	}
	digest := bytesDigest(body)
	components := bytesDigest([]byte(`{"v":1}`))
	for _, scenario := range []string{"valid", "wrong selection", "unexpected result"} {
		t.Run(scenario, func(t *testing.T) {
			var statuses, capabilities, writes atomic.Int64
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Starry-Workspace-Components", components)
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/workspace/v1/identity" {
					fmt.Fprint(w, `{"protocol":"starry-workspace","version":1,"workspace_id":"w","instance_id":"i","components":{"v":1}}`)
					return
				}
				if r.Header.Get("Authorization") != "Bearer fixture-grant" {
					t.Error("original grant missing")
					w.WriteHeader(http.StatusForbidden)
					return
				}
				switch r.URL.Path {
				case "/api/workspace/v1/file-ingress/capabilities":
					capabilities.Add(1)
					if r.Method != http.MethodGet {
						t.Error("capability used wrong method")
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"file_ingress": 1, "workspace_id": "w", "device_id": "i",
						"generation": 3, "library_key": "local", "library_revision": 12,
						"max_item_bytes": 64 << 20, "purposes": []string{"characterImport"},
					})
				case "/api/workspace/v1/file-ingress/import-status":
					statuses.Add(1)
					var input map[string]any
					if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&input) != nil ||
						input["operation_id"] != "fixture-cancelled" || input["workspace_id"] != "w" ||
						input["device_id"] != "i" || input["generation"] != float64(3) ||
						input["library_key"] != "local" || input["target_revision"] != float64(12) ||
						input["file_ingress"] != float64(1) || len(input) != 7 {
						t.Error("status did not read the exact original operation")
					}
					selection := map[string]any{"resource_type": "character", "format": "json",
						"digest": digest, "size": 2, "import_embedded_worldbooks": false}
					if scenario == "wrong selection" {
						selection["format"] = "png"
					}
					result := map[string]any{"file_ingress": 1, "scope": "device_library_draft",
						"workspace_id": "w", "device_id": "i", "generation": 3, "library_key": "local",
						"target_revision": 12, "operation_id": "fixture-cancelled", "uploaded_to_official": false,
						"state": "cancelled_before_start", "selection": selection}
					if scenario == "unexpected result" {
						result["result"] = map[string]any{"id": "must-not-exist", "resource_type": "character", "uploaded_to_official": false}
					}
					_ = json.NewEncoder(w).Encode(result)
				default:
					writes.Add(1)
					t.Errorf("cancelled operation unexpectedly contacted %s", r.URL.Path)
					w.WriteHeader(http.StatusForbidden)
				}
			}))
			defer s.Close()
			options := []string{"--origin", s.URL, "--workspace", "w", "--instance", "i", "--components", components,
				"--library-key", "local", "--generation", "3", "--target-revision", "12",
				"--type", "character", "--format", "json", "--size", "2", "--sha256", digest, "--operation-id", "fixture-cancelled"}
			var out, logs bytes.Buffer
			if code := runDevice(context.Background(), append([]string{"import-status"}, options...), &out, &logs); scenario == "valid" {
				var status struct {
					State       string          `json:"state"`
					OperationID string          `json:"operation_id"`
					Result      json.RawMessage `json:"result"`
				}
				if code != 0 || json.Unmarshal(out.Bytes(), &status) != nil ||
					status.State != "cancelled_before_start" || status.OperationID != "fixture-cancelled" || status.Result != nil {
					t.Errorf("original cancellation not reported as a read-only terminal state: %d %s %s", code, out.String(), logs.String())
				}
			} else if code == 0 || out.Len() != 0 {
				t.Error("mismatched cancelled receipt accepted")
			}
			out.Reset()
			logs.Reset()
			draft := append(append([]string{"import-draft"}, options...), "--input", source, "--confirm-device-import")
			if code := runDevice(context.Background(), draft, &out, &logs); code == 0 || out.Len() != 0 {
				t.Error("cancelled operation was treated as successful import")
			}
			if scenario == "valid" && (!strings.Contains(logs.String(), "cancelled") || !strings.Contains(logs.String(), "do not resend")) {
				t.Errorf("cancelled operation did not give definite no-resend guidance: %s", logs.String())
			}
			if statuses.Load() != 2 || capabilities.Load() != 1 || writes.Load() != 0 {
				t.Fatalf("cancelled intent crossed write boundary: status=%d capabilities=%d mutation=%d",
					statuses.Load(), capabilities.Load(), writes.Load())
			}
			after, err := os.ReadFile(source)
			if err != nil || !bytes.Equal(after, body) {
				t.Fatal("read-only status or cancelled import altered input")
			}
		})
	}
}
