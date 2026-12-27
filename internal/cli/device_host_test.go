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
)

func TestTerminalHostStartRequiresOfficialLayoutAndPinnedPrograms(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix launcher")
	}
	base, pin := testNativePackage(t, "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(base, "components", "v1", "bin", "starry-cli")
	write := func(p string, b []byte) {
		t.Helper()
		if e := os.WriteFile(p, b, 0755); e != nil {
			t.Fatal(e)
		}
	}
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
	for _, version := range []int{2, 3} {
		write(marker, []byte(fmt.Sprintf(`{"layout_version":%d,"storage_mode":"host","status":"committed"}`, version)))
		if call(args) == 0 {
			t.Fatalf("old package accepted layout %d", version)
		}
	}
	write(marker, []byte(`{"layout_version":1,"storage_mode":"host","status":"committed"}`))
	if call(args) != 0 {
		t.Fatal(stderr.String())
	}
	inv, err := verifyProgramPackage(base, pin)
	if err != nil {
		t.Fatal(err)
	}
	addCompilerTestInventory(t, base, &inv)
	current := writeProgramTestInventory(t, base, inv)
	currentArgs := []string{"host-start", "--workspace", root, "--programs-sha256", current}
	write(marker, []byte(`{"layout_version":2,"storage_mode":"host","status":"committed"}`))
	if call(currentArgs) != 0 {
		t.Fatal("valid layout 2 compiler inventory denied", stderr.String())
	}
	write(filepath.Join(base, "starry-host-desktop"), []byte("swapped"))
	if call(currentArgs) == 0 {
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

func TestWorkspaceCompilerReceiptVersionIsAdvertised(t *testing.T) {
	var out, err bytes.Buffer
	if code := Run(context.Background(), []string{"--version"}, nil, &out, &err); code != 0 {
		t.Fatalf("version failed: %s", err.String())
	}
	var envelope struct {
		Data struct {
			Layout int `json:"workspaceHostLayout"`
			ABI    int `json:"workspaceCompilerReceiptAbi"`
		} `json:"data"`
	}
	if json.Unmarshal(out.Bytes(), &envelope) != nil || envelope.Data.Layout != 2 || envelope.Data.ABI != 1 {
		t.Fatal("version did not advertise exact current Host layout and compiler receipt ABI")
	}
}
