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
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

func testV1EngineComponents() map[string]any {
	return map[string]any{
		"release": "v1",
		"engine": map[string]any{
			"protocol":         "starry-engine-v1",
			"protocol_version": workspacehost.AgentEngineProtocolVersion,
			"contract_digest":  workspacehost.AgentCatalogDigest,
			"prompt_estimator": workspacehost.AgentPromptEstimatorID,
		},
		"rust": map[string]any{
			"package":         "starry-host-desktop",
			"preview_package": "starry-prompt-preview",
			"native_compiler": "48aa71f432b80f0a",
			"bundled_sqlite":  true,
		},
	}
}

func buildTestV1TwoPartyPackage(t *testing.T, components map[string]any, omitPreview bool) (string, string, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	native, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	inv := programInventory{Version: 1, Release: "v1", Platform: nativePackagePlatform(), Architecture: nativePackageArch(), Components: components}
	put := func(name string, data []byte, executable bool) programFile {
		t.Helper()
		path := filepath.Join(base, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0600)
		if executable {
			mode = 0700
		}
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
		row := programFile{Path: name, SHA256: bytesDigest(data), Size: int64(len(data)), Executable: executable}
		inv.Files = append(inv.Files, row)
		return row
	}
	for _, name := range []string{"starry-host-desktop", "starry-library-host", "starry-dsh-gateway"} {
		put(programName(name), native, true)
		put(programName(name)+".NOTICES", []byte("notices"), false)
	}
	const prefix = "components/v1/bin/"
	agent := agentInventory{Version: 1, Release: inv.Release, Platform: inv.Platform, Architecture: inv.Architecture, BuiltinManifest: bytesDigest([]byte("skills"))}
	for _, name := range []string{"starry-cli", "starry-format-host", "starry-forge", "starry-prompt-preview"} {
		if omitPreview && name == "starry-prompt-preview" {
			continue
		}
		row := put(prefix+programName(name), native, true)
		agent.Files = append(agent.Files, agentFile{row, "content-sha256:" + row.SHA256})
		agent.Notices = append(agent.Notices, put(row.Path+".NOTICES", []byte("notices"), false))
	}
	caps := put(prefix+"file-capabilities.json", v1JSON(t, map[string]any{
		"fileImportExport": true, "host": programName("starry-format-host"),
	}), false)
	agent.Files = append(agent.Files, agentFile{programFile: caps})
	put("agent-components.json", v1JSON(t, agent), false)
	skill := put("skills/sample/SKILL.md", []byte("fixture"), false)
	skill.Path = "SKILL.md"
	put("builtin-skills-v1.json", v1JSON(t, map[string]any{
		"schema_version": 1, "release": inv.Release,
		"skills": []any{map[string]any{"stable_id": "sample", "files": []programFile{skill}}},
	}), false)
	for _, path := range []string{"identity/ailore.md", "identity/aivril.md", "models_dev_upstream_full.json"} {
		put(path, []byte("fixture"), false)
	}
	if name := sqliteProgramPath(inv.Platform); name != "" {
		put(name, []byte("sqlite fixture"), false)
	}
	name := map[string]string{"linux": "libstarry_prompt_compiler_ffi.so", "macos": "libstarry_prompt_compiler_ffi.dylib", "windows": "starry_prompt_compiler_ffi.dll"}[inv.Platform]
	lib := put(name, []byte("compiler fixture"), false)
	inv.Compiler = &compilerReceipt{Version: 1, Provenance: "trusted_build_runtime_probe", Path: name, Size: lib.Size, SHA256: lib.SHA256, Revision: strings.Repeat("a", 40), Content: bytesDigest([]byte("source")), Build: "48aa71f432b80f0a", ABI: "1", Schema: "starry-prompt-compiler-ffi-v1"}
	slice := inv
	slice.Files = []programFile{lib}
	put("workspace-compiler-ffi.json", v1JSON(t, slice), false)
	raw := v1JSON(t, inv)
	if err := os.WriteFile(filepath.Join(base, "workspace-programs.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return base, bytesDigest(raw), filepath.Join(base, "components", "v1", "bin", programName("starry-cli"))
}

func v1JSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestV1TwoPartyProgramPackageVerificationAndLaunch(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix launcher test")
	}
	// 1. Clean two-party V1 package.
	base, pin, cliExe := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
	inv, err := verifyProgramPackage(base, pin)
	if err != nil {
		t.Fatalf("valid V1 two-party package rejected: %v", err)
	}
	if !isV1RustHostInventory(inv) {
		t.Fatal("expected isV1RustHostInventory == true")
	}

	// 2. Launch invokes `starry-host-desktop --v1-http-host --workspace-root <root> --listen 127.0.0.1:<port> --vault-mode <mode>`.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARRY_CLI_TEST_MODE", "isolated-mock")
	for _, mode := range []string{"", "os"} {
		t.Setenv("STARRY_VAULT_MODE", mode)
		if _, _, err := hostLaunch(cliExe, root, pin, 0); err == nil {
			t.Fatal("unsafe test launch accepted")
		}
	}
	t.Setenv("STARRY_VAULT_MODE", "locked")
	const expectedVaultMode = "locked"
	var stdout, stderr bytes.Buffer
	var compArgv []string
	launched := 0
	runner := func(_ context.Context, program string, argv []string, _ io.Writer) error {
		launched++
		expectedProgram := filepath.Join(base, "starry-host-desktop")
		expectedArgs := []string{
			"--v1-http-host",
			"--workspace-root", root,
			"--listen", "127.0.0.1:0",
			"--vault-mode", expectedVaultMode,
			"--workspace-id", "ws-default",
		}
		compArgv = argv
		if program != expectedProgram || len(argv) <= len(expectedArgs) || strings.Join(argv[:len(expectedArgs)], " ") != strings.Join(expectedArgs, " ") {
			t.Fatalf("unexpected V1 launch: program=%s argv=%v want=%v", program, argv, expectedArgs)
		}
		if gotRoot := workspaceRootFromArgv(argv); gotRoot != root {
			t.Fatalf("workspaceRootFromArgv returned %q, want %q", gotRoot, root)
		}
		return nil
	}
	code := runDeviceHost(
		context.Background(),
		[]string{"host-start", "--workspace", root, "--programs-sha256", pin},
		&stdout,
		&stderr,
		func() (string, error) { return cliExe, nil },
		runner,
	)
	if code != 0 || launched != 1 {
		t.Fatalf("V1 host-start failed: code=%d launched=%d stderr=%s", code, launched, stderr.String())
	}

	// Every V1 launch must keep both children under Rust Host supervision.
	joinedComp := strings.Join(compArgv, " ")
	if !strings.Contains(joinedComp, "--sidecar-cmd "+filepath.Join(base, "starry-library-host")) ||
		!strings.Contains(joinedComp, "--gateway-cmd "+filepath.Join(base, "starry-dsh-gateway")) {
		t.Fatalf("expected --sidecar-cmd and --gateway-cmd in argv, got %v", compArgv)
	}

	var libraryURL string
	for _, kind := range []string{"sidecar", "gateway"} {
		var child []string
		var url string
		for i := 1; i+1 < len(compArgv); i += 2 {
			switch compArgv[i] {
			case "--" + kind + "-arg":
				child = append(child, compArgv[i+1])
			case "--" + kind + "-url":
				url = compArgv[i+1]
			}
		}
		if len(child) < 8 || child[0] != "--state-dir" || filepath.Dir(child[1]) != root || child[2] != "--port" || child[3] == "0" || url != "http://127.0.0.1:"+child[3] || child[4] != "--workspace-id" || child[5] != "ws-default" || child[7] != sidecarABI {
			t.Fatalf("missing %s supervision arguments", kind)
		}
		if kind == "sidecar" {
			libraryURL = url
		} else if len(child) != 12 || child[8] != "--library-dir" || child[9] != filepath.Join(root, "sidecar-library") || child[10] != "--library-url" || child[11] != libraryURL || url == libraryURL {
			t.Fatal("gateway should verify resource use with the supervised library")
		}
	}
	first, second := hostProcessEnvironment(compArgv), hostProcessEnvironment(compArgv)
	secret := strings.TrimPrefix(first[len(first)-1], "STARRY_SIDECAR_BOOT_SECRET=")
	if len(secret) != 64 || first[len(first)-1] == second[len(second)-1] || strings.Contains(joinedComp, secret) {
		t.Fatal("invalid per-launch companion secret handling")
	}
	// 3. Missing standalone starry-prompt-preview MUST be rejected.
	badBase, badPin, _ := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), true)
	if _, err := verifyProgramPackage(badBase, badPin); err == nil {
		t.Fatal("V1 two-party package missing starry-prompt-preview was accepted")
	}

	// 4. E15 contract_digest mismatch MUST be rejected.
	mismatchComps := testV1EngineComponents()
	mismatchComps["engine"].(map[string]any)["contract_digest"] = strings.Repeat("0", 64)
	mmBase, mmPin, _ := buildTestV1TwoPartyPackage(t, mismatchComps, false)
	if _, err := verifyProgramPackage(mmBase, mmPin); err == nil {
		t.Fatal("V1 package with mismatched contract_digest was accepted")
	}
}

func TestV1HostDiscoverReuseStatusAndStop(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix permissions test")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("requires a sleep program as a live process image")
	}
	live := exec.Command(sleep, "60")
	if err := live.Start(); err != nil {
		t.Fatal(err)
	}
	var stopLiveOnce sync.Once
	stopLive := func() {
		stopLiveOnce.Do(func() {
			if live.Process != nil {
				_ = live.Process.Kill()
			}
			_ = live.Wait()
		})
	}
	defer stopLive()
	image, _, alive, err := localProcessImage(context.Background(), live.Process.Pid)
	if err != nil || !alive || !plainPath(image) {
		t.Fatalf("live process image is not a canonical path: %q %v", image, err)
	}
	makeV1Volume(t, root, "ws-cli-v1")
	if err := registerProgram(root, image); err != nil {
		t.Fatalf("registerProgram failed: %v", err)
	}

	const bearer = "synthetic-cli-v1-test-token-001"
	runtimeDir := filepath.Join(root, "runtime")
	svcPath := filepath.Join(runtimeDir, "local-service.json")
	connPath := filepath.Join(runtimeDir, "local-connection.json")
	stopped := false
	var healthCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/workspace/v1/identity":
			if r.Header.Get("Authorization") != "" {
				t.Errorf("identity probe must not send Authorization")
			}
			_ = json.NewEncoder(w).Encode(workspacehost.V1IdentityResponse{
				NodeID:          "node-v1",
				WorkspaceID:     "ws-cli-v1",
				AuthorityID:     "auth-v1",
				InstanceID:      "inst-cli-v1",
				InstanceEpoch:   1,
				ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
				ContractDigest:  workspacehost.AgentCatalogDigest,
				PromptEstimator: workspacehost.AgentPromptEstimatorID,
			})
		case "/api/workspace/v1/handshake":
			if r.Header.Get("Authorization") != "Bearer "+bearer {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":"unauthorized","message":"bad bearer"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(workspacehost.V1HandshakeResponse{
				ProtocolVersion:       workspacehost.AgentEngineProtocolVersion,
				ContractDigest:        workspacehost.AgentCatalogDigest,
				AvailableCapabilities: []string{"engine.protocol.v1", "resource_guard.seven_dim"},
				PromptEstimator:       workspacehost.AgentPromptEstimatorID,
			})
		case "/api/workspace/v1/gateway/v1/health":
			if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+bearer || r.Header.Get("X-Starry-Contract-Digest") != workspacehost.AgentCatalogDigest {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if healthCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"code":"service_unavailable","retryable":true,"side_effect_uncertain":false}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"ready","assets":{}}`))
		case "/api/workspace/v1/service/stop":
			if r.Header.Get("Authorization") != "Bearer "+bearer {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			stopped = true
			_ = os.Remove(svcPath)
			_ = os.Remove(connPath)
			stopLive()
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
		WorkspaceID:     "ws-cli-v1",
		AuthorityID:     "auth-v1",
		InstanceID:      "inst-cli-v1",
		InstanceEpoch:   1,
		NodeID:          "node-v1",
		PrincipalID:     "local-owner",
		DeviceID:        "local-desktop",
		BearerToken:     bearer,
		ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
		ContractDigest:  workspacehost.AgentCatalogDigest,
		PromptEstimator: workspacehost.AgentPromptEstimatorID,
		PID:             uint32(live.Process.Pid),
		StartedAtMs:     1,
	}
	connBytes, _ := json.Marshal(ticket)
	if err := os.WriteFile(connPath, connBytes, 0600); err != nil {
		t.Fatal(err)
	}
	disc := workspacehost.V1LocalServiceDiscovery{
		SchemaVersion:   1,
		Origin:          srv.URL,
		WsOrigin:        "ws://127.0.0.1:0",
		WorkspaceID:     "ws-cli-v1",
		AuthorityID:     "auth-v1",
		InstanceID:      "inst-cli-v1",
		InstanceEpoch:   1,
		NodeID:          "node-v1",
		ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
		ContractDigest:  workspacehost.AgentCatalogDigest,
		PromptEstimator: workspacehost.AgentPromptEstimatorID,
		PID:             uint32(live.Process.Pid),
		StartedAtMs:     1,
	}
	svcBytes, _ := json.Marshal(disc)
	if err := os.WriteFile(svcPath, svcBytes, 0644); err != nil {
		t.Fatal(err)
	}

	// 1. host-discover succeeds and NEVER discloses bearer_token.
	var out, stderr bytes.Buffer
	code := runDeviceHost(
		context.Background(),
		[]string{"host-discover", "--workspace", root},
		&out,
		&stderr,
		os.Executable,
		detachedHost,
	)
	if code != 0 {
		t.Fatalf("host-discover failed: %d %s", code, stderr.String())
	}
	if strings.Contains(out.String()+stderr.String(), bearer) {
		t.Fatal("host-discover leaked bearer_token")
	}
	var discovered map[string]any
	if err := json.Unmarshal(out.Bytes(), &discovered); err != nil ||
		discovered["status"] != "identity_verified" ||
		discovered["workspace_id"] != "ws-cli-v1" ||
		discovered["protocol_version"] != float64(workspacehost.AgentEngineProtocolVersion) ||
		discovered["contract_digest"] != workspacehost.AgentCatalogDigest ||
		discovered["components_sha256"] != workspacehost.AgentCatalogDigest {
		t.Fatalf("unexpected discover payload: %s", out.String())
	}

	// Explicit selections must be verified even when discovery succeeded.
	for _, selection := range [][]string{
		{"--programs-sha256", strings.Repeat("0", 64)},
		{"--program-directory", filepath.Join(t.TempDir(), "missing")},
	} {
		out.Reset()
		stderr.Reset()
		args := append([]string{"host-start", "--workspace", root}, selection...)
		if runDeviceHost(context.Background(), args, &out, &stderr, os.Executable, detachedHost) == 0 {
			t.Fatal("reused a Host despite an invalid program selection")
		}
	}
	// 2. host-start reuses the running V1 Host without launching a second process.
	out.Reset()
	stderr.Reset()
	spawnCalls := 0
	code = runDeviceHost(
		context.Background(),
		[]string{"host-start", "--workspace", root},
		&out,
		&stderr,
		os.Executable,
		func(context.Context, string, []string, io.Writer) error {
			spawnCalls++
			return nil
		},
	)
	if code != 0 || spawnCalls != 0 || healthCalls.Load() != 2 || !strings.Contains(out.String(), `"status":"reused"`) {
		t.Fatalf("expected reuse, got code=%d spawnCalls=%d out=%s err=%s", code, spawnCalls, out.String(), stderr.String())
	}

	// 3. host-status defaults to V1 (and preserves explicit --v1 / --v1=true) without auth,
	//    and rejects workspace mismatches, --v1=false, and unknown legacy flags.
	for _, statusArgs := range [][]string{
		{
			"host-status",
			"--origin", srv.URL,
			"--workspace", "ws-cli-v1",
			"--instance", "inst-cli-v1",
			"--components", workspacehost.AgentCatalogDigest,
		},
		{
			"host-status", "--v1",
			"--origin", srv.URL,
			"--workspace", "ws-cli-v1",
			"--instance", "inst-cli-v1",
			"--components", workspacehost.AgentCatalogDigest,
		},
		{
			"host-status", "--v1=true",
			"--origin", srv.URL,
			"--workspace", "ws-cli-v1",
			"--instance", "inst-cli-v1",
			"--components", workspacehost.AgentCatalogDigest,
		},
	} {
		out.Reset()
		stderr.Reset()
		code = runDeviceHost(
			context.Background(),
			statusArgs,
			&out,
			&stderr,
			os.Executable,
			detachedHost,
		)
		if code != 0 {
			t.Fatalf("host-status (%v) failed: %d %s %s", statusArgs, code, out.String(), stderr.String())
		}
		if strings.Contains(out.String()+stderr.String(), bearer) {
			t.Fatalf("host-status (%v) leaked bearer_token", statusArgs)
		}
		var statusPayload map[string]any
		if err := json.Unmarshal(out.Bytes(), &statusPayload); err != nil ||
			statusPayload["status"] != "identity_verified" ||
			statusPayload["origin"] != srv.URL ||
			statusPayload["workspace_id"] != "ws-cli-v1" ||
			statusPayload["instance_id"] != "inst-cli-v1" ||
			statusPayload["authority_id"] != "auth-v1" ||
			statusPayload["node_id"] != "node-v1" ||
			statusPayload["protocol_version"] != float64(workspacehost.AgentEngineProtocolVersion) ||
			statusPayload["contract_digest"] != workspacehost.AgentCatalogDigest ||
			statusPayload["components_sha256"] != workspacehost.AgentCatalogDigest ||
			statusPayload["prompt_estimator"] != workspacehost.AgentPromptEstimatorID {
			t.Fatalf("unexpected host-status (%v) payload: %s", statusArgs, out.String())
		}
	}
	for _, badArgs := range [][]string{
		{
			"host-status",
			"--origin", srv.URL,
			"--workspace", "wrong-ws",
			"--instance", "inst-cli-v1",
			"--components", workspacehost.AgentCatalogDigest,
		},
		{
			"host-status", "--v1=false",
			"--origin", srv.URL,
			"--workspace", "ws-cli-v1",
			"--instance", "inst-cli-v1",
			"--components", workspacehost.AgentCatalogDigest,
		},
		{
			"host-status", "--legacy",
			"--origin", srv.URL,
			"--workspace", "ws-cli-v1",
			"--instance", "inst-cli-v1",
			"--components", workspacehost.AgentCatalogDigest,
		},
	} {
		out.Reset()
		stderr.Reset()
		if bad := runDeviceHost(
			context.Background(),
			badArgs,
			&out,
			&stderr,
			os.Executable,
			detachedHost,
		); bad == 0 {
			t.Fatalf("host-status (%v) unexpectedly succeeded", badArgs)
		}
	}

	// 4. Negative check: insecure 0644 local-connection.json MUST fail closed.
	if err := os.Chmod(connPath, 0644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	stderr.Reset()
	if bad := runDeviceHost(
		context.Background(),
		[]string{"host-discover", "--workspace", root},
		&out,
		&stderr,
		os.Executable,
		detachedHost,
	); bad == 0 {
		t.Fatal("insecure 0644 local-connection.json was accepted")
	}
	if err := os.Chmod(connPath, 0600); err != nil {
		t.Fatal(err)
	}

	// Never reuse or stop a healthy Host for a different on-disk volume.
	selected := filepath.Join(root, "workspaces", "ws-cli-v1")
	wrong := filepath.Join(root, "workspaces", "wrong")
	if err := os.Rename(selected, wrong); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"host-start", "host-restart", "host-upgrade", "host-discover"} {
		if code := runDeviceHost(t.Context(), []string{op, "--workspace", root}, io.Discard, io.Discard, os.Executable, detachedHost); code == 0 || stopped {
			t.Fatalf("%s accepted a mismatched volume", op)
		}
	}
	if err := os.Rename(wrong, selected); err != nil {
		t.Fatal(err)
	}
	// 5. host-stop sends P0 stop via V1HostClient and waits for cleanup.
	out.Reset()
	stderr.Reset()
	code = runDeviceHost(
		context.Background(),
		[]string{"host-stop", "--workspace", root},
		&out,
		&stderr,
		os.Executable,
		detachedHost,
	)
	if code != 0 || !stopped || !strings.Contains(out.String(), `"status":"stopped"`) {
		t.Fatalf("V1 host-stop failed: code=%d stopped=%t out=%s err=%s", code, stopped, out.String(), stderr.String())
	}
}

func TestV1GatewayReadinessFailsClosed(t *testing.T) {
	for _, status := range []int{200, 401, 403, 409, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var count atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				count.Add(1)
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"code":"service_unavailable","retryable":true,"side_effect_uncertain":false,"message":"sensitive","status":"ready","apiVersion":"2"}`))
			}))
			defer srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			owner := &localServiceRecord{V1: true, V1Ticket: &workspacehost.V1LocalConnectionTicket{Origin: srv.URL, BearerToken: "synthetic"}}
			if err := waitForGateway(ctx, owner); err == nil || strings.Contains(err.Error(), "sensitive") {
				t.Fatal("accepted invalid Gateway health or exposed raw body")
			}
			if status == 503 && ctx.Err() == nil || status != 503 && count.Load() != 1 {
				t.Fatal("incorrect retry boundary", count.Load())
			}
		})
	}
}

func TestV1ForegroundStartIdentityVerification(t *testing.T) {
	valid := fmt.Sprintf(
		`{"status":"ready","origin":"http://127.0.0.1:41234","ws_origin":"ws://127.0.0.1:41234","workspace_id":"ws-1","authority_id":"a-1","instance_id":"i-1","instance_epoch":1,"protocol_version":%d,"contract_digest":%q}`+"\n",
		workspacehost.AgentEngineProtocolVersion,
		workspacehost.AgentCatalogDigest,
	)
	var out bytes.Buffer
	if err := readStartIdentity(strings.NewReader(valid), &out); err != nil {
		t.Fatalf("valid V1 startup identity rejected: %v", err)
	}
	var got map[string]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil ||
		got["status"] != "started" ||
		got["components_sha256"] != workspacehost.AgentCatalogDigest ||
		got["workspace_id"] != "ws-1" {
		t.Fatalf("unexpected V1 startup projection: %s", out.String())
	}

	// Reject leaked bearer_token, mismatched digest, and non-loopback origin.
	badDigest := fmt.Sprintf("%x", sha256.Sum256([]byte("wrong")))
	for _, bad := range []string{
		strings.Replace(valid, `"status":"ready"`, `"status":"ready","bearer_token":"leak"`, 1),
		strings.Replace(valid, workspacehost.AgentCatalogDigest, badDigest, 1),
		strings.Replace(valid, "127.0.0.1", "example.com", 1),
	} {
		out.Reset()
		if err := readStartIdentity(strings.NewReader(bad), &out); err == nil || out.Len() != 0 {
			t.Fatalf("unsafe V1 startup line accepted: %s", bad)
		}
	}
}

func TestV1ReconcileAndDiagnosticsCLICommandsAndDiscoveryHardening(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix permissions test")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(root, "runtime")
	if err := os.MkdirAll(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}

	livePID := os.Getpid()
	liveImage, _, alive, err := localProcessImage(context.Background(), livePID)
	if err != nil || !alive || !plainPath(liveImage) {
		t.Fatalf("live process image unavailable: %q %v", liveImage, err)
	}
	makeV1Volume(t, root, "ws-rec-1")
	if err := registerProgram(root, liveImage); err != nil {
		t.Fatalf("registerProgram failed: %v", err)
	}

	const bearer = "synthetic-reconcile-cli-token"
	returnBadRedline := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+bearer {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"unauthorized","message":"missing bearer"}`))
			return
		}
		if r.Header.Get("X-Starry-Protocol-Version") != fmt.Sprintf("%d", workspacehost.AgentEngineProtocolVersion) ||
			r.Header.Get("X-Starry-Contract-Digest") != workspacehost.AgentCatalogDigest {
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = w.Write([]byte(`{"code":"component_mismatch","message":"missing E15 headers"}`))
			return
		}
		switch {
		case r.URL.Path == "/api/workspace/v1/handshake":
			_ = json.NewEncoder(w).Encode(workspacehost.V1HandshakeResponse{
				ProtocolVersion:       workspacehost.AgentEngineProtocolVersion,
				ContractDigest:        workspacehost.AgentCatalogDigest,
				AvailableCapabilities: []string{"engine.protocol.v1", "resource_guard.seven_dim"},
				PromptEstimator:       workspacehost.AgentPromptEstimatorID,
			})
		case r.URL.Path == "/api/workspace/v1/agent/diagnostics":
			_ = json.NewEncoder(w).Encode(map[string]any{"engine_resource_guard_active": true})
		case r.URL.Path == "/api/workspace/v1/chat/admissions/reconcile":
			var ids map[string]string
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&ids) != nil || len(ids) != 5 ||
				ids["operation_kind"] != "chat.compact" || ids["operation_id"] != "compact-1" || ids["workspace_id"] != "ws-rec-1" ||
				ids["audit_id"] != "audit-compact" || ids["reason"] != "private-reason" {
				t.Error("bad compact audit")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workspace_id": "ws-rec-1", "operation_kind": "chat.compact", "operation_id": "compact-1",
				"state": "unknown_outcome", "side_effect_uncertain": true, "re_dispatched": false,
				"result": map[string]any{"manual_review": map[string]any{"actor": "local-owner", "audit_id": "audit-compact", "reason": "private-reason", "re_dispatched": false}},
			})
		case r.URL.Path == "/api/workspace/v1/chat/admissions/recover":
			var ids map[string]string
			if json.NewDecoder(r.Body).Decode(&ids) != nil {
				t.Error("bad admission lookup")
				return
			}
			if ids["operation_kind"] == "chat.compact" {
				if len(ids) != 3 || ids["operation_id"] != "compact-1" || ids["workspace_id"] != "ws-rec-1" {
					t.Error("bad compact scope")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"workspace_id": "ws-rec-1", "operation_kind": "chat.compact", "operation_id": "compact-1",
					"state": "unknown_outcome", "disposition": "replay", "re_dispatched": false,
					"result": "private-summary",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workspace_id":  "ws-rec-1",
				"operation_id":  "op-rec-1",
				"run_id":        "run-42",
				"state":         "succeeded",
				"disposition":   "replay",
				"re_dispatched": false,
			})
		case strings.HasPrefix(r.URL.Path, "/api/workspace/v1/runs/") && strings.HasSuffix(r.URL.Path, "/reconcile"):
			_ = json.NewEncoder(w).Encode(workspacehost.V1ReconcileResult{
				ReDispatched:     returnBadRedline,
				NewStateRevision: 2,
				AuditID:          "audit-run-1",
			})
		case strings.HasPrefix(r.URL.Path, "/api/workspace/v1/operations/") && strings.HasSuffix(r.URL.Path, "/reconcile"):
			_ = json.NewEncoder(w).Encode(workspacehost.V1ReconcileResult{
				ReDispatched:     returnBadRedline,
				ConflictUnlocked: true,
				NewStateRevision: 3,
				AuditID:          "audit-op-1",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ticket := workspacehost.V1LocalConnectionTicket{
		SchemaVersion:   1,
		Origin:          srv.URL,
		WsOrigin:        "ws://127.0.0.1:0",
		WorkspaceID:     "ws-rec-1",
		AuthorityID:     "auth-rec-1",
		InstanceID:      "inst-rec-1",
		InstanceEpoch:   1,
		NodeID:          "node-rec-1",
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
		WorkspaceID:     "ws-rec-1",
		AuthorityID:     "auth-rec-1",
		InstanceID:      "inst-rec-1",
		InstanceEpoch:   1,
		NodeID:          "node-rec-1",
		ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
		ContractDigest:  workspacehost.AgentCatalogDigest,
		PromptEstimator: workspacehost.AgentPromptEstimatorID,
		PID:             uint32(livePID),
		StartedAtMs:     1,
	}
	cb, _ := json.Marshal(ticket)
	sb, _ := json.Marshal(disc)
	if err := os.WriteFile(filepath.Join(runtimeDir, "local-connection.json"), cb, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "local-service.json"), sb, 0644); err != nil {
		t.Fatal(err)
	}

	for _, field := range []string{"workspace_id", "pid", "instance_id", "protocol_version", "prompt_estimator", "schema_version", "contract_digest", "origin"} {
		t.Run("ticket-"+field, func(t *testing.T) {
			var fields map[string]any
			if err := json.Unmarshal(cb, &fields); err != nil {
				t.Fatal(err)
			}
			switch v := fields[field].(type) {
			case float64:
				fields[field] = v + 1
			case string:
				fields[field] = v + "-wrong"
			default:
				t.Fatal("missing ticket field")
			}
			path := filepath.Join(runtimeDir, "local-connection.json")
			if err := os.WriteFile(path, v1JSON(t, fields), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := workspacehost.DiscoverV1LocalHost(root); err == nil {
				t.Fatal("mismatched ticket accepted")
			}
			if err := os.WriteFile(path, cb, 0600); err != nil {
				t.Fatal(err)
			}
		})
	}
	// 1. diagnostics, recover-admission, reconcile-run, and reconcile-operation succeed with strict E15 headers.
	var out, errOut bytes.Buffer
	if code := runDevice(context.Background(), []string{"diagnostics", "--workspace", root}, &out, &errOut); code != 0 {
		t.Fatalf("diagnostics failed: %d %s", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := runDevice(context.Background(), []string{
		"recover-admission", "--workspace", root,
		"--operation-id", "op-rec-1",
	}, &out, &errOut); code != 0 || !strings.Contains(out.String(), `"operation_id":"op-rec-1"`) {
		t.Fatalf("recover-admission failed: %d out=%s err=%s", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := runDevice(context.Background(), []string{
		"recover-admission", "--workspace", root, "--operation-kind", "chat.compact", "--operation-id", "compact-1",
	}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "unknown_outcome") || strings.Contains(out.String(), "private-summary") {
		t.Fatalf("compact lookup failed: %d %s %s", code, out.String(), errOut.String())
	}
	for i := 0; i < 2; i++ {
		out.Reset()
		errOut.Reset()
		if code := runDevice(context.Background(), []string{
			"reconcile-compaction", "--workspace", root, "--operation-id", "compact-1", "--audit-id", "audit-compact", "--fact-summary", "private-reason",
		}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "unknown_outcome") || !strings.Contains(out.String(), `"re_dispatched":false`) || strings.Contains(out.String(), "private-reason") {
			t.Fatalf("compact review failed: %d %s %s", code, out.String(), errOut.String())
		}
	}
	out.Reset()
	errOut.Reset()
	if code := runDevice(context.Background(), []string{
		"reconcile-run", "--workspace", root,
		"--workspace-id", "ws-rec-1",
		"--run-id", "run-42",
		"--expected-revision", "1",
		"--target-status", "interrupted",
		"--fact-summary", "operator confirmed interrupted",
		"--audit-id", "audit-run-1",
	}, &out, &errOut); code != 0 || !strings.Contains(out.String(), `"audit_id":"audit-run-1"`) {
		t.Fatalf("reconcile-run failed: %d out=%s err=%s", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := runDevice(context.Background(), []string{
		"reconcile-operation", "--workspace", root,
		"--workspace-id", "ws-rec-1",
		"--authority-id", "auth-rec-1",
		"--run-id", "run-42",
		"--call-id", "call-1",
		"--step-key", "step-1",
		"--expected-revision", "2",
		"--action", "record_fact",
		"--outcome-class", "confirmed_failed_no_effect",
		"--fact-summary", "operator confirmed not applied",
		"--unlock-conflict-lock",
		"--audit-id", "audit-op-1",
	}, &out, &errOut); code != 0 || !strings.Contains(out.String(), `"audit_id":"audit-op-1"`) {
		t.Fatalf("reconcile-operation failed: %d out=%s err=%s", code, out.String(), errOut.String())
	}
	// Invalid reconcile enums MUST be rejected client-side (`B3-04.c`).
	out.Reset()
	errOut.Reset()
	if code := runDevice(context.Background(), []string{
		"reconcile-operation", "--workspace", root,
		"--authority-id", "auth-rec-1",
		"--run-id", "run-42",
		"--call-id", "call-1",
		"--step-key", "step-1",
		"--expected-revision", "2",
		"--action", "confirm_not_applied",
		"--outcome-class", "effect_not_applied",
		"--fact-summary", "invalid enum must fail",
	}, &out, &errOut); code == 0 {
		t.Fatal("reconcile-operation accepted illegal non-contract enum")
	}

	// 2. Redline violation (re_dispatched=true) MUST be rejected by CLI.
	returnBadRedline = true
	out.Reset()
	errOut.Reset()
	if code := runDevice(context.Background(), []string{
		"reconcile-run", "--workspace", root,
		"--run-id", "run-42",
		"--expected-revision", "1",
		"--target-status", "failed",
		"--fact-summary", "bad redline",
	}, &out, &errOut); code == 0 {
		t.Fatal("reconcile-run accepted re_dispatched=true")
	}

	// 3. GUI-initialized V1 workspace layout (sidecar-library, dsh-gateway, node.db, workspaces)
	//    is accepted by V1 preflight without requiring local-bootstrap.json (`S1-M-324`).
	guiRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(guiRoot, 0700)
	_ = os.MkdirAll(filepath.Join(guiRoot, "sidecar-library"), 0700)
	_ = os.MkdirAll(filepath.Join(guiRoot, "dsh-gateway"), 0700)
	_ = os.MkdirAll(filepath.Join(guiRoot, "workspaces"), 0700)
	_ = os.MkdirAll(filepath.Join(guiRoot, "runtime"), 0700)
	_ = os.WriteFile(filepath.Join(guiRoot, "node.db"), []byte("sqlite"), 0600)
	// The release Host keeps this writer lock file after a clean shutdown.
	if err := os.WriteFile(filepath.Join(guiRoot, "node.db.writer.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := v1WorkspaceID(guiRoot); err == nil {
		t.Fatal("empty volume list accepted")
	}
	makeV1Volume(t, guiRoot, "ws-gui")
	if id, err := v1WorkspaceID(guiRoot); err != nil || id != "ws-gui" {
		t.Fatal("GUI-initialized V1 workspace rejected")
	}

	// 4. Stale dead-PID local-service.json allows relaunch instead of returning host_incompatible (`S1-M-324`).
	staleSvc := disc
	staleSvc.PID = 99999999
	staleSvc.SchemaVersion = 1
	staleSvc.ProtocolVersion++ // obsolete protocol must not veto a cold relaunch
	staleBytes, _ := json.Marshal(staleSvc)
	_ = os.WriteFile(filepath.Join(guiRoot, "runtime", "local-service.json"), staleBytes, 0644)
	if _, rec, derr := discoverLocalService(context.Background(), guiRoot); derr != nil || rec != nil {
		t.Fatalf("expected dead-PID stale discovery to return (nil, nil), got rec=%v err=%v", rec, derr)
	}
}

func TestV1RealDesktopHostStartDiscoverDiagnosticsReconcileStop(t *testing.T) {
	hostBin := os.Getenv("STARRY_TEST_V1_HOST_BIN")
	if hostBin == "" {
		t.Skip("STARRY_TEST_V1_HOST_BIN not set")
	}
	if err := deviceTestIsolation(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(hostBin); err != nil {
		t.Fatalf("STARRY_TEST_V1_HOST_BIN unreadable: %v", err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	cmd, err := isolatedDeviceCommand(context.Background(), root, hostBin,
		"--v1-http-host",
		"--workspace-root", root,
		"--workspace-id", "ws-go-real-e2e",
		"--listen", "127.0.0.1:0", "--vault-mode", "locked",
	)
	if err != nil {
		t.Fatal(err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start real starry-host-desktop: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	var readyOut bytes.Buffer
	if err := readStartIdentity(stdoutPipe, &readyOut); err != nil {
		t.Fatalf("real starry-host-desktop startup identity invalid: %v", err)
	}
	if image, _, alive, imgErr := localProcessImage(context.Background(), cmd.Process.Pid); imgErr != nil || !alive {
		t.Fatalf("real starry-host-desktop process image unavailable: %q %v", image, imgErr)
	} else if regErr := registerProgram(root, image); regErr != nil {
		t.Fatalf("register real starry-host-desktop failed: %v", regErr)
	}

	ticket, err := workspacehost.DiscoverV1LocalHost(root)
	if err != nil {
		t.Fatalf("DiscoverV1LocalHost against real Rust Host failed: %v", err)
	}
	if ticket.WorkspaceID != "ws-go-real-e2e" {
		t.Fatalf("unexpected workspace_id %q", ticket.WorkspaceID)
	}

	var out, errOut bytes.Buffer
	if code := runDevice(context.Background(), []string{"diagnostics", "--workspace", root}, &out, &errOut); code != 0 {
		t.Fatalf("CLI diagnostics against real Rust Host failed: code=%d err=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"engine_resource_guard_active":true`) {
		t.Fatalf("unexpected real diagnostics output: %s", out.String())
	}

	// Verify reconcile-run reaches real Rust Host with E15 headers (missing run -> 404 not_found, proving auth + E15 + route wiring).
	out.Reset()
	errOut.Reset()
	code := runDevice(context.Background(), []string{
		"reconcile-run", "--workspace", root,
		"--run-id", "run-nonexistent-go-e2e",
		"--expected-revision", "1",
		"--target-status", "interrupted",
		"--fact-summary", "probe real host",
	}, &out, &errOut)
	if code == 0 || !strings.Contains(errOut.String(), "404") {
		t.Fatalf("expected 404 from real Rust Host reconcile-run on missing run, got code=%d out=%s err=%s", code, out.String(), errOut.String())
	}

	client, err := workspacehost.NewV1HostClient(ticket)
	if err != nil {
		t.Fatal(err)
	}
	_ = client.Stop(context.Background())
	_ = cmd.Wait()
}

func TestV1IncompleteInventoryCannotActivateOrLaunch(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("native protected process path")
	}
	base, pin, cli := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
	dest, err := managedProgramRoot(filepath.Join(t.TempDir(), "programs"))
	if err != nil {
		t.Fatal(err)
	}
	active, err := installProgramPackage(context.Background(), base, pin, dest, true)
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(base, "workspace-programs.json")
	original, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, test := range []string{
		"starry-host-desktop", "starry-library-host", "starry-dsh-gateway",
		"starry-cli", "starry-format-host", "starry-forge", "starry-prompt-preview",
		"pair", "compiler", "both", "agent", "agent-release", "component-sha",
		"missing-notice", "engine-and-legacy", "sqlite", "skill",
	} {
		t.Run(test, func(t *testing.T) {
			var inv programInventory
			if err := json.Unmarshal(original, &inv); err != nil {
				t.Fatal(err)
			}
			drop := map[string]bool{}
			switch test {
			case "starry-host-desktop", "starry-library-host", "starry-dsh-gateway":
				drop[programName(test)] = true
			case "starry-cli", "starry-format-host", "starry-forge", "starry-prompt-preview":
				drop["components/"+inv.Release+"/bin/"+programName(test)] = true
			case "agent":
				drop["agent-components.json"] = true
			case "skill":
				drop["skills/sample/SKILL.md"] = true
			case "missing-notice":
				drop[programName("starry-library-host")+".NOTICES"] = true
			case "engine-and-legacy":
				inv.Components["data"] = testLibraryComponents()["data"]
			case "sqlite":
				if name := sqliteProgramPath(inv.Platform); name != "" {
					drop[name] = true
				} else {
					inv.Components["rust"].(map[string]any)["bundled_sqlite"] = false
				}
			case "agent-release", "component-sha":
				path := filepath.Join(base, "agent-components.json")
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var agent agentInventory
				if err := json.Unmarshal(raw, &agent); err != nil {
					t.Fatal(err)
				}
				if test == "agent-release" {
					agent.Release = "stale"
				} else {
					agent.Files[0].SHA256 = strings.Repeat("0", 64)
				}
				data := v1JSON(t, agent)
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.WriteFile(path, raw, 0600); err != nil {
						t.Error(err)
					}
				})
				for i, row := range inv.Files {
					if row.Path == "agent-components.json" {
						inv.Files[i].SHA256 = bytesDigest(data)
						inv.Files[i].Size = int64(len(data))
					}
				}
			}
			if test == "pair" || test == "both" {
				drop[programName("starry-library-host")] = true
				drop[programName("starry-dsh-gateway")] = true
			}
			if test == "compiler" || test == "both" {
				drop[inv.Compiler.Path] = true
				drop["workspace-compiler-ffi.json"] = true
				inv.Compiler = nil
			}
			var kept []programFile
			for _, row := range inv.Files {
				if !drop[row.Path] {
					kept = append(kept, row)
					continue
				}
				path := filepath.Join(base, row.Path)
				saved := filepath.Join(t.TempDir(), filepath.Base(path))
				if err := os.Rename(path, saved); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Rename(saved, path); err != nil {
						t.Error(err)
					}
				})
			}
			inv.Files = kept
			data := v1JSON(t, inv)
			if err := os.WriteFile(manifest, data, 0600); err != nil {
				t.Fatal(err)
			}
			digest := bytesDigest(data)
			if _, err := installProgramPackage(context.Background(), base, digest, dest, true); err == nil {
				t.Fatal("incomplete release activated")
			}
			if _, err := os.Stat(filepath.Join(dest, digest)); !os.IsNotExist(err) {
				t.Fatal("invalid release published")
			}
			if after, err := activeProgramPackage(dest); err != nil || after != active {
				t.Fatalf("active package changed: %v", err)
			}
			if _, _, err := hostLaunch(cli, root, digest, 0); err == nil {
				t.Fatal("incomplete release launched")
			}
		})
	}
}

func TestV1SQLiteIsRequiredForDartCompanions(t *testing.T) {
	for platform, name := range map[string]string{"linux": "lib/libsqlite3.so", "windows": "sqlite3.dll"} {
		for _, row := range []programFile{{}, {Path: name, Size: 2, Executable: true}} {
			if verifySQLiteProgram(platform, map[string]programFile{name: row}) == nil {
				t.Errorf("%s accepted invalid SQLite", platform)
			}
		}
		if err := verifySQLiteProgram(platform, map[string]programFile{name: {Path: name, Size: 1}}); err != nil {
			t.Error(err)
		}
	}
	if err := verifySQLiteProgram("macos", nil); err != nil {
		t.Error(err)
	}
}

func TestV1RefusesImplicitLegacyUpgrade(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix launcher test")
	}
	_, pin, exe := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
	for _, version := range []int{1, 2} {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(root, "runtime"), 0700); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(root, "runtime", "layout-v1.json")
		data := v1JSON(t, map[string]any{"storage_mode": "host", "status": "committed", "layout_version": version})
		if err := os.WriteFile(marker, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := hostLaunch(exe, root, pin, 0); err == nil || !strings.Contains(err.Error(), "V1 cannot open a legacy Host layout") {
			t.Fatalf("committed layout %d: %v", version, err)
		}
		if after, err := os.ReadFile(marker); err != nil || !bytes.Equal(after, data) {
			t.Fatal("legacy marker changed")
		}
	}
}

func TestWaitForStoppedV1HostHandlesUnlinkRaceAndDetectsOwnerChange(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix permissions test")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	runtimeDir := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	svcPath := filepath.Join(runtimeDir, "local-service.json")

	writeDisc := func(inst string, pid uint32) {
		t.Helper()
		disc := workspacehost.V1LocalServiceDiscovery{
			SchemaVersion:   1,
			Origin:          "http://127.0.0.1:41234",
			WsOrigin:        "ws://127.0.0.1:41234",
			WorkspaceID:     "ws-stop-test",
			AuthorityID:     "auth-stop-test",
			InstanceID:      inst,
			InstanceEpoch:   1,
			NodeID:          "node-stop-test",
			ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
			ContractDigest:  workspacehost.AgentCatalogDigest,
			PromptEstimator: workspacehost.AgentPromptEstimatorID,
			PID:             pid,
			StartedAtMs:     1,
		}
		if err := writePrivateJSON(svcPath, disc); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("concurrent-unlink-during-shutdown", func(t *testing.T) {
		for i := range 40 {
			writeDisc("inst-original", 0)
			removed := make(chan struct{})
			go func(delay time.Duration) {
				defer close(removed)
				if delay > 0 {
					time.Sleep(delay)
				}
				_ = os.Remove(svcPath)
			}(time.Duration(i%7) * 200 * time.Microsecond)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			err := waitForStoppedV1Host(ctx, root, "inst-original", 0)
			cancel()
			<-removed
			if err != nil {
				t.Fatalf("iteration %d: unexpected error during normal unlink: %v", i, err)
			}
		}
	})

	t.Run("instance-change-detected", func(t *testing.T) {
		writeDisc("inst-new-owner", 0)
		defer os.Remove(svcPath)
		err := waitForStoppedV1Host(context.Background(), root, "inst-original", 0)
		if err == nil || !strings.Contains(err.Error(), "Host changed during shutdown") {
			t.Fatalf("expected owner change error, got %v", err)
		}
	})

	t.Run("pid-change-detected", func(t *testing.T) {
		writeDisc("inst-original", 22222)
		defer os.Remove(svcPath)
		err := waitForStoppedV1Host(context.Background(), root, "inst-original", 11111)
		if err == nil || !strings.Contains(err.Error(), "Host changed during shutdown") {
			t.Fatalf("expected PID change error, got %v", err)
		}
	})

	t.Run("symlink-tamper-detected", func(t *testing.T) {
		target := filepath.Join(t.TempDir(), "other.json")
		if err := os.WriteFile(target, []byte(`{"instance_id":"inst-original"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, svcPath); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(svcPath)
		err := waitForStoppedV1Host(context.Background(), root, "inst-original", 0)
		if err == nil || !strings.Contains(err.Error(), "Host changed during shutdown") {
			t.Fatalf("expected symlink tamper error, got %v", err)
		}
	})

	t.Run("corrupt-json-detected", func(t *testing.T) {
		if err := os.WriteFile(svcPath, []byte("{corrupt"), 0600); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(svcPath)
		err := waitForStoppedV1Host(context.Background(), root, "inst-original", 0)
		if err == nil || !strings.Contains(err.Error(), "Host changed during shutdown") {
			t.Fatalf("expected corrupt JSON error, got %v", err)
		}
	})

	t.Run("legacy-concurrent-unlink-and-generation-change", func(t *testing.T) {
		for i := range 20 {
			if err := writePrivateJSON(svcPath, localServiceRecord{Generation: "gen-1"}); err != nil {
				t.Fatal(err)
			}
			removed := make(chan struct{})
			go func(delay time.Duration) {
				defer close(removed)
				if delay > 0 {
					time.Sleep(delay)
				}
				_ = os.Remove(svcPath)
			}(time.Duration(i%5) * 200 * time.Microsecond)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			err := waitForStoppedHost(ctx, root, "gen-1")
			cancel()
			<-removed
			if err != nil {
				t.Fatalf("legacy iteration %d: unexpected error during normal unlink: %v", i, err)
			}
		}
		if err := writePrivateJSON(svcPath, localServiceRecord{Generation: "gen-2"}); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(svcPath)
		err := waitForStoppedHost(context.Background(), root, "gen-1")
		if err == nil || !strings.Contains(err.Error(), "Host changed during shutdown") {
			t.Fatalf("expected legacy generation change error, got %v", err)
		}
	})
}

func TestV1ControlEntrypointsEnforceUnifiedProcessTrust(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix permissions test")
	}

	livePID := os.Getpid()
	liveImage, _, alive, err := localProcessImage(context.Background(), livePID)
	if err != nil || !alive || !plainPath(liveImage) {
		t.Fatalf("live process image unavailable: %q %v", liveImage, err)
	}

	const bearer = "synthetic-v1-control-trust-token"
	var httpHits atomic.Int32
	var controlHits atomic.Int32
	var handshakeCaps []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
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
				AvailableCapabilities: handshakeCaps,
				PromptEstimator:       workspacehost.AgentPromptEstimatorID,
			})
		case "/api/workspace/v1/agent/diagnostics":
			controlHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"engine_resource_guard_active": true})
		case "/api/workspace/v1/chat/admissions/recover":
			controlHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workspace_id":  "ws-trust-1",
				"operation_id":  "op-trust-1",
				"run_id":        "run-trust-1",
				"state":         "succeeded",
				"disposition":   "replay",
				"re_dispatched": false,
			})
		case "/api/workspace/v1/runs/run-trust-1/reconcile":
			controlHits.Add(1)
			_ = json.NewEncoder(w).Encode(workspacehost.V1ReconcileResult{
				ReDispatched:     false,
				NewStateRevision: 2,
				AuditID:          "audit-trust-run",
			})
		case "/api/workspace/v1/operations/auth-trust-1/run-trust-1/call-1/step-1/reconcile":
			controlHits.Add(1)
			_ = json.NewEncoder(w).Encode(workspacehost.V1ReconcileResult{
				ReDispatched:     false,
				ConflictUnlocked: true,
				NewStateRevision: 3,
				AuditID:          "audit-trust-op",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	controlCmds := func(wsRoot string) [][]string {
		return [][]string{
			{"diagnostics", "--workspace", wsRoot},
			{"recover-admission", "--workspace", wsRoot, "--operation-id", "op-trust-1"},
			{
				"reconcile-run", "--workspace", wsRoot,
				"--run-id", "run-trust-1",
				"--expected-revision", "1",
				"--target-status", "interrupted",
				"--fact-summary", "verified",
			},
			{
				"reconcile-operation", "--workspace", wsRoot,
				"--authority-id", "auth-trust-1",
				"--run-id", "run-trust-1",
				"--call-id", "call-1",
				"--step-key", "step-1",
				"--expected-revision", "2",
				"--action", "record_fact",
				"--outcome-class", "confirmed_failed_no_effect",
				"--fact-summary", "verified",
			},
		}
	}

	writeDiscovery := func(t *testing.T, wsRoot string, pid uint32, wsID string) {
		t.Helper()
		runtimeDir := filepath.Join(wsRoot, "runtime")
		if err := os.MkdirAll(runtimeDir, 0700); err != nil {
			t.Fatal(err)
		}
		ticket := workspacehost.V1LocalConnectionTicket{
			SchemaVersion:   1,
			Origin:          srv.URL,
			WsOrigin:        "ws://127.0.0.1:0",
			WorkspaceID:     wsID,
			AuthorityID:     "auth-trust-1",
			InstanceID:      "inst-trust-1",
			InstanceEpoch:   1,
			NodeID:          "node-trust-1",
			PrincipalID:     "local-owner",
			DeviceID:        "local-desktop",
			BearerToken:     bearer,
			ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
			ContractDigest:  workspacehost.AgentCatalogDigest,
			PromptEstimator: workspacehost.AgentPromptEstimatorID,
			PID:             pid,
			StartedAtMs:     1,
		}
		disc := workspacehost.V1LocalServiceDiscovery{
			SchemaVersion:   1,
			Origin:          srv.URL,
			WsOrigin:        "ws://127.0.0.1:0",
			WorkspaceID:     wsID,
			AuthorityID:     "auth-trust-1",
			InstanceID:      "inst-trust-1",
			InstanceEpoch:   1,
			NodeID:          "node-trust-1",
			ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
			ContractDigest:  workspacehost.AgentCatalogDigest,
			PromptEstimator: workspacehost.AgentPromptEstimatorID,
			PID:             pid,
			StartedAtMs:     1,
		}
		if err := os.WriteFile(filepath.Join(runtimeDir, "local-connection.json"), v1JSON(t, ticket), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runtimeDir, "local-service.json"), v1JSON(t, disc), 0644); err != nil {
			t.Fatal(err)
		}
	}

	newRoot := func(t *testing.T) string {
		t.Helper()
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		return root
	}

	t.Run("rejects-unregistered-process-image", func(t *testing.T) {
		root := newRoot(t)
		makeV1Volume(t, root, "ws-trust-1")
		writeDiscovery(t, root, uint32(livePID), "ws-trust-1")
		handshakeCaps = []string{"engine.protocol.v1", "resource_guard.seven_dim"}
		httpHits.Store(0)
		for _, args := range controlCmds(root) {
			var out, errOut bytes.Buffer
			if code := runDevice(context.Background(), args, &out, &errOut); code == 0 {
				t.Fatalf("%s accepted unregistered process image", args[0])
			}
			if !strings.Contains(errOut.String(), "host_untrusted") {
				t.Fatalf("%s expected host_untrusted, got: %s", args[0], errOut.String())
			}
		}
		if httpHits.Load() != 0 {
			t.Fatalf("untrusted host should never be contacted, got %d HTTP hits", httpHits.Load())
		}
	})

	t.Run("rejects-tampered-process-image-digest", func(t *testing.T) {
		root := newRoot(t)
		makeV1Volume(t, root, "ws-trust-1")
		writeDiscovery(t, root, uint32(livePID), "ws-trust-1")
		if err := registerProgram(root, liveImage); err != nil {
			t.Fatal(err)
		}
		registry := filepath.Join(root, "runtime", "trusted-programs", jsonDigest(liveImage)+".json")
		tampered := trustedProgram{
			Program:      liveImage,
			Digest:       strings.Repeat("0", 64),
			Platform:     nativePackagePlatform(),
			Architecture: nativePackageArch(),
		}
		if err := writePrivateJSON(registry, tampered); err != nil {
			t.Fatal(err)
		}
		handshakeCaps = []string{"engine.protocol.v1", "resource_guard.seven_dim"}
		httpHits.Store(0)
		for _, args := range controlCmds(root) {
			var out, errOut bytes.Buffer
			if code := runDevice(context.Background(), args, &out, &errOut); code == 0 {
				t.Fatalf("%s accepted tampered process image digest", args[0])
			}
			if !strings.Contains(errOut.String(), "host_untrusted") {
				t.Fatalf("%s expected host_untrusted, got: %s", args[0], errOut.String())
			}
		}
		if httpHits.Load() != 0 {
			t.Fatalf("tampered host image should never be contacted, got %d HTTP hits", httpHits.Load())
		}
	})

	t.Run("rejects-dead-pid", func(t *testing.T) {
		root := newRoot(t)
		makeV1Volume(t, root, "ws-trust-1")
		writeDiscovery(t, root, 99999999, "ws-trust-1")
		if err := registerProgram(root, liveImage); err != nil {
			t.Fatal(err)
		}
		handshakeCaps = []string{"engine.protocol.v1", "resource_guard.seven_dim"}
		httpHits.Store(0)
		for _, args := range controlCmds(root) {
			var out, errOut bytes.Buffer
			if code := runDevice(context.Background(), args, &out, &errOut); code == 0 {
				t.Fatalf("%s accepted dead PID", args[0])
			}
			if !strings.Contains(errOut.String(), "host_not_running") {
				t.Fatalf("%s expected host_not_running, got: %s", args[0], errOut.String())
			}
		}
		if httpHits.Load() != 0 {
			t.Fatalf("dead PID should never be contacted, got %d HTTP hits", httpHits.Load())
		}
	})

	t.Run("rejects-symlinked-workspace-and-volume-mismatch", func(t *testing.T) {
		root := newRoot(t)
		makeV1Volume(t, root, "ws-other-volume")
		writeDiscovery(t, root, uint32(livePID), "ws-trust-1")
		if err := registerProgram(root, liveImage); err != nil {
			t.Fatal(err)
		}
		handshakeCaps = []string{"engine.protocol.v1", "resource_guard.seven_dim"}
		httpHits.Store(0)
		for _, args := range controlCmds(root) {
			var out, errOut bytes.Buffer
			if code := runDevice(context.Background(), args, &out, &errOut); code == 0 || !strings.Contains(errOut.String(), "workspace_mismatch") {
				t.Fatalf("%s expected workspace_mismatch, got code=%d err=%s", args[0], code, errOut.String())
			}
		}
		alias := filepath.Join(newRoot(t), "ws-link")
		if err := os.Symlink(root, alias); err != nil {
			t.Fatal(err)
		}
		for _, args := range controlCmds(alias) {
			var out, errOut bytes.Buffer
			if code := runDevice(context.Background(), args, &out, &errOut); code == 0 {
				t.Fatalf("%s accepted symlinked workspace root", args[0])
			}
		}
		if httpHits.Load() != 0 {
			t.Fatalf("mismatched/symlinked workspace should never be contacted, got %d HTTP hits", httpHits.Load())
		}
	})

	t.Run("rejects-handshake-missing-capability-before-control-call", func(t *testing.T) {
		root := newRoot(t)
		makeV1Volume(t, root, "ws-trust-1")
		writeDiscovery(t, root, uint32(livePID), "ws-trust-1")
		if err := registerProgram(root, liveImage); err != nil {
			t.Fatal(err)
		}
		handshakeCaps = []string{"engine.protocol.v1"}
		controlHits.Store(0)
		for _, args := range controlCmds(root) {
			var out, errOut bytes.Buffer
			if code := runDevice(context.Background(), args, &out, &errOut); code == 0 {
				t.Fatalf("%s accepted handshake missing required capability", args[0])
			}
			if !strings.Contains(errOut.String(), "missing_capability") {
				t.Fatalf("%s expected missing_capability, got: %s", args[0], errOut.String())
			}
		}
		if controlHits.Load() != 0 {
			t.Fatalf("control endpoint should not run after capability mismatch, got %d hits", controlHits.Load())
		}
	})

	t.Run("allows-all-control-entrypoints-when-trust-and-handshake-verified", func(t *testing.T) {
		root := newRoot(t)
		makeV1Volume(t, root, "ws-trust-1")
		writeDiscovery(t, root, uint32(livePID), "ws-trust-1")
		if err := registerProgram(root, liveImage); err != nil {
			t.Fatal(err)
		}
		handshakeCaps = []string{"engine.protocol.v1", "resource_guard.seven_dim"}
		controlHits.Store(0)
		for _, args := range controlCmds(root) {
			var out, errOut bytes.Buffer
			if code := runDevice(context.Background(), args, &out, &errOut); code != 0 {
				t.Fatalf("%s failed with valid trust and handshake: code=%d err=%s", args[0], code, errOut.String())
			}
		}
		if controlHits.Load() != 4 {
			t.Fatalf("expected all 4 control endpoints to execute, got %d", controlHits.Load())
		}
	})
}
