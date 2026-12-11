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
	"testing"
	"time"
)

func TestDetachedHostReportsEarlyExit(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix launcher")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	root := t.TempDir()
	script := filepath.Join(root, "early-exit.sh")
	if err := os.WriteFile(script, []byte("exit 23\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := detachedHost(ctx, "/bin/sh", []string{script, root}, &out)
	if err == nil || !strings.Contains(err.Error(), "exit 23") || out.Len() != 0 {
		t.Fatalf("early exit: %v, stdout %q", err, out.String())
	}
}

func TestTerminalHostStartRequiresOfficialLayoutAndPinnedPrograms(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix launcher")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(base, "components", "v1", "bin")
	if err = os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(bin, "starry-cli")
	write := func(p string, b []byte) {
		t.Helper()
		if e := os.WriteFile(p, b, 0755); e != nil {
			t.Fatal(e)
		}
	}
	testExecutable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	native, err := os.ReadFile(testExecutable)
	if err != nil {
		t.Fatal(err)
	}
	var files []map[string]any
	for _, name := range []string{"starry-workspace-host", "starry-host-desktop", "starry-workspace-migrate", "components/v1/bin/starry-cli", "components/v1/bin/starry-format-host", "components/v1/bin/starry-forge"} {
		write(filepath.Join(base, name), native)
		files = append(files, map[string]any{"path": name, "sha256": fmt.Sprintf("%x", sha256.Sum256(native)), "size": len(native), "executable": true})
	}
	if runtime.GOOS == "linux" {
		if err := os.Mkdir(filepath.Join(base, "lib"), 0755); err != nil {
			t.Fatal(err)
		}
		data := []byte("inert library fixture")
		write(filepath.Join(base, "lib/libsqlite3.so"), data)
		files = append(files, map[string]any{"path": "lib/libsqlite3.so", "sha256": fmt.Sprintf("%x", sha256.Sum256(data)), "size": len(data)})
	}
	platform := runtime.GOOS
	if platform == "darwin" {
		platform = "macos"
	}
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	manifest, _ := json.Marshal(map[string]any{"schema_version": 1, "release": "v1", "platform": platform, "architecture": arch, "files": files, "components": testLibraryComponents()})
	manifestPath := filepath.Join(base, "workspace-programs.json")
	write(manifestPath, manifest)
	pin := fmt.Sprintf("%x", sha256.Sum256(manifest))
	args := []string{"host-start", "--workspace", root, "--programs-sha256", pin}
	var stdout, stderr bytes.Buffer
	calls := 0
	run := func(_ context.Context, program string, argv []string, _ io.Writer) error {
		calls++
		if program != filepath.Join(base, "starry-workspace-host") || strings.Join(argv, " ") != strings.Join([]string{"--workspace", root, "--runtime", filepath.Join(base, "starry-host-desktop"), "--local-service", "1", "--bind", "127.0.0.1", "--port", "0", "--injection-port", "0", "--injection-discovery", filepath.Join(root, "runtime", "terminal-injection.json")}, " ") {
			t.Fatal(program, argv)
		}
		return nil
	}
	call := func(a []string) int {
		return runDeviceHost(context.Background(), a, &stdout, &stderr, func() (string, error) { return exe, nil }, run)
	}
	if code := call(args); code != 0 || calls != 1 {
		t.Fatal(code, stderr.String())
	}
	for _, bad := range [][]string{args[:3], append(append([]string{}, args...), "--binary", "/bin/sh"), append(append([]string{}, args...), "--discovery", "relative"), {"host-start", "--workspace", root, "--programs-sha256", strings.Repeat("0", 64)}} {
		if code := call(bad); code == 0 {
			t.Fatal("bad accepted", bad)
		}
	}
	old := filepath.Join(root, "legacy-db")
	write(old, []byte("native database"))
	if call(args) == 0 {
		t.Fatal("nonempty unmarked workspace accepted")
	}
	if e := os.MkdirAll(filepath.Join(root, "runtime"), 0700); e != nil {
		t.Fatal(e)
	}
	marker := filepath.Join(root, "runtime", "layout-v1.json")
	write(marker, []byte(`{"layout_version":1,"storage_mode":"native","status":"committed"}`))
	if call(args) == 0 {
		t.Fatal("native layout accepted")
	}
	write(marker, []byte(`{"layout_version":1,"storage_mode":"host","status":"committed"}`))
	if call(args) != 0 {
		t.Fatal(stderr.String())
	}
	write(marker, []byte(`{"layout_version":2,"storage_mode":"host","status":"committed"}`))
	if call(args) != 0 {
		t.Fatal("current Host layout rejected", stderr.String())
	}
	for _, invalid := range []string{
		`{"layout_version":3,"storage_mode":"host","status":"committed"}`,
		`{"layout_version":2,"storage_mode":"native","status":"committed"}`,
		`{"layout_version":2,"storage_mode":"host","status":"prepared"}`,
	} {
		write(marker, []byte(invalid))
		if call(args) == 0 {
			t.Fatal("unsupported layout accepted", invalid)
		}
	}
	write(marker, []byte(`{"layout_version":2,"storage_mode":"host","status":"committed"}`))
	write(filepath.Join(base, "starry-host-desktop"), []byte("swapped"))
	if call(args) == 0 {
		t.Fatal("changed runtime accepted")
	}
	if calls != 3 {
		t.Fatal("unsafe launch attempted", calls)
	}
}

func TestHostStatusChecksIdentityOnlyAndUsesNoGrant(t *testing.T) {
	t.Setenv("STARRY_DEVICE_GRANT", "secret")
	calls := 0
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(`{"v":1}`)))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api/workspace/v1/identity" || r.Header.Get("Authorization") != "" {
			t.Errorf("unsafe diagnostics request")
		}
		w.Header().Set("X-Starry-Workspace-Components", digest)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"protocol":"starry-workspace","version":1,"workspace_id":"w","instance_id":"i","components":{"v":1},"grant":"secret"}`)
	}))
	defer s.Close()
	args := []string{"device", "host-status", "--origin", s.URL, "--workspace", "w", "--instance", "i", "--components", digest}
	var out, stderr bytes.Buffer
	if n := Run(context.Background(), args, nil, &out, &stderr); n != 0 || out.String() != "{\"status\":\"identity_verified\"}\n" {
		t.Fatal(n, out.String(), stderr.String())
	}
	args[7] = "another"
	out.Reset()
	if n := Run(context.Background(), args, nil, &out, &stderr); n == 0 || out.Len() != 0 {
		t.Fatal("mismatch accepted")
	}
	if calls != 2 {
		t.Fatal(calls)
	}
}

func TestPublicStartupIdentityIsUsableAndDoesNotExposeUnrequestedFields(t *testing.T) {
	raw := `{"protocol":"starry-workspace","version":1,"origin":"http://127.0.0.1:23456","instance_id":"i","workspace_id":"w","components":{"b":2,"a":1},"grant":"not-a-public-field","availability":{"secret":true}}`
	var out bytes.Buffer
	if err := readStartIdentity(strings.NewReader(raw+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if json.Unmarshal(out.Bytes(), &got) != nil || len(got) != 5 || got["status"] != "started" || got["components_sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte(`{"a":1,"b":2}`))) {
		t.Fatal(out.String())
	}
	for _, bad := range []string{strings.Replace(raw, "127.0.0.1", "example.com", 1), "unrecognized", strings.Repeat("x", 2<<20)} {
		out.Reset()
		if readStartIdentity(strings.NewReader(bad), &out) == nil || out.Len() != 0 {
			t.Fatal("untrusted startup line forwarded")
		}
	}
}

func TestPrivateEditionInvitationPairsOnlyAtPinnedIdentity(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix file permissions")
	}
	t.Setenv("STARRY_DEVICE_TICKET", "")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ticketFile := filepath.Join(dir, "invite")
	grantFile := filepath.Join(dir, "grant")
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(`{"v":1}`)))
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "" {
			t.Error("unexpected auth")
		}
		w.Header().Set("X-Starry-Workspace-Components", digest)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/workspace/v1/pair" {
			var req map[string]string
			if json.NewDecoder(r.Body).Decode(&req) != nil || req["ticket"] != "private-test-ticket" || req["scope"] != "editionRead" || req["workspace_id"] != "w" {
				t.Error("incorrect invitation")
			}
		} else if r.URL.Path != "/api/workspace/v1/identity" {
			t.Error("unexpected probe")
		}
		fmt.Fprint(w, `{"protocol":"starry-workspace","version":1,"workspace_id":"w","instance_id":"i","components":{"v":1},"grant":"private-test-grant","scopes":["editionRead"]}`)
	}))
	defer s.Close()
	raw, _ := json.Marshal(map[string]any{"connection": map[string]string{"origin": s.URL, "workspaceId": "w", "instanceId": "i", "componentsDigest": digest, "workspaceRoot": dir}, "ticket": "private-test-ticket"})
	if err = os.WriteFile(ticketFile, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	args := []string{"device", "pair", "--invite-file", ticketFile, "--grant-file", grantFile}
	call := func(a []string) int { return Run(context.Background(), a, nil, &out, &stderr) }
	if err = privateNewPath(ticketFile); err == nil {
		t.Fatal("would overwrite invite")
	}
	if err = privateNewPath(grantFile); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(ticketFile, 0644); err != nil {
		t.Fatal(err)
	}
	if call(args) == 0 || calls != 0 {
		t.Fatal("accepted exposed invite")
	}
	if err = os.Chmod(ticketFile, 0600); err != nil {
		t.Fatal(err)
	}
	if call(append(append([]string{}, args...), "--origin", s.URL)) == 0 || calls != 0 {
		t.Fatal("mixed origins")
	}
	if call(args) != 0 || calls != 2 {
		t.Fatal(stderr.String())
	}
	held, err := os.ReadFile(grantFile)
	if err != nil || string(held) != "private-test-grant" {
		t.Fatal("missing grant")
	}
	if strings.Contains(out.String()+stderr.String(), "private-test-") {
		t.Fatal("credential disclosed")
	}
	if call(args) == 0 || calls != 2 {
		t.Fatal("would replace grant")
	}
}
