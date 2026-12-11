package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/allenvissong-source/starry-cli/internal/editionbackup"
)

func TestDeviceBackupPrivateAtomicThenVerifyWithoutHost(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("private Unix export")
	}
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(root, 0700); e != nil {
		t.Fatal(e)
	}
	h := func(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
	payload := []byte(`{"asset_type":"worldbook","schema_version":"starry_formal_asset_manifest_v1","content":{"name":"private test contents"}}`)
	uuid := "12345678-1234-4234-8234-123456789abc"
	manifest, e := json.Marshal(map[string]any{"schema": "starry.delivery-manifest.v1", "root_repository_id": uuid, "root_revision_id": uuid, "nodes": []any{map[string]any{"source_repository_id": uuid, "source_revision_id": uuid, "resource_type": "worldbook", "source_manifest_digest": "sha256:" + h(payload), "payload_digest": h(payload), "payload_byte_size": len(payload), "terms_version": "local-copy-v1", "terms_digest": "4be750cad835d2a437487232d74303eac4e4b49f79d3402abce32d692f3a4883", "dependencies": []any{}, "media": []any{}}}})
	if e != nil {
		t.Fatal(e)
	}
	edition := h(manifest)
	component := h([]byte(`{"v":1}`))
	damaged := true
	calls := 0
	var releases atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("X-Starry-Workspace-Components", component)
		if strings.HasSuffix(r.URL.Path, "/identity") {
			if r.Header.Get("Authorization") != "" {
				t.Error("identity received credential")
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"protocol":"starry-workspace","version":1,"workspace_id":"w","instance_id":"i","components":{"v":1}}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/exports") || strings.HasSuffix(r.URL.Path, "/export-release") {
			if r.Header.Get("Authorization") != "Bearer edition-test-grant" || r.Method != "POST" {
				t.Error("invalid export authorization")
			}
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/exports") {
				json.NewEncoder(w).Encode(map[string]any{"edition_id": edition, "export_id": h([]byte("export")), "expires_at": 1})
			} else {
				var release struct {
					ID string `json:"export_id"`
				}
				if err := json.NewDecoder(r.Body).Decode(&release); err != nil || release.ID != h([]byte("export")) {
					t.Error("invalid export release", err)
				}
				releases.Add(1)
				fmt.Fprint(w, `{"released":true}`)
			}
			return
		}
		if r.Header.Get("Authorization") != "Bearer edition-test-grant" || r.Method != "GET" {
			t.Error("not an authorized read")
		}
		if r.URL.Query().Get("export") != h([]byte("export")) {
			t.Error("read escaped export protection")
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		switch r.URL.Path {
		case "/api/workspace/v1/library/editions/" + edition + "/manifest":
			w.Write(manifest)
		case "/api/workspace/v1/library/editions/" + edition + "/blobs/" + h(payload):
			if damaged {
				fmt.Fprint(w, "damage")
			} else {
				w.Write(payload)
			}
		default:
			t.Error("unrequested path", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	t.Setenv("STARRY_DEVICE_GRANT", "edition-test-grant")
	file := filepath.Join(root, "private.zip")
	args := []string{"device", "backup-export", "--origin", server.URL, "--workspace", "w", "--instance", "i", "--components", component, "--edition", edition, "--output", file}
	var out, stderr bytes.Buffer
	run := func(a []string) int {
		out.Reset()
		stderr.Reset()
		return Run(context.Background(), a, nil, &out, &stderr)
	}
	if run(args) == 0 {
		t.Fatal("corrupt Host data accepted")
	}
	if releases.Load() != 1 {
		t.Fatal("unsuccessful export did not release retention")
	}
	entries, e := os.ReadDir(root)
	if e != nil || len(entries) != 0 {
		t.Fatal("incomplete output left behind", entries, e)
	}
	damaged = false
	if run(args) != 0 {
		t.Fatal(stderr.String())
	}
	st, e := os.Stat(file)
	if e != nil || st.Mode().Perm() != 0600 {
		t.Fatal("backup not private")
	}
	var exported backupResult
	if err := json.Unmarshal(out.Bytes(), &exported); err != nil || exported.Status != "exported" ||
		exported.ArchiveBytes != st.Size() || !exported.FitsHostSizeLimits || releases.Load() != 2 {
		t.Fatal("incorrect export receipt or retention release", out.String(), err)
	}
	oldCalls := calls
	if run(args) == 0 || calls != oldCalls {
		t.Fatal("existing file overwritten or read sent")
	}
	server.Close()
	t.Setenv("STARRY_DEVICE_GRANT", "")
	t.Setenv("STARRY_CLI_CONFIG", filepath.Join(root, "missing-cloud-config"))
	if run([]string{"device", "backup-verify", "--edition", edition, "--input", file}) != 0 || !strings.Contains(out.String(), `"status":"verified"`) || strings.Contains(out.String(), "private test") || strings.Contains(out.String(), "grant") {
		t.Fatal(out.String(), stderr.String())
	}
	var verified struct {
		Archive      int64 `json:"archive_bytes"`
		Content      int64 `json:"content_bytes"`
		RequestLimit int64 `json:"host_request_max_bytes"`
		ContentLimit int64 `json:"host_content_max_bytes"`
		OfflineLimit int64 `json:"offline_blob_max_bytes"`
		Fits         bool  `json:"fits_host_size_limits"`
	}
	if err := json.Unmarshal(out.Bytes(), &verified); err != nil ||
		verified.Archive != st.Size() || verified.Content != int64(len(manifest)+len(payload)) ||
		verified.RequestLimit != 130<<20 || verified.ContentLimit != 128<<20 ||
		verified.OfflineLimit != 512<<20 || !verified.Fits {
		t.Fatal("incorrect offline preflight", out.String(), err)
	}
	if run([]string{"device", "backup-verify", "--edition", edition, "--input", file, "--origin", server.URL}) == 0 {
		t.Fatal("offline verifier accepted Host options")
	}
	if run([]string{"device", "backup-verify", "--input", file}) == 0 || !strings.Contains(stderr.String(), "--edition") {
		t.Fatal("missing edition did not produce an actionable error", stderr.String())
	}
	if run([]string{"device", "backup-verify", "--edition", edition, "--input", file + ".missing"}) == 0 || !strings.Contains(stderr.String(), "does not exist") {
		t.Fatal("missing archive did not produce an actionable error", stderr.String())
	}
	if err := os.Truncate(file, editionbackup.MaxArchiveBytes+1); err != nil {
		t.Fatal(err)
	}
	if run([]string{"device", "backup-verify", "--edition", edition, "--input", file}) == 0 || !strings.Contains(stderr.String(), "offline size limit") {
		t.Fatal("oversize offline archive did not identify the limit", stderr.String())
	}
}

func TestBackupReceiptSeparatesHostRequestAndContentLimits(t *testing.T) {
	if backupReceipt("exported", editionbackup.Summary{Bytes: 128 << 20, ManifestBytes: 1}, 129<<20).FitsHostSizeLimits {
		t.Fatal("content exceeds the Host limit even though the request size fits")
	}
	if backupReceipt("verified", editionbackup.Summary{Bytes: 128 << 20}, (130<<20)+1).FitsHostSizeLimits {
		t.Fatal("request exceeds the Host limit even though content fits")
	}
}

func TestDeviceOversizedRequestStopsBeforeConnecting(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(root, "over-limit.zip")
	if err := os.WriteFile(input, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(input, (130<<20)+1); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"backup-repair", "backup-restore"} {
		t.Run(action, func(t *testing.T) {
			var out, stderr bytes.Buffer
			// Neither connection nor renewal can proceed for this missing library.
			// Seeing the size error therefore proves it took precedence over both.
			rc := Run(context.Background(), []string{"device", action,
				"--input", input, "--workspace-root", filepath.Join(root, "missing-library"),
				"--credential-file", filepath.Join(root, "missing-local-credential"),
				"--edition", strings.Repeat("a", 64), "--operation-id", "backup-preflight"},
				nil, &out, &stderr)
			if rc == 0 || out.Len() != 0 || !strings.Contains(stderr.String(), "backup_request_too_large") {
				t.Fatal(rc, out.String(), stderr.String())
			}
		})
	}
}

func TestDeviceBackupRepairVerifiesThenSendsImmutableSnapshot(t *testing.T) {
	h := func(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
	p := []byte(`{"asset_type":"worldbook","schema_version":"starry_formal_asset_manifest_v1","content":{"name":"private sample"}}`)
	uuid := "12345678-1234-4234-8234-123456789abc"
	m, _ := json.Marshal(map[string]any{"schema": "starry.delivery-manifest.v1", "root_repository_id": uuid, "root_revision_id": uuid, "nodes": []any{map[string]any{"source_repository_id": uuid, "source_revision_id": uuid, "resource_type": "worldbook", "source_manifest_digest": "sha256:" + h(p), "payload_digest": h(p), "payload_byte_size": len(p), "terms_version": "local-copy-v1", "terms_digest": "4be750cad835d2a437487232d74303eac4e4b49f79d3402abce32d692f3a4883", "dependencies": []any{}, "media": []any{}}}})
	id := h(m)
	var zip bytes.Buffer
	if _, err := editionbackup.Write(context.Background(), &zip, id, func(_ context.Context, key string) ([]byte, error) {
		if key == "" {
			return m, nil
		}
		return p, nil
	}); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "archive")
	digest := h([]byte(`{"v":1}`))
	t.Setenv("STARRY_DEVICE_GRANT", "held-admin-grant")
	for _, mode := range []string{"success", "reader", "writer", "corrupt", "wrong-edition", "cross-host", "redirect", "wrong-response", "not-ready"} {
		t.Run(mode, func(t *testing.T) {
			raw := zip.Bytes()
			if mode == "corrupt" {
				raw = append(bytes.Clone(raw), 1)
			}
			if e := os.WriteFile(src, raw, 0600); e != nil {
				t.Fatal(e)
			}
			calls, uploads, redirects := 0, 0, 0
			elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirects++ }))
			defer elsewhere.Close()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("X-Starry-Workspace-Components", digest)
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/workspace/v1/identity":
					if r.Header.Get("Authorization") != "" {
						t.Error("identity received private grant")
					}
					fmt.Fprint(w, `{"protocol":"starry-workspace","version":1,"workspace_id":"w","instance_id":"i","components":{"v":1}}`)
				case "/api/workspace/v1/session":
					if r.Header.Get("Authorization") != "Bearer held-admin-grant" || r.Method != "GET" {
						t.Error("invalid scope preflight")
					}
					if mode == "reader" {
						w.WriteHeader(403)
						return
					}
					if mode == "writer" {
						fmt.Fprint(w, `{"scopes":["read","write"]}`)
						return
					}
					if err := os.WriteFile(src, []byte("substituted private file"), 0600); err != nil {
						t.Error(err)
					}
					fmt.Fprint(w, `{"scopes":["read","write","administer"]}`)
				case "/api/workspace/v1/library/editions/" + id + "/repair":
					uploads++
					b, e := io.ReadAll(r.Body)
					if e != nil || !bytes.Equal(b, zip.Bytes()) || r.ContentLength != int64(zip.Len()) || r.Header.Get("Authorization") != "Bearer held-admin-grant" || r.Header.Get("Content-Type") != "application/zip" || r.Method != "POST" || r.Header.Get("X-Starry-Operation-ID") != "repair-snapshot" {
						t.Error("repair leaked changed input or used wrong request")
					}
					if mode == "redirect" {
						http.Redirect(w, r, elsewhere.URL, 307)
						return
					}
					if mode == "cross-host" {
						w.WriteHeader(404)
						return
					}
					responseID, status := id, "ready"
					if mode == "wrong-response" {
						responseID = h(nil)
					}
					if mode == "not-ready" {
						status = "damaged"
					}
					_ = json.NewEncoder(w).Encode(map[string]string{"edition_id": responseID, "status": status})
				default:
					t.Error("unexpected request path")
				}
			}))
			defer server.Close()
			expected := id
			if mode == "wrong-edition" {
				expected = h(nil)
			}
			var out, stderr bytes.Buffer
			ret := Run(context.Background(), []string{"device", "backup-repair", "--origin", server.URL, "--workspace", "w", "--instance", "i", "--components", digest, "--edition", expected, "--input", src, "--operation-id", "repair-snapshot"}, nil, &out, &stderr)
			if (ret == 0) != (mode == "success") {
				t.Fatal(ret, stderr.String())
			}
			if mode == "corrupt" || mode == "wrong-edition" {
				if calls != 0 {
					t.Fatal("sent request before local verification")
				}
			} else if mode == "reader" || mode == "writer" {
				if uploads != 0 {
					t.Fatal("uploaded without administrative authority")
				}
			} else if uploads != 1 {
				t.Fatal("missing upload")
			}
			if redirects != 0 || strings.Contains(out.String()+stderr.String(), "held-admin-grant") || strings.Contains(out.String()+stderr.String(), "private sample") {
				t.Fatal("unexpected disclosure")
			}
			if ret != 0 && out.Len() != 0 {
				t.Fatal("unconfirmed receipt")
			}
		})
	}
}
