package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

// V1 exposes whole-workspace backup and offline restore, not the standalone
// Dart Host's edition zip protocol. Retain both integration paths.
func v1BackupRoundTrip(t *testing.T, temporary, installed string, roots []string, start func(string, string) func(), stopSource func()) {
	t.Helper()
	client := func(root string) *workspacehost.V1HostClient {
		ticket, err := workspacehost.DiscoverV1LocalHost(root)
		if err != nil {
			t.Fatal(err)
		}
		c, err := workspacehost.NewV1HostClient(ticket)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	request := func(c *workspacehost.V1HostClient, path string, body any, status int, out any) {
		t.Helper()
		var reader io.Reader
		method := http.MethodGet
		if body != nil {
			method = http.MethodPost
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			reader = bytes.NewReader(data)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, c.Origin+"/api/workspace/v1/"+path, reader)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+c.BearerToken)
		req.Header.Set("X-Starry-Protocol-Version", "1")
		req.Header.Set("X-Starry-Contract-Digest", workspacehost.AgentCatalogDigest)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.HTTP.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("%s %s: got HTTP %d, want %d", method, path, res.StatusCode, status)
		}
		if out != nil {
			if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out); err != nil {
				t.Fatal(err)
			}
		}
	}
	source := client(roots[0])
	const id = "session-fixture"
	const title = "Isolated backup round trip"
	request(source, "chat/sessions", map[string]string{"operation_id": "create-fixture", "session_id": id, "title": title}, http.StatusCreated, nil)
	checkSession := func(c *workspacehost.V1HostClient) string {
		var page struct {
			Workspace string `json:"workspace_id"`
			Sessions  []struct {
				ID    string `json:"session_id"`
				Title string `json:"title"`
			} `json:"sessions"`
		}
		request(c, "chat/sessions", nil, http.StatusOK, &page)
		if page.Workspace == "" || len(page.Sessions) != 1 || page.Sessions[0].ID != id || page.Sessions[0].Title != title {
			t.Fatal("session identity or content differs")
		}
		return page.Workspace
	}
	workspace := checkSession(source)
	backup := filepath.Join(temporary, "backup")
	opts := map[string]string{"backup_dir": backup}
	var manifest, verified, restored map[string]any
	request(source, "workspaces/backup", opts, http.StatusCreated, &manifest)
	if manifest["workspace_id"] != workspace || manifest["excludes_credentials"] != true {
		t.Fatal("invalid workspace backup")
	}
	request(source, "workspaces/restore", opts, http.StatusOK, &verified)
	if verified["verified"] != true || verified["excludes_credentials"] != true || verified["restored"] != nil {
		t.Fatal("online endpoint must only verify")
	}
	stopSource()
	if err := os.Mkdir(roots[1], 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd, err := isolatedDeviceCommand(ctx, temporary, filepath.Join(installed, programName("starry-host-desktop")), "--restore-backup", "--backup-dir", backup, "--workspace-root", roots[1])
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.Output()
	if err != nil || json.Unmarshal(output, &restored) != nil || restored["restored"] != true || restored["workspace_id"] != workspace || restored["excludes_credentials"] != true {
		t.Fatalf("offline workspace restore failed: %v", err)
	}
	if info, err := os.Lstat(filepath.Join(roots[1], "node.db")); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		t.Fatal("offline Host restore did not publish the node registry")
	}
	if id, err := v1WorkspaceID(roots[1]); err != nil || id != workspace {
		t.Fatal("restored layout lost the selected volume")
	}
	stop := start(roots[1], "")
	defer stop()
	target := client(roots[1])
	if target.BearerToken == source.BearerToken || checkSession(target) != workspace {
		t.Fatal("restored workspace lost its identity or reused a credential")
	}
	t.Log("V1 backup, online verification, offline restore, cold session read and independent owner credential verified")
}
