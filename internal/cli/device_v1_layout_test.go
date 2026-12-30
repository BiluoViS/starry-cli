package cli

import (
	"bytes"
	"context"
	"encoding/json"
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

// Shape only. CLI must never interpret SQLite or provision a missing volume.
func makeV1Volume(t *testing.T, root, id string) {
	t.Helper()
	dir := filepath.Join(root, "workspaces", id)
	for _, name := range []string{"sha256", "staging"} {
		if err := os.MkdirAll(filepath.Join(dir, "blobs", name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(root, "node.db"), filepath.Join(dir, "engine.db")} {
		if err := os.WriteFile(f, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestV1RejectsIncompleteInstance(t *testing.T) {
	const vol = "workspaces/selected"
	for _, name := range []string{
		"node only", "sidecar only", "gateway only", "empty volumes", "marker only", "start lock only", "restore staging only",
		"unregistered", "ambiguous", "volume file", "bad id", "blank id",
		"node link", "parent link", "volume link", "engine link", "blob link", "runtime link", "ticket link", "restore staging link",
		"oversized discovery", "empty node", "empty engine", "missing engine", "no staging", "wrong sidecar", "restore staging file", "unknown", "mixed",
	} {
		t.Run(name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			check(os.Chmod(root, 0700))
			path := func(p string) string { return filepath.Join(root, p) }
			file := func(p string) { check(os.WriteFile(path(p), []byte("synthetic"), 0600)) }
			dir := func(p string) { check(os.MkdirAll(path(p), 0700)) }
			link := func(p string) {
				if runtime.GOOS == "windows" {
					t.Skip("requires symlink privilege")
				}
				dst := filepath.Join(t.TempDir(), "redirect")
				check(os.Rename(path(p), dst))
				check(os.Symlink(dst, path(p)))
			}
			switch name {
			case "node only":
				file("node.db")
			case "sidecar only":
				dir("sidecar-library")
			case "gateway only":
				dir("dsh-gateway")
			case "empty volumes":
				dir("workspaces")
				file("node.db")
			case "marker only":
				dir("runtime")
				check(writePrivateJSON(path("runtime/local-bootstrap.json"), map[string]string{"format": "starry-local-bootstrap.v1", "root": root}))
			case "start lock only":
				dir("runtime")
				file("runtime/" + v1StartLockName)
			case "restore staging only":
				dir(".restore-staging")
			default:
				makeV1Volume(t, root, "selected")
				switch name {
				case "unregistered":
					check(os.Remove(path("node.db")))
				case "ambiguous":
					makeV1Volume(t, root, "ws-default")
				case "volume file":
					file("workspaces/file")
				case "bad id", "blank id":
					if runtime.GOOS == "windows" {
						t.Skip("invalid Windows directory name")
					}
					id := "bad:id"
					if name == "blank id" {
						id = " id"
					}
					check(os.Rename(path(vol), path("workspaces/"+id)))
				case "node link":
					link("node.db")
				case "parent link":
					link("workspaces")
				case "volume link":
					link(vol)
				case "engine link":
					link(vol + "/engine.db")
				case "blob link":
					link(vol + "/blobs/sha256")
				case "runtime link":
					dir("runtime")
					link("runtime")
				case "ticket link":
					dir("runtime")
					file("runtime/local-connection.json")
					link("runtime/local-connection.json")
				case "restore staging link":
					dir(".restore-staging")
					link(".restore-staging")
				case "oversized discovery":
					dir("runtime")
					file("runtime/local-service.json")
					check(os.Truncate(path("runtime/local-service.json"), (64<<10)+1))
				case "empty node":
					check(os.Truncate(path("node.db"), 0))
				case "empty engine":
					check(os.Truncate(path(vol+"/engine.db"), 0))
				case "missing engine":
					check(os.Remove(path(vol + "/engine.db")))
				case "no staging":
					check(os.Remove(path(vol + "/blobs/staging")))
				case "wrong sidecar":
					file("sidecar-library")
				case "restore staging file":
					file(".restore-staging")
				case "unknown":
					dir("other")
				case "mixed":
					dir("runtime")
					file("runtime/layout-v1.json")
				}
			}
			if id, err := v1WorkspaceID(root); err == nil || id != "" {
				t.Fatalf("selected %q for partial or ambiguous instance", id)
			}
		})
	}
}

func TestV1AcceptsRestoreStagingDirectoryBesideCompleteVolume(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, root string)
	}{
		{
			name: "empty restore staging directory",
			setup: func(t *testing.T, root string) {
				if err := os.MkdirAll(filepath.Join(root, ".restore-staging"), 0700); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "interrupted sibling stage under restore staging",
			setup: func(t *testing.T, root string) {
				if err := os.MkdirAll(filepath.Join(root, ".restore-staging", ".restore-stage-interrupted"), 0700); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			makeV1Volume(t, root, "ws-restored")
			tc.setup(t, root)
			if id, err := v1WorkspaceID(root); err != nil || id != "ws-restored" {
				t.Fatalf("expected restored volume ws-restored with .restore-staging, got id=%q err=%v", id, err)
			}
		})
	}
}

func TestV1ExplicitInstanceRootAndCompanionIdentity(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix launcher")
	}
	_, pin, cli := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARRY_CLI_TEST_MODE", "isolated-mock")
	t.Setenv("STARRY_VAULT_MODE", "locked")
	const selected = "ws-not-default"
	for _, name := range []string{".starry-v1", "explicit-instance"} {
		root := filepath.Join(base, name)
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
		makeV1Volume(t, root, selected)
		calls := 0
		run := func(_ context.Context, _ string, argv []string, _ io.Writer) error {
			calls++
			if workspaceRootFromArgv(argv) != root || v1LaunchID(argv) != selected {
				t.Fatal("Host launched for a different instance")
			}
			for _, kind := range []string{"--sidecar-arg", "--gateway-arg"} {
				var child []string
				for i := 1; i+1 < len(argv); i += 2 {
					if argv[i] == kind {
						child = append(child, argv[i+1])
					}
				}
				if len(child) < 6 || child[4] != "--workspace-id" || child[5] != selected || filepath.Dir(child[1]) != root {
					t.Fatalf("wrong identity for %s", kind)
				}
			}
			return nil
		}
		launch := func(path string) int {
			return runDeviceHost(t.Context(), []string{"host-start", "--workspace", path, "--programs-sha256", pin}, io.Discard, io.Discard, func() (string, error) { return cli, nil }, run)
		}
		if launch(root) != 0 || calls != 1 {
			t.Fatal("valid desktop volume rejected")
		}
		alias := filepath.Join(base, "alias-"+name)
		if err := os.Symlink(root, alias); err != nil {
			t.Fatal(err)
		}
		if launch(alias) == 0 || launch("") == 0 {
			t.Fatal("implicit or redirected instance accepted")
		}
		if err := os.Remove(filepath.Join(root, "workspaces", selected, "engine.db")); err != nil {
			t.Fatal(err)
		}
		if launch(root) == 0 || calls != 1 {
			t.Fatal("registration marker masked a missing volume")
		}
		if _, err := os.Stat(filepath.Join(root, "workspaces", "ws-default")); !os.IsNotExist(err) {
			t.Fatal("created a sibling workspace")
		}
	}
}

func TestV1ConcurrentColdStartSerializesWithoutPrematureRejection(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix launcher")
	}
	_, pin, cliExe := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
	t.Setenv("STARRY_CLI_TEST_MODE", "isolated-mock")
	t.Setenv("STARRY_VAULT_MODE", "locked")

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}

	// Use the current test binary (same native single-slice image copied into
	// buildTestV1TwoPartyPackage) as the live Host process so both image hash
	// verification and matchesV1Host run full real checks.
	livePID := os.Getpid()
	liveImage, _, alive, err := localProcessImage(context.Background(), livePID)
	if err != nil || !alive || !plainPath(liveImage) {
		t.Fatalf("live process image unavailable: %q %v", liveImage, err)
	}

	const bearer = "synthetic-concurrent-cold-start-token"
	const instanceID = "inst-cold-single-owner"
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
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var launches atomic.Int32
	slowStarter := func(_ context.Context, _ string, argv []string, out io.Writer) error {
		launches.Add(1)
		wsID := v1LaunchID(argv)
		if wsID != "ws-default" {
			t.Errorf("unexpected workspace id %q", wsID)
		}
		// Simulate realistic incremental cold-start layout publication before discovery.
		if err := os.WriteFile(filepath.Join(root, "node.db"), []byte("synthetic-node"), 0600); err != nil {
			return err
		}
		time.Sleep(40 * time.Millisecond)
		makeV1Volume(t, root, wsID)
		time.Sleep(40 * time.Millisecond)
		if err := registerProgram(root, liveImage); err != nil {
			return err
		}
		ticket := workspacehost.V1LocalConnectionTicket{
			SchemaVersion:   1,
			Origin:          srv.URL,
			WsOrigin:        "ws://127.0.0.1:0",
			WorkspaceID:     wsID,
			AuthorityID:     "auth-cold",
			InstanceID:      instanceID,
			InstanceEpoch:   1,
			NodeID:          "node-cold",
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
			WorkspaceID:     wsID,
			AuthorityID:     "auth-cold",
			InstanceID:      instanceID,
			InstanceEpoch:   1,
			NodeID:          "node-cold",
			ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
			ContractDigest:  workspacehost.AgentCatalogDigest,
			PromptEstimator: workspacehost.AgentPromptEstimatorID,
			PID:             uint32(livePID),
			StartedAtMs:     1,
		}
		if err := writePrivateJSON(filepath.Join(root, "runtime", "local-connection.json"), ticket); err != nil {
			return err
		}
		if err := writePrivateJSON(filepath.Join(root, "runtime", "local-service.json"), disc); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{
			"status":            "started",
			"origin":            srv.URL,
			"workspace_id":      wsID,
			"instance_id":       instanceID,
			"components_sha256": workspacehost.AgentCatalogDigest,
			"service_pid":       livePID,
			"generation":        instanceID,
		})
	}

	var wg sync.WaitGroup
	results := make(chan map[string]any, 6)
	errs := make(chan string, 6)
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out, stderr bytes.Buffer
			code := runDeviceHost(
				context.Background(),
				[]string{"host-start", "--workspace", root, "--programs-sha256", pin},
				&out,
				&stderr,
				func() (string, error) { return cliExe, nil },
				slowStarter,
			)
			if code != 0 {
				errs <- stderr.String()
				return
			}
			var res map[string]any
			if err := json.Unmarshal(out.Bytes(), &res); err != nil {
				errs <- err.Error() + ": " + out.String()
				return
			}
			results <- res
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for e := range errs {
		t.Errorf("concurrent cold start failed: %s", e)
	}
	if launches.Load() != 1 {
		t.Fatalf("expected exactly 1 Host launch, got %d", launches.Load())
	}
	startedCount, reusedCount := 0, 0
	for res := range results {
		if res["instance_id"] != instanceID || res["workspace_id"] != "ws-default" || int(res["service_pid"].(float64)) != livePID {
			t.Fatalf("unexpected concurrent start result: %v", res)
		}
		switch res["status"] {
		case "started":
			startedCount++
		case "reused":
			reusedCount++
		default:
			t.Fatalf("unexpected status: %v", res["status"])
		}
	}
	if startedCount != 1 || reusedCount != 5 {
		t.Fatalf("expected 1 started + 5 reused, got started=%d reused=%d", startedCount, reusedCount)
	}

	// Verify a running owner with a different binary digest is STILL rejected when a package is selected.
	if sleepBin, err := exec.LookPath("sleep"); err == nil {
		other := exec.Command(sleepBin, "60")
		if err := other.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if other.Process != nil {
				_ = other.Process.Kill()
			}
			_ = other.Wait()
		})
		otherImage, _, otherAlive, err := localProcessImage(context.Background(), other.Process.Pid)
		if err == nil && otherAlive && plainPath(otherImage) {
			mismatchRoot, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(mismatchRoot, 0700); err != nil {
				t.Fatal(err)
			}
			makeV1Volume(t, mismatchRoot, "ws-default")
			if err := registerProgram(mismatchRoot, otherImage); err != nil {
				t.Fatal(err)
			}
			ticket := workspacehost.V1LocalConnectionTicket{
				SchemaVersion: 1, Origin: srv.URL, WsOrigin: "ws://127.0.0.1:0",
				WorkspaceID: "ws-default", AuthorityID: "auth-cold", InstanceID: instanceID, InstanceEpoch: 1,
				NodeID: "node-cold", PrincipalID: "local-owner", DeviceID: "local-desktop", BearerToken: bearer,
				ProtocolVersion: workspacehost.AgentEngineProtocolVersion, ContractDigest: workspacehost.AgentCatalogDigest,
				PromptEstimator: workspacehost.AgentPromptEstimatorID, PID: uint32(other.Process.Pid), StartedAtMs: 1,
			}
			disc := workspacehost.V1LocalServiceDiscovery{
				SchemaVersion: 1, Origin: srv.URL, WsOrigin: "ws://127.0.0.1:0",
				WorkspaceID: "ws-default", AuthorityID: "auth-cold", InstanceID: instanceID, InstanceEpoch: 1,
				NodeID: "node-cold", ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
				ContractDigest: workspacehost.AgentCatalogDigest, PromptEstimator: workspacehost.AgentPromptEstimatorID,
				PID: uint32(other.Process.Pid), StartedAtMs: 1,
			}
			if err := writePrivateJSON(filepath.Join(mismatchRoot, "runtime", "local-connection.json"), ticket); err != nil {
				t.Fatal(err)
			}
			if err := writePrivateJSON(filepath.Join(mismatchRoot, "runtime", "local-service.json"), disc); err != nil {
				t.Fatal(err)
			}
			var mismatchErr bytes.Buffer
			if code := runDeviceHost(
				context.Background(),
				[]string{"host-start", "--workspace", mismatchRoot, "--programs-sha256", pin},
				io.Discard,
				&mismatchErr,
				func() (string, error) { return cliExe, nil },
				slowStarter,
			); code == 0 || !strings.Contains(mismatchErr.String(), "does not match the selected package") {
				t.Fatalf("mismatched package was not rejected: code=%d err=%s", code, mismatchErr.String())
			}
		}
	}

	// Verify leftover cli-start.lock without a complete layout (aborted cold start) is STILL rejected.
	abortedRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(abortedRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(abortedRoot, "runtime"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(abortedRoot, "runtime", v1StartLockName), nil, 0600); err != nil {
		t.Fatal(err)
	}
	var abortedErr bytes.Buffer
	if code := runDeviceHost(
		context.Background(),
		[]string{"host-start", "--workspace", abortedRoot, "--programs-sha256", pin},
		io.Discard,
		&abortedErr,
		func() (string, error) { return cliExe, nil },
		slowStarter,
	); code == 0 || launches.Load() != 1 {
		t.Fatalf("aborted cold-start lock root was accepted: code=%d launches=%d err=%s", code, launches.Load(), abortedErr.String())
	}

	// Verify a symlinked cli-start.lock inside an otherwise valid root is rejected.
	linkRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(linkRoot, 0700); err != nil {
		t.Fatal(err)
	}
	makeV1Volume(t, linkRoot, "ws-linked-lock")
	if err := os.Mkdir(filepath.Join(linkRoot, "runtime"), 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "redirected-lock")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(linkRoot, "runtime", v1StartLockName)); err != nil {
		t.Fatal(err)
	}
	if code := runDeviceHost(
		context.Background(),
		[]string{"host-start", "--workspace", linkRoot, "--programs-sha256", pin},
		io.Discard,
		io.Discard,
		func() (string, error) { return cliExe, nil },
		slowStarter,
	); code == 0 || launches.Load() != 1 {
		t.Fatalf("symlinked startup lock was accepted: code=%d launches=%d", code, launches.Load())
	}
}

func TestV1ColdStartWaitsForExternalHostLockBeforeNodeDB(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix launcher")
	}
	_, pin, cliExe := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
	t.Setenv("STARRY_CLI_TEST_MODE", "isolated-mock")
	t.Setenv("STARRY_VAULT_MODE", "locked")

	livePID := os.Getpid()
	liveImage, _, alive, err := localProcessImage(context.Background(), livePID)
	if err != nil || !alive || !plainPath(liveImage) {
		t.Fatalf("live process image unavailable: %q %v", liveImage, err)
	}

	const bearer = "synthetic-external-host-cold-start-token"
	const instanceID = "inst-external-cold-owner"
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
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	publishDiscovery := func(root string) error {
		if err := registerProgram(root, liveImage); err != nil {
			return err
		}
		ticket := workspacehost.V1LocalConnectionTicket{
			SchemaVersion:   1,
			Origin:          srv.URL,
			WsOrigin:        "ws://127.0.0.1:0",
			WorkspaceID:     "ws-default",
			AuthorityID:     "auth-ext",
			InstanceID:      instanceID,
			InstanceEpoch:   1,
			NodeID:          "node-ext",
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
			AuthorityID:     "auth-ext",
			InstanceID:      instanceID,
			InstanceEpoch:   1,
			NodeID:          "node-ext",
			ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
			ContractDigest:  workspacehost.AgentCatalogDigest,
			PromptEstimator: workspacehost.AgentPromptEstimatorID,
			PID:             uint32(livePID),
			StartedAtMs:     1,
		}
		if err := writePrivateJSON(filepath.Join(root, "runtime", "local-connection.json"), ticket); err != nil {
			return err
		}
		return writePrivateJSON(filepath.Join(root, "runtime", "local-service.json"), disc)
	}

	t.Run("waits when external Host holds empty OS-locked host.lock before creating node.db", func(t *testing.T) {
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
		// Simulate SingleInstanceLock::acquire_pre_open: 0-byte host.lock exclusively locked, no node.db yet.
		lockFile, err := os.OpenFile(filepath.Join(runtimeDir, "host.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if err := lockState(lockFile); err != nil {
			lockFile.Close()
			t.Fatal(err)
		}
		defer func() {
			unlockState(lockFile)
			lockFile.Close()
		}()

		var launches atomic.Int32
		unexpectedStart := func(_ context.Context, _ string, _ []string, _ io.Writer) error {
			launches.Add(1)
			return nil
		}

		pubErr := make(chan error, 1)
		go func() {
			// Hold host.lock with no node.db for 160ms, then write node.db, then full volume,
			// then hold another 80ms before publishing local-service.json to test every phase.
			time.Sleep(160 * time.Millisecond)
			if err := os.WriteFile(filepath.Join(root, "node.db"), []byte("synthetic-node"), 0600); err != nil {
				pubErr <- err
				return
			}
			time.Sleep(60 * time.Millisecond)
			makeV1Volume(t, root, "ws-default")
			time.Sleep(60 * time.Millisecond)
			pubErr <- publishDiscovery(root)
		}()

		var out, stderr bytes.Buffer
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		code := runDeviceHost(
			ctx,
			[]string{"host-start", "--workspace", root, "--programs-sha256", pin},
			&out,
			&stderr,
			func() (string, error) { return cliExe, nil },
			unexpectedStart,
		)
		if err := <-pubErr; err != nil {
			t.Fatalf("external host simulation failed: %v", err)
		}
		if code != 0 {
			t.Fatalf("expected CLI to wait and reuse external Host, got code=%d stderr=%s", code, stderr.String())
		}
		if launches.Load() != 0 {
			t.Fatalf("CLI launched duplicate Host (%d) while external Host held host.lock", launches.Load())
		}
		var res map[string]any
		if err := json.Unmarshal(out.Bytes(), &res); err != nil || res["status"] != "reused" || res["instance_id"] != instanceID {
			t.Fatalf("unexpected result: %s (%v)", out.String(), err)
		}
	})

	t.Run("waits when external Host holds OS-locked host.lock with live PID metadata before node.db", func(t *testing.T) {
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
		// Mirror formal Rust SingleInstanceLock::acquire_pre_open + write_metadata:
		// exclusive OS lock is held continuously while PID metadata is present.
		lockFile, err := os.OpenFile(filepath.Join(runtimeDir, "host.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if err := lockState(lockFile); err != nil {
			lockFile.Close()
			t.Fatal(err)
		}
		metaBytes, _ := json.Marshal(map[string]any{
			"pid":            os.Getpid(),
			"instance_id":    instanceID,
			"instance_epoch": 1,
			"started_at_ms":  1700000000000,
		})
		if _, err := lockFile.Write(metaBytes); err != nil {
			unlockState(lockFile)
			lockFile.Close()
			t.Fatal(err)
		}
		defer func() {
			unlockState(lockFile)
			lockFile.Close()
		}()

		var launches atomic.Int32
		pubErr := make(chan error, 1)
		go func() {
			time.Sleep(160 * time.Millisecond)
			makeV1Volume(t, root, "ws-default")
			time.Sleep(80 * time.Millisecond)
			pubErr <- publishDiscovery(root)
		}()

		var out, stderr bytes.Buffer
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		code := runDeviceHost(
			ctx,
			[]string{"host-start", "--workspace", root, "--programs-sha256", pin},
			&out,
			&stderr,
			func() (string, error) { return cliExe, nil },
			func(_ context.Context, _ string, _ []string, _ io.Writer) error {
				launches.Add(1)
				return nil
			},
		)
		if err := <-pubErr; err != nil {
			t.Fatalf("external host simulation failed: %v", err)
		}
		if code != 0 || launches.Load() != 0 {
			t.Fatalf("expected reuse without duplicate launch: code=%d launches=%d stderr=%s", code, launches.Load(), stderr.String())
		}
		var res map[string]any
		if err := json.Unmarshal(out.Bytes(), &res); err != nil || res["status"] != "reused" || res["instance_id"] != instanceID {
			t.Fatalf("unexpected result: %s (%v)", out.String(), err)
		}
	})

	t.Run("waits when external Host holds host.lock beside existing cli-start.lock", func(t *testing.T) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		makeV1Volume(t, root, "ws-default")
		runtimeDir := filepath.Join(root, "runtime")
		if err := os.MkdirAll(runtimeDir, 0700); err != nil {
			t.Fatal(err)
		}
		// Existing unlocked cli-start.lock left from an earlier CLI run.
		if err := os.WriteFile(filepath.Join(runtimeDir, v1StartLockName), nil, 0600); err != nil {
			t.Fatal(err)
		}
		lockFile, err := os.OpenFile(filepath.Join(runtimeDir, "host.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if err := lockState(lockFile); err != nil {
			lockFile.Close()
			t.Fatal(err)
		}
		defer func() {
			unlockState(lockFile)
			lockFile.Close()
		}()

		var launches atomic.Int32
		pubErr := make(chan error, 1)
		go func() {
			time.Sleep(150 * time.Millisecond)
			pubErr <- publishDiscovery(root)
		}()

		var out, stderr bytes.Buffer
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		code := runDeviceHost(
			ctx,
			[]string{"host-start", "--workspace", root, "--programs-sha256", pin},
			&out,
			&stderr,
			func() (string, error) { return cliExe, nil },
			func(_ context.Context, _ string, _ []string, _ io.Writer) error {
				launches.Add(1)
				return nil
			},
		)
		if err := <-pubErr; err != nil {
			t.Fatalf("external host simulation failed: %v", err)
		}
		if code != 0 || launches.Load() != 0 {
			t.Fatalf("expected reuse beside existing cli-start.lock: code=%d launches=%d stderr=%s", code, launches.Load(), stderr.String())
		}
		var res map[string]any
		if err := json.Unmarshal(out.Bytes(), &res); err != nil || res["status"] != "reused" || res["instance_id"] != instanceID {
			t.Fatalf("unexpected result: %s (%v)", out.String(), err)
		}
	})

	t.Run("rejects stale unlocked host.lock with recycled unrelated live PID without node.db promptly", func(t *testing.T) {
		sleepBin, err := exec.LookPath("sleep")
		if err != nil {
			t.Skip("sleep binary unavailable")
		}
		unrelated := exec.Command(sleepBin, "30")
		if err := unrelated.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if unrelated.Process != nil {
				_ = unrelated.Process.Kill()
			}
			_ = unrelated.Wait()
		})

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
		if err := writePrivateJSON(filepath.Join(root, "runtime", "host.lock"), map[string]any{
			"pid": unrelated.Process.Pid,
		}); err != nil {
			t.Fatal(err)
		}
		var launches atomic.Int32
		start := time.Now()
		code := runDeviceHost(
			context.Background(),
			[]string{"host-start", "--workspace", root, "--programs-sha256", pin},
			io.Discard,
			io.Discard,
			func() (string, error) { return cliExe, nil },
			func(_ context.Context, _ string, _ []string, _ io.Writer) error {
				launches.Add(1)
				return nil
			},
		)
		if code == 0 || launches.Load() != 0 {
			t.Fatalf("unlocked host.lock with recycled live PID must be rejected without launch: code=%d launches=%d", code, launches.Load())
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("unlocked host.lock with recycled live PID stalled (%v) instead of rejecting promptly", elapsed)
		}
	})

	t.Run("starts promptly on healthy root when stale unlocked host.lock has recycled unrelated live PID", func(t *testing.T) {
		sleepBin, err := exec.LookPath("sleep")
		if err != nil {
			t.Skip("sleep binary unavailable")
		}
		unrelated := exec.Command(sleepBin, "30")
		if err := unrelated.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if unrelated.Process != nil {
				_ = unrelated.Process.Kill()
			}
			_ = unrelated.Wait()
		})

		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		makeV1Volume(t, root, "ws-healthy")
		if err := os.MkdirAll(filepath.Join(root, "runtime"), 0700); err != nil {
			t.Fatal(err)
		}
		// Simulate Rust SingleInstanceLock::drop on Unix leaving unlocked host.lock
		// whose old PID was later recycled to an unrelated process.
		if err := writePrivateJSON(filepath.Join(root, "runtime", "host.lock"), map[string]any{
			"pid":            unrelated.Process.Pid,
			"instance_id":    "old-instance",
			"instance_epoch": 1,
		}); err != nil {
			t.Fatal(err)
		}

		var launches atomic.Int32
		var out, stderr bytes.Buffer
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		code := runDeviceHost(
			ctx,
			[]string{"host-start", "--workspace", root, "--programs-sha256", pin},
			&out,
			&stderr,
			func() (string, error) { return cliExe, nil },
			func(_ context.Context, _ string, _ []string, w io.Writer) error {
				launches.Add(1)
				_, err := w.Write([]byte(`{"status":"started"}` + "\n"))
				return err
			},
		)
		if code != 0 || launches.Load() != 1 {
			t.Fatalf("healthy root with stale unlocked recycled PID should start once promptly: code=%d launches=%d stderr=%s", code, launches.Load(), stderr.String())
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("healthy root with stale unlocked recycled PID took too long (%v)", elapsed)
		}
	})

	t.Run("rejects stale unlocked host.lock without node.db promptly", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body []byte
		}{
			{"empty unlocked host.lock", nil},
			{"dead pid unlocked host.lock", []byte(`{"pid":99999999}`)},
		} {
			t.Run(tc.name, func(t *testing.T) {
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
				if err := os.WriteFile(filepath.Join(root, "runtime", "host.lock"), tc.body, 0600); err != nil {
					t.Fatal(err)
				}
				var launches atomic.Int32
				start := time.Now()
				code := runDeviceHost(
					context.Background(),
					[]string{"host-start", "--workspace", root, "--programs-sha256", pin},
					io.Discard,
					io.Discard,
					func() (string, error) { return cliExe, nil },
					func(_ context.Context, _ string, _ []string, _ io.Writer) error {
						launches.Add(1)
						return nil
					},
				)
				if code == 0 || launches.Load() != 0 {
					t.Fatalf("stale unlocked host.lock must be rejected without launch: code=%d launches=%d", code, launches.Load())
				}
				if elapsed := time.Since(start); elapsed > time.Second {
					t.Fatalf("stale unlocked host.lock took too long (%v) to reject", elapsed)
				}
			})
		}
	})

	t.Run("cancelling context while waiting on live host.lock before node.db exits promptly", func(t *testing.T) {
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
		lockFile, err := os.OpenFile(filepath.Join(root, "runtime", "host.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if err := lockState(lockFile); err != nil {
			lockFile.Close()
			t.Fatal(err)
		}
		defer func() {
			unlockState(lockFile)
			lockFile.Close()
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		defer cancel()
		var launches atomic.Int32
		start := time.Now()
		code := runDeviceHost(
			ctx,
			[]string{"host-start", "--workspace", root, "--programs-sha256", pin},
			io.Discard,
			io.Discard,
			func() (string, error) { return cliExe, nil },
			func(_ context.Context, _ string, _ []string, _ io.Writer) error {
				launches.Add(1)
				return nil
			},
		)
		if code == 0 || launches.Load() != 0 {
			t.Fatalf("cancelled wait must not launch: code=%d launches=%d", code, launches.Load())
		}
		if elapsed := time.Since(start); elapsed < 100*time.Millisecond || elapsed > 2*time.Second {
			t.Fatalf("expected bounded wait until ctx cancel (~120ms), got %v", elapsed)
		}
	})
}

func TestV1PreflightKeepsFailClosedOnSiblingDirectoriesWithoutDB(t *testing.T) {
	// CLI intentionally never opens node.db (no SQLite driver); on disk alone a
	// registered archived/faulted sibling is indistinguishable from an unregistered
	// or ambiguous volume, so v1WorkspaceID must stay fail-closed.
	for _, tc := range []struct {
		name  string
		setup func(root string) error
	}{
		{
			name: "faulted_sibling_without_engine_db",
			setup: func(root string) error {
				return os.MkdirAll(filepath.Join(root, "workspaces", "ws-faulted"), 0700)
			},
		},
		{
			name: "archived_sibling_with_engine_db",
			setup: func(root string) error {
				makeV1Volume(t, root, "ws-archived")
				return nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			makeV1Volume(t, root, "ws-healthy")
			if err := tc.setup(root); err != nil {
				t.Fatal(err)
			}
			if id, err := v1WorkspaceID(root); err == nil || id != "" {
				t.Fatalf("v1WorkspaceID must stay fail-closed without node.db authority, got id=%q err=%v", id, err)
			}
		})
	}
}
