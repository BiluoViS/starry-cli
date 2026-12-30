package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

func TestTerminalHostStartRequiresOfficialLayoutAndPinnedPrograms(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix launcher")
	}
	base, pin, exe := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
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
		if program != filepath.Join(base, programName("starry-host-desktop")) || len(argv) < 7 ||
			argv[0] != "--v1-http-host" || argv[1] != "--workspace-root" || argv[2] != root {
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
	_ = os.Remove(old)
	if e := os.MkdirAll(filepath.Join(root, "runtime"), 0700); e != nil {
		t.Fatal(e)
	}
	marker := filepath.Join(root, "runtime", "layout-v1.json")
	for _, content := range []string{
		`{"layout_version":1,"storage_mode":"native","status":"committed"}`,
		`{"layout_version":1,"storage_mode":"host","status":"committed"}`,
		`{"layout_version":2,"storage_mode":"host","status":"committed"}`,
	} {
		write(marker, []byte(content))
		if call(args) == 0 {
			t.Fatalf("legacy layout marker accepted: %s", content)
		}
	}
	_ = os.RemoveAll(filepath.Join(root, "runtime"))
	for _, dir := range []string{
		filepath.Join(root, "workspaces", "ws-existing", "blobs", "sha256"),
		filepath.Join(root, "workspaces", "ws-existing", "blobs", "staging"),
	} {
		if e := os.MkdirAll(dir, 0700); e != nil {
			t.Fatal(e)
		}
	}
	write(filepath.Join(root, "node.db"), []byte("v1 node"))
	write(filepath.Join(root, "workspaces", "ws-existing", "engine.db"), []byte("v1 engine"))
	if call(args) != 0 {
		t.Fatal(stderr.String())
	}
	write(filepath.Join(base, "starry-host-desktop"), []byte("swapped"))
	if call(args) == 0 {
		t.Fatal("changed runtime accepted")
	}
	if calls != 2 {
		t.Fatal("unsafe launch attempted", calls)
	}
}

func TestHostStatusChecksIdentityOnlyAndUsesNoGrant(t *testing.T) {
	t.Setenv("STARRY_DEVICE_GRANT", "secret")
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api/workspace/v1/identity" || r.Header.Get("Authorization") != "" {
			t.Errorf("unsafe diagnostics request")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"node_id":                "node-1",
			"workspace_id":           "w",
			"authority_id":           "auth-1",
			"instance_id":            "i",
			"instance_epoch":         1,
			"protocol_version":       workspacehost.AgentEngineProtocolVersion,
			"contract_digest":        workspacehost.AgentCatalogDigest,
			"prompt_estimator":       workspacehost.AgentPromptEstimatorID,
			"available_capabilities": []string{"engine.protocol.v1"},
		})
	}))
	defer s.Close()
	args := []string{"device", "host-status", "--origin", s.URL, "--workspace", "w", "--instance", "i", "--components", workspacehost.AgentCatalogDigest}
	var out, stderr bytes.Buffer
	if n := Run(context.Background(), args, nil, &out, &stderr); n != 0 {
		t.Fatal(n, out.String(), stderr.String())
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil ||
		got["status"] != "identity_verified" ||
		got["workspace_id"] != "w" ||
		got["instance_id"] != "i" ||
		got["contract_digest"] != workspacehost.AgentCatalogDigest ||
		strings.Contains(out.String()+stderr.String(), "secret") {
		t.Fatal(out.String(), stderr.String())
	}
	args[7] = "another"
	out.Reset()
	stderr.Reset()
	if n := Run(context.Background(), args, nil, &out, &stderr); n == 0 || out.Len() != 0 {
		t.Fatal("mismatch accepted")
	}
	// Explicit --v1=false MUST be rejected without falling back or probing upstream.
	out.Reset()
	stderr.Reset()
	if n := Run(context.Background(), []string{"device", "host-status", "--v1=false", "--origin", s.URL, "--workspace", "w", "--instance", "i", "--components", workspacehost.AgentCatalogDigest}, nil, &out, &stderr); n == 0 || out.Len() != 0 {
		t.Fatal("explicit --v1=false accepted")
	}
	if calls != 2 {
		t.Fatal(calls)
	}
	// Legacy-only identity payload MUST fail closed (no silent legacy fallback).
	legacyDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(`{"v":1}`)))
	legacySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Starry-Workspace-Components", legacyDigest)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"protocol":"starry-workspace","version":1,"workspace_id":"w","instance_id":"i","components":{"v":1}}`)
	}))
	defer legacySrv.Close()
	out.Reset()
	stderr.Reset()
	if n := Run(context.Background(), []string{"device", "host-status", "--origin", legacySrv.URL, "--workspace", "w", "--instance", "i", "--components", legacyDigest}, nil, &out, &stderr); n == 0 || out.Len() != 0 {
		t.Fatal("legacy identity payload unexpectedly accepted")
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

func TestForegroundHostCancelExitsBoundedWhenChildIgnoresInterrupt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell trap child; see device_host_windows_test.go for native Windows child")
	}
	prevDelay := foregroundWaitDelay
	foregroundWaitDelay = 150 * time.Millisecond
	t.Cleanup(func() { foregroundWaitDelay = prevDelay })

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := foregroundHost(ctx, "/bin/sh", []string{"-c", `trap '' INT; sleep 2`}, io.Discard)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected cancelled foreground host to return an error")
	}
	if elapsed >= 900*time.Millisecond {
		t.Fatalf("foreground host cancel was not bounded: took %v", elapsed)
	}
}

func TestWindowsForegroundCancelPolicyFallbackAndBoundedExit(t *testing.T) {
	t.Run("prefers bounded gracefulStop on Windows and never invokes os.Interrupt", func(t *testing.T) {
		var stopTimeout time.Duration
		var stopCalled, ctrlCalled, interruptCalled, killCalled bool
		err := cancelForegroundWithFallback(true, 400*time.Millisecond, foregroundCancelOps{
			gracefulStop: func(timeout time.Duration) error {
				stopCalled = true
				stopTimeout = timeout
				return nil
			},
			ctrlBreak: func() error { ctrlCalled = true; return nil },
			interrupt: func() error { interruptCalled = true; return errors.New("not supported by windows") },
			kill:      func() error { killCalled = true; return nil },
		})
		if err != nil || !stopCalled || ctrlCalled || interruptCalled || killCalled {
			t.Fatalf("unexpected Windows gracefulStop flow: err=%v stop=%v ctrl=%v int=%v kill=%v", err, stopCalled, ctrlCalled, interruptCalled, killCalled)
		}
		if stopTimeout != 200*time.Millisecond {
			t.Fatalf("expected bounded stop timeout 200ms, got %v", stopTimeout)
		}
	})

	t.Run("falls back to ctrlBreak when gracefulStop fails", func(t *testing.T) {
		var ctrlCalled, killCalled bool
		err := cancelForegroundWithFallback(true, 200*time.Millisecond, foregroundCancelOps{
			gracefulStop: func(time.Duration) error { return errors.New("http stop refused") },
			ctrlBreak:    func() error { ctrlCalled = true; return nil },
			kill:         func() error { killCalled = true; return nil },
		})
		if err != nil || !ctrlCalled || killCalled {
			t.Fatalf("expected ctrlBreak fallback without kill: err=%v ctrl=%v kill=%v", err, ctrlCalled, killCalled)
		}
	})

	t.Run("falls back immediately to kill when gracefulStop and ctrlBreak both fail", func(t *testing.T) {
		var killCalled bool
		err := cancelForegroundWithFallback(true, 200*time.Millisecond, foregroundCancelOps{
			gracefulStop: func(time.Duration) error { return errors.New("http stop refused") },
			ctrlBreak:    func() error { return errors.New("no console attached") },
			kill:         func() error { killCalled = true; return nil },
		})
		if err != nil || !killCalled {
			t.Fatalf("expected immediate kill fallback: err=%v kill=%v", err, killCalled)
		}
	})

	t.Run("real foregroundHostWithUnlock with simulated Windows policy kills hung child within WaitDelay", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Unix shell child; native Windows covered in device_host_windows_test.go")
		}
		prevDelay := foregroundWaitDelay
		prevCancel := foregroundCancel
		foregroundWaitDelay = 150 * time.Millisecond
		var policyInvoked atomic.Int32
		foregroundCancel = func(cmd *exec.Cmd, stopClient *workspacehost.V1HostClient, waitDelay time.Duration) error {
			policyInvoked.Add(1)
			return cancelForegroundWithFallback(true, waitDelay, foregroundCancelOps{
				ctrlBreak: func() error { return errors.New("simulated no console") },
				kill:      cmd.Process.Kill,
			})
		}
		t.Cleanup(func() {
			foregroundWaitDelay = prevDelay
			foregroundCancel = prevCancel
		})

		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := foregroundHost(ctx, "/bin/sh", []string{"-c", `trap '' INT; sleep 2`}, io.Discard)
		elapsed := time.Since(start)
		if err == nil || policyInvoked.Load() != 1 {
			t.Fatalf("expected simulated Windows cancel to terminate child: err=%v calls=%d", err, policyInvoked.Load())
		}
		if elapsed >= 800*time.Millisecond {
			t.Fatalf("simulated Windows foreground cancel exceeded bounded exit: %v", elapsed)
		}
	})

	t.Run("real foregroundHostWithUnlock captures V1 stopClient and invokes gracefulStop under Windows policy", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Unix shell child; native Windows covered in device_host_windows_test.go")
		}
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		makeV1Volume(t, root, "ws-default")
		livePID := os.Getpid()
		liveImage, _, alive, err := localProcessImage(context.Background(), livePID)
		if err != nil || !alive || !plainPath(liveImage) {
			t.Fatalf("live image unavailable: %q %v", liveImage, err)
		}
		if err := registerProgram(root, liveImage); err != nil {
			t.Fatal(err)
		}

		const bearer = "synthetic-foreground-stop-token"
		const instanceID = "inst-foreground-stop"
		var stopCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Header.Get("Authorization") != "Bearer "+bearer {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch r.URL.Path {
			case "/api/workspace/v1/handshake":
				_ = json.NewEncoder(w).Encode(workspacehost.V1HandshakeResponse{
					ProtocolVersion:       workspacehost.AgentEngineProtocolVersion,
					ContractDigest:        workspacehost.AgentCatalogDigest,
					AvailableCapabilities: []string{"engine.protocol.v1", "resource_guard.seven_dim"},
					PromptEstimator:       workspacehost.AgentPromptEstimatorID,
				})
			case "/api/workspace/v1/gateway/v1/health":
				_, _ = w.Write([]byte(`{"status":"ready","assets":{}}`))
			case "/api/workspace/v1/service/stop":
				stopCalls.Add(1)
				w.WriteHeader(http.StatusAccepted)
				_, _ = w.Write([]byte(`{"status":"draining"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		ticket := workspacehost.V1LocalConnectionTicket{
			SchemaVersion:   1,
			Origin:          srv.URL,
			WsOrigin:        "ws://127.0.0.1:0",
			WorkspaceID:     "ws-default",
			AuthorityID:     "auth-fg",
			InstanceID:      instanceID,
			InstanceEpoch:   1,
			NodeID:          "node-fg",
			PrincipalID:     "local-owner",
			DeviceID:        "local-desktop",
			BearerToken:     bearer,
			ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
			ContractDigest:  workspacehost.AgentCatalogDigest,
			PromptEstimator: workspacehost.AgentPromptEstimatorID,
			PID:             uint32(livePID),
			StartedAtMs:     1,
		}
		disc := workspacehost.V1LocalServiceDiscovery{
			SchemaVersion:   1,
			Origin:          srv.URL,
			WsOrigin:        "ws://127.0.0.1:0",
			WorkspaceID:     "ws-default",
			AuthorityID:     "auth-fg",
			InstanceID:      instanceID,
			InstanceEpoch:   1,
			NodeID:          "node-fg",
			ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
			ContractDigest:  workspacehost.AgentCatalogDigest,
			PromptEstimator: workspacehost.AgentPromptEstimatorID,
			PID:             uint32(livePID),
			StartedAtMs:     1,
		}
		if err := writePrivateJSON(filepath.Join(root, "runtime", "local-connection.json"), ticket); err != nil {
			t.Fatal(err)
		}
		if err := writePrivateJSON(filepath.Join(root, "runtime", "local-service.json"), disc); err != nil {
			t.Fatal(err)
		}

		// Create a tiny helper script that prints a valid V1 ready line then ignores SIGINT and sleeps 2s.
		helper := filepath.Join(t.TempDir(), "fake-v1-host.sh")
		readyJSON, _ := json.Marshal(map[string]any{
			"status":           "ready",
			"origin":           srv.URL,
			"workspace_id":     "ws-default",
			"instance_id":      instanceID,
			"protocol_version": workspacehost.AgentEngineProtocolVersion,
			"contract_digest":  workspacehost.AgentCatalogDigest,
		})
		script := fmt.Sprintf("#!/bin/sh\ntrap '' INT\nprintf '%%s\\n' '%s'\nsleep 2\n", string(readyJSON))
		if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}

		prevDelay := foregroundWaitDelay
		prevCancel := foregroundCancel
		foregroundWaitDelay = 150 * time.Millisecond
		foregroundCancel = func(cmd *exec.Cmd, stopClient *workspacehost.V1HostClient, waitDelay time.Duration) error {
			var graceful func(time.Duration) error
			if stopClient != nil {
				graceful = func(timeout time.Duration) error {
					stopCtx, stopDone := context.WithTimeout(context.Background(), timeout)
					defer stopDone()
					return stopClient.Stop(stopCtx)
				}
			}
			return cancelForegroundWithFallback(true, waitDelay, foregroundCancelOps{
				gracefulStop: graceful,
				kill:         cmd.Process.Kill,
			})
		}
		t.Cleanup(func() {
			foregroundWaitDelay = prevDelay
			foregroundCancel = prevCancel
		})

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var out bytes.Buffer
		start := time.Now()
		err = foregroundHostWithUnlock(
			ctx,
			helper,
			[]string{"--v1-http-host", "--workspace-root", root, "--workspace-id", "ws-default"},
			&out,
			func() { cancel() },
		)
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("expected cancelled foreground host to return an error")
		}
		if stopCalls.Load() != 1 {
			t.Fatalf("expected gracefulStop to invoke /service/stop once, got %d", stopCalls.Load())
		}
		// Child ignored stop and stayed sleeping 2s, so WaitDelay (150ms) must have killed it well under 900ms.
		if elapsed >= 900*time.Millisecond {
			t.Fatalf("expected WaitDelay to kill unresponsive child after gracefulStop, took %v", elapsed)
		}
		if !strings.Contains(out.String(), instanceID) {
			t.Fatalf("expected startup identity to be emitted before cancel, got %q", out.String())
		}
	})
}
