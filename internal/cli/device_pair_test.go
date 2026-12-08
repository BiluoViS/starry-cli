package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A rejected pairing with explicit identity must not leave the reserved grant
// file behind. The empty file would block a retry at the same path.
func TestExplicitPairReleasesGrantWhenHostRejectsTicket(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix file permissions")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARRY_DEVICE_TICKET", "private-test-ticket")
	grantFile := filepath.Join(dir, "grant")
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(`{"v":1}`)))
	accepted := false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Starry-Workspace-Components", digest)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/workspace/v1/identity" {
			fmt.Fprint(w, `{"protocol":"starry-workspace","version":1,"workspace_id":"w","instance_id":"i","components":{"v":1}}`)
			return
		}
		if r.URL.Path != "/api/workspace/v1/pair" || !accepted {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"unauthorized"}`)
			return
		}
		fmt.Fprint(w, `{"protocol":"starry-workspace","version":1,"workspace_id":"w","instance_id":"i","components":{"v":1},"grant":"private-test-grant","scopes":["write"]}`)
	}))
	defer s.Close()
	pair := func() (int, string) {
		t.Helper()
		var out, stderr bytes.Buffer
		code := Run(context.Background(), []string{"device", "pair", "--origin", s.URL, "--workspace", "w",
			"--instance", "i", "--components", digest, "--grant-file", grantFile}, nil, &out, &stderr)
		return code, out.String() + stderr.String()
	}
	if code, output := pair(); code == 0 {
		t.Fatal("rejected pairing succeeded")
	} else if _, statErr := os.Lstat(grantFile); !os.IsNotExist(statErr) {
		t.Fatal("rejected pairing left its reserved grant file")
	} else if !strings.Contains(output, `"code":"unauthorized"`) || strings.Contains(output, "private-test-") {
		t.Fatalf("Host reason was replaced or the ticket was disclosed: %s", output)
	}
	accepted = true
	if code, output := pair(); code != 0 {
		t.Fatalf("retry with the same grant file failed: %s", output)
	}
	held, err := os.ReadFile(grantFile)
	info, statErr := os.Stat(grantFile)
	if err != nil || statErr != nil || info.Mode().Perm() != 0600 || string(held) != "private-test-grant" {
		t.Fatal("accepted pairing did not save the private grant")
	}
}
