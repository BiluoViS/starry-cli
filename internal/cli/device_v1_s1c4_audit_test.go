package cli

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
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

	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

func TestS1C4DiscoverV1LocalServiceForceKillPIDReuse(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix process image and flock test")
	}
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("sleep binary unavailable")
	}
	_, pin, cliExe := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
	t.Setenv("STARRY_CLI_TEST_MODE", "isolated-mock")
	t.Setenv("STARRY_VAULT_MODE", "locked")

	startUnrelated := func(t *testing.T) (*exec.Cmd, string) {
		t.Helper()
		cmd := exec.Command(sleepBin, "60")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
		})
		image, _, alive, err := localProcessImage(context.Background(), cmd.Process.Pid)
		if err != nil || !alive || !plainPath(image) {
			t.Fatalf("unrelated process image unavailable: %q %v", image, err)
		}
		return cmd, image
	}

	writeStaleDiscovery := func(t *testing.T, root, origin, wsID string, pid uint32) {
		t.Helper()
		runtimeDir := filepath.Join(root, "runtime")
		if err := os.MkdirAll(runtimeDir, 0700); err != nil {
			t.Fatal(err)
		}
		ticket := workspacehost.V1LocalConnectionTicket{
			SchemaVersion:   1,
			Origin:          origin,
			WsOrigin:        "ws://127.0.0.1:0",
			WorkspaceID:     wsID,
			AuthorityID:     "auth-stale",
			InstanceID:      "inst-stale",
			InstanceEpoch:   1,
			NodeID:          "node-stale",
			PrincipalID:     "local-owner",
			DeviceID:        "local-desktop",
			BearerToken:     "stale-force-killed-host-bearer",
			ProtocolVersion: workspacehost.AgentEngineProtocolVersion,
			ContractDigest:  workspacehost.AgentCatalogDigest,
			PromptEstimator: workspacehost.AgentPromptEstimatorID,
			PID:             pid,
			StartedAtMs:     1,
		}
		disc := workspacehost.V1LocalServiceDiscovery{
			SchemaVersion:   1,
			Origin:          origin,
			WsOrigin:        "ws://127.0.0.1:0",
			WorkspaceID:     wsID,
			AuthorityID:     "auth-stale",
			InstanceID:      "inst-stale",
			InstanceEpoch:   1,
			NodeID:          "node-stale",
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

	t.Run("force-kill-recycled-unrelated-pid-allows-relaunch-and-reports-not-running", func(t *testing.T) {
		unrelated, _ := startUnrelated(t)
		var hits atomic.Int32
		trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer trap.Close()

		root := newRoot(t)
		makeV1Volume(t, root, "ws-reuse-1")
		writeStaleDiscovery(t, root, trap.URL, "ws-reuse-1", uint32(unrelated.Process.Pid))
		// Unlocked host.lock left on disk after SIGKILL / TerminateProcess.
		if err := writePrivateJSON(filepath.Join(root, "runtime", "host.lock"), map[string]any{
			"pid":            unrelated.Process.Pid,
			"instance_id":    "inst-stale",
			"instance_epoch": 1,
		}); err != nil {
			t.Fatal(err)
		}

		_, rec, err := discoverLocalService(context.Background(), root)
		if err != nil || rec != nil {
			t.Fatalf("stale unlocked host.lock with recycled unrelated PID should report not running, got rec=%v err=%v", rec, err)
		}

		var diagOut, diagErr bytes.Buffer
		if code := runDevice(context.Background(), []string{"diagnostics", "--workspace", root}, &diagOut, &diagErr); code == 0 || !strings.Contains(diagErr.String(), "host_not_running") {
			t.Fatalf("diagnostics expected host_not_running, got code=%d err=%s", code, diagErr.String())
		}

		var launches atomic.Int32
		var startOut, startErr bytes.Buffer
		code := runDeviceHost(
			context.Background(),
			[]string{"host-start", "--workspace", root, "--programs-sha256", pin},
			&startOut,
			&startErr,
			func() (string, error) { return cliExe, nil },
			func(_ context.Context, _ string, _ []string, w io.Writer) error {
				launches.Add(1)
				_, err := w.Write([]byte(`{"status":"started"}` + "\n"))
				return err
			},
		)
		if code != 0 || launches.Load() != 1 {
			t.Fatalf("host-start should relaunch cleanly after force-kill PID reuse: code=%d launches=%d err=%s", code, launches.Load(), startErr.String())
		}
		if hits.Load() != 0 {
			t.Fatalf("stale origin must never be contacted after force-kill, got %d HTTP hits", hits.Load())
		}
	})

	t.Run("force-kill-recycled-trusted-image-pid-never-contacts-stale-origin", func(t *testing.T) {
		unrelated, image := startUnrelated(t)
		var hits atomic.Int32
		trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(workspacehost.V1HandshakeResponse{
				ProtocolVersion:       workspacehost.AgentEngineProtocolVersion,
				ContractDigest:        workspacehost.AgentCatalogDigest,
				AvailableCapabilities: []string{"engine.protocol.v1", "resource_guard.seven_dim"},
				PromptEstimator:       workspacehost.AgentPromptEstimatorID,
			})
		}))
		defer trap.Close()

		root := newRoot(t)
		makeV1Volume(t, root, "ws-reuse-2")
		if err := registerProgram(root, image); err != nil {
			t.Fatal(err)
		}
		writeStaleDiscovery(t, root, trap.URL, "ws-reuse-2", uint32(unrelated.Process.Pid))
		if err := writePrivateJSON(filepath.Join(root, "runtime", "host.lock"), map[string]any{
			"pid":            unrelated.Process.Pid,
			"instance_id":    "inst-stale",
			"instance_epoch": 1,
		}); err != nil {
			t.Fatal(err)
		}

		_, rec, err := discoverLocalService(context.Background(), root)
		if err != nil || rec != nil {
			t.Fatalf("stale unlocked host.lock with recycled trusted image PID should report not running, got rec=%v err=%v", rec, err)
		}
		if hits.Load() != 0 {
			t.Fatalf("stale bearer token must never be sent to recycled PID's stale origin, got %d HTTP hits", hits.Load())
		}
	})

	t.Run("symlinked-host-lock-fails-closed", func(t *testing.T) {
		unrelated, _ := startUnrelated(t)
		root := newRoot(t)
		makeV1Volume(t, root, "ws-reuse-3")
		writeStaleDiscovery(t, root, "http://127.0.0.1:1", "ws-reuse-3", uint32(unrelated.Process.Pid))
		outside := filepath.Join(t.TempDir(), "outside.lock")
		if err := os.WriteFile(outside, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "runtime", "host.lock")); err != nil {
			t.Fatal(err)
		}
		_, rec, err := discoverLocalService(context.Background(), root)
		if err == nil || rec != nil || err.Error() != "host_incompatible" {
			t.Fatalf("symlinked host.lock must fail closed with host_incompatible, got rec=%v err=%v", rec, err)
		}
	})

	t.Run("live-locked-host-lock-still-rejects-untrusted-process-image", func(t *testing.T) {
		unrelated, _ := startUnrelated(t)
		root := newRoot(t)
		makeV1Volume(t, root, "ws-reuse-4")
		writeStaleDiscovery(t, root, "http://127.0.0.1:1", "ws-reuse-4", uint32(unrelated.Process.Pid))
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
		_, rec, err := discoverLocalService(context.Background(), root)
		if err == nil || rec != nil || err.Error() != "host_untrusted" {
			t.Fatalf("live locked untrusted process must still be rejected as host_untrusted, got rec=%v err=%v", rec, err)
		}
	})
}

func TestS1C4WindowsTrustedProgramDACLPolicyAndUnixPermissions(t *testing.T) {
	const userSID = "S-1-5-21-1000-2000-3000-1001"
	const fa = uint32(0x001f01ff)
	const allow = uint8(0)
	const deny = uint8(1)
	const inheritedFlag = uint8(0x10)

	cases := []struct {
		name      string
		protected bool
		aces      []windowsDACLACE
		want      bool
	}{
		{
			name:      "gui-and-cli-protected-ow-sy",
			protected: true,
			aces: []windowsDACLACE{
				{Type: allow, Flags: 0, Mask: fa, SID: "S-1-3-4"},
				{Type: allow, Flags: 0, Mask: fa, SID: "S-1-5-18"},
			},
			want: true,
		},
		{
			name:      "gui-protected-sy-ow",
			protected: true,
			aces: []windowsDACLACE{
				{Type: allow, Flags: 0, Mask: fa, SID: "S-1-5-18"},
				{Type: allow, Flags: 0, Mask: fa, SID: "S-1-3-4"},
			},
			want: true,
		},
		{
			name:      "owner-sid-only-protected",
			protected: true,
			aces: []windowsDACLACE{
				{Type: allow, Flags: 0, Mask: fa, SID: userSID},
			},
			want: true,
		},
		{
			name:      "unprotected-dacl-rejected",
			protected: false,
			aces: []windowsDACLACE{
				{Type: allow, Flags: 0, Mask: fa, SID: "S-1-3-4"},
				{Type: allow, Flags: 0, Mask: fa, SID: "S-1-5-18"},
			},
			want: false,
		},
		{
			name:      "inherited-ace-flag-rejected",
			protected: true,
			aces: []windowsDACLACE{
				{Type: allow, Flags: inheritedFlag, Mask: fa, SID: userSID},
				{Type: allow, Flags: inheritedFlag, Mask: fa, SID: "S-1-5-18"},
			},
			want: false,
		},
		{
			name:      "administrators-ba-ace-rejected",
			protected: true,
			aces: []windowsDACLACE{
				{Type: allow, Flags: 0, Mask: fa, SID: "S-1-3-4"},
				{Type: allow, Flags: 0, Mask: fa, SID: "S-1-5-18"},
				{Type: allow, Flags: 0, Mask: fa, SID: "S-1-5-32-544"},
			},
			want: false,
		},
		{
			name:      "everyone-wd-ace-rejected",
			protected: true,
			aces: []windowsDACLACE{
				{Type: allow, Flags: 0, Mask: fa, SID: "S-1-3-4"},
				{Type: allow, Flags: 0, Mask: 0x00120089, SID: "S-1-1-0"},
			},
			want: false,
		},
		{
			name:      "system-only-without-owner-rejected",
			protected: true,
			aces: []windowsDACLACE{
				{Type: allow, Flags: 0, Mask: fa, SID: "S-1-5-18"},
			},
			want: false,
		},
		{
			name:      "deny-ace-rejected",
			protected: true,
			aces: []windowsDACLACE{
				{Type: deny, Flags: 0, Mask: fa, SID: "S-1-1-0"},
				{Type: allow, Flags: 0, Mask: fa, SID: "S-1-3-4"},
			},
			want: false,
		},
		{
			name:      "empty-dacl-rejected",
			protected: true,
			aces:      nil,
			want:      false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isValidWindowsTrustedProgramDACL(tc.protected, userSID, tc.aces); got != tc.want {
				t.Fatalf("isValidWindowsTrustedProgramDACL(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}

	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		t.Run("unix-rejects-group-or-world-readable-trusted-program", func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			exe, err = filepath.EvalSymlinks(exe)
			if err != nil {
				t.Fatal(err)
			}
			if err := registerProgram(root, exe); err != nil {
				t.Fatal(err)
			}
			registry := filepath.Join(root, "runtime", "trusted-programs", jsonDigest(exe)+".json")
			if _, err := readTrustedProgramFile(registry, 4096); err != nil {
				t.Fatalf("valid 0600 trusted-program rejected: %v", err)
			}
			if err := os.Chmod(registry, 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := readTrustedProgramFile(registry, 4096); err == nil {
				t.Fatal("0644 trusted-program file was accepted")
			}
			// Re-running registerProgram must heal an unprotected registration atomically.
			if err := registerProgram(root, exe); err != nil {
				t.Fatalf("registerProgram failed to re-protect registration: %v", err)
			}
			if _, err := readTrustedProgramFile(registry, 4096); err != nil {
				t.Fatalf("re-protected trusted-program still rejected: %v", err)
			}
		})
	}
}

func minimalSyntheticELF64X64() []byte {
	buf := make([]byte, 64)
	copy(buf[0:4], []byte{0x7f, 'E', 'L', 'F'})
	buf[4] = 2                                    // ELFCLASS64
	buf[5] = 1                                    // ELFDATA2LSB
	buf[6] = 1                                    // EV_CURRENT
	binary.LittleEndian.PutUint16(buf[16:18], 3)  // ET_DYN (PIE executable)
	binary.LittleEndian.PutUint16(buf[18:20], 62) // EM_X86_64
	binary.LittleEndian.PutUint32(buf[20:24], 1)  // EV_CURRENT
	binary.LittleEndian.PutUint16(buf[52:54], 64) // e_ehsize
	return buf
}

func minimalSyntheticPE64X64() []byte {
	// Minimal DOS header (0x40 bytes) + PE signature + COFF header (20 bytes) + PE32+ optional header (112 bytes).
	const peOffset = 0x40
	buf := make([]byte, peOffset+4+20+112)
	buf[0], buf[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(buf[0x3c:0x40], peOffset)
	copy(buf[peOffset:peOffset+4], []byte{'P', 'E', 0, 0})
	coff := peOffset + 4
	binary.LittleEndian.PutUint16(buf[coff:coff+2], 0x8664)     // IMAGE_FILE_MACHINE_AMD64
	binary.LittleEndian.PutUint16(buf[coff+2:coff+4], 0)        // NumberOfSections
	binary.LittleEndian.PutUint16(buf[coff+16:coff+18], 112)    // SizeOfOptionalHeader
	binary.LittleEndian.PutUint16(buf[coff+18:coff+20], 0x0002) // IMAGE_FILE_EXECUTABLE_IMAGE (not DLL)
	opt := coff + 20
	binary.LittleEndian.PutUint16(buf[opt:opt+2], 0x20b) // PE32+
	return buf
}

func buildSimulatedTargetV1Package(t *testing.T, target packageTarget, nativeBytes []byte, omitSQLite bool) (string, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	inv := programInventory{
		Version:      1,
		Release:      "v1",
		Platform:     target.Platform,
		Architecture: target.Architecture,
		Components:   testV1EngineComponents(),
	}
	put := func(name string, data []byte, executable bool) programFile {
		t.Helper()
		full := filepath.Join(base, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0600)
		if executable {
			mode = 0700
		}
		if err := os.WriteFile(full, data, mode); err != nil {
			t.Fatal(err)
		}
		row := programFile{Path: name, SHA256: bytesDigest(data), Size: int64(len(data)), Executable: executable}
		inv.Files = append(inv.Files, row)
		return row
	}
	for _, name := range []string{"starry-host-desktop", "starry-library-host", "starry-dsh-gateway"} {
		bin := target.programName(name)
		put(bin, nativeBytes, true)
		put(bin+".NOTICES", []byte("notices"), false)
	}
	const prefix = "components/v1/bin/"
	agent := agentInventory{
		Version:         1,
		Release:         inv.Release,
		Platform:        inv.Platform,
		Architecture:    inv.Architecture,
		BuiltinManifest: bytesDigest([]byte("skills")),
	}
	for _, name := range []string{"starry-cli", "starry-format-host", "starry-forge", "starry-prompt-preview"} {
		row := put(prefix+target.programName(name), nativeBytes, true)
		agent.Files = append(agent.Files, agentFile{row, "content-sha256:" + row.SHA256})
		agent.Notices = append(agent.Notices, put(row.Path+".NOTICES", []byte("notices"), false))
	}
	caps := put(prefix+"file-capabilities.json", v1JSON(t, map[string]any{
		"fileImportExport": true,
		"host":             target.programName("starry-format-host"),
	}), false)
	agent.Files = append(agent.Files, agentFile{programFile: caps})
	put("agent-components.json", v1JSON(t, agent), false)
	skill := put("skills/sample/SKILL.md", []byte("fixture"), false)
	skill.Path = "SKILL.md"
	put("builtin-skills-v1.json", v1JSON(t, map[string]any{
		"schema_version": 1,
		"release":        inv.Release,
		"skills":         []any{map[string]any{"stable_id": "sample", "files": []programFile{skill}}},
	}), false)
	for _, path := range []string{"identity/ailore.md", "identity/aivril.md", "models_dev_upstream_full.json"} {
		put(path, []byte("fixture"), false)
	}
	if !omitSQLite {
		if sqlite := sqliteProgramPath(inv.Platform); sqlite != "" {
			put(sqlite, []byte("sqlite-fixture"), false)
		}
	}
	compilerName := map[string]string{
		"linux":   "libstarry_prompt_compiler_ffi.so",
		"macos":   "libstarry_prompt_compiler_ffi.dylib",
		"windows": "starry_prompt_compiler_ffi.dll",
	}[inv.Platform]
	lib := put(compilerName, []byte("compiler-fixture"), false)
	inv.Compiler = &compilerReceipt{
		Version:    1,
		Provenance: "trusted_build_runtime_probe",
		Path:       compilerName,
		Size:       lib.Size,
		SHA256:     lib.SHA256,
		Revision:   strings.Repeat("a", 40),
		Content:    bytesDigest([]byte("source")),
		Build:      "48aa71f432b80f0a",
		ABI:        "1",
		Schema:     "starry-prompt-compiler-ffi-v1",
	}
	slice := inv
	slice.Files = []programFile{lib}
	put("workspace-compiler-ffi.json", v1JSON(t, slice), false)
	raw := v1JSON(t, inv)
	if err := os.WriteFile(filepath.Join(base, "workspace-programs.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return base, bytesDigest(raw)
}

func TestS1C4ManifestHardeningAndInstallTreeLayout(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix permissions test")
	}

	t.Run("rejects-retired-starry-workspace-host-notices-in-pinned-manifest", func(t *testing.T) {
		root, pin, _ := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
		inv, err := verifyProgramPackage(root, pin)
		if err != nil {
			t.Fatal(err)
		}
		name := "starry-workspace-host.NOTICES"
		data := []byte("retired notices")
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		inv.Files = append(inv.Files, programFile{Path: name, Size: int64(len(data)), SHA256: bytesDigest(data)})
		raw := v1JSON(t, inv)
		if err := os.WriteFile(filepath.Join(root, "workspace-programs.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := verifyProgramPackage(root, bytesDigest(raw)); err == nil {
			t.Fatal("retired starry-workspace-host.NOTICES was accepted in pinned manifest")
		}
	})

	t.Run("rejects-unexpected-extra-listed-file-in-pinned-manifest", func(t *testing.T) {
		root, pin, _ := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
		inv, err := verifyProgramPackage(root, pin)
		if err != nil {
			t.Fatal(err)
		}
		name := "unexpected-extra.dat"
		data := []byte("extra payload")
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		inv.Files = append(inv.Files, programFile{Path: name, Size: int64(len(data)), SHA256: bytesDigest(data)})
		raw := v1JSON(t, inv)
		if err := os.WriteFile(filepath.Join(root, "workspace-programs.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := verifyProgramPackage(root, bytesDigest(raw)); err == nil {
			t.Fatal("unexpected extra listed file in workspace-programs.json was accepted")
		}
	})

	t.Run("simulated-win-and-linux-bundled-manifests-and-gui-install-layouts", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			target   packageTarget
			binary   []byte
			guiFiles map[string][]byte
		}{
			{
				name:   "windows-x64",
				target: packageTarget{Platform: "windows", Architecture: "x64", GOOS: "windows", GOARCH: "amd64"},
				binary: minimalSyntheticPE64X64(),
				guiFiles: map[string][]byte{
					"starry.exe":                minimalSyntheticPE64X64(),
					"flutter_windows.dll":       []byte("flutter-dll"),
					"window_manager_plugin.dll": []byte("plugin-dll"),
					"WebView2Loader.dll":        []byte("webview2-dll"),
					"data/icudtl.dat":           []byte("icu"),
					"data/app.so":               []byte("app-so"),
					"data/harness_resources/resource-manifest.json": []byte(`{}`),
				},
			},
			{
				name:   "linux-x64",
				target: packageTarget{Platform: "linux", Architecture: "x64", GOOS: "linux", GOARCH: "amd64"},
				binary: minimalSyntheticELF64X64(),
				guiFiles: map[string][]byte{
					"starry":                               minimalSyntheticELF64X64(),
					"lib/libflutter_linux_gtk.so":          []byte("flutter-so"),
					"lib/libapp.so":                        []byte("app-so"),
					"lib/libwindow_manager_plugin.so":      []byte("plugin-so"),
					"data/icudtl.dat":                      []byte("icu"),
					"data/flutter_assets/AssetManifest.pb": []byte("assets"),
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				// 1. Dedicated standalone distribution (with explicit SQLite + PE/ELF binaries) passes.
				base, pin := buildSimulatedTargetV1Package(t, tc.target, tc.binary, false)
				inv, err := verifyProgramPackageForTarget(base, pin, tc.target)
				if err != nil {
					t.Fatalf("dedicated %s distribution rejected: %v", tc.name, err)
				}

				// 2. Omitting SQLite library (sqlite3.dll / lib/libsqlite3.so) fails closed.
				noSQLiteBase, noSQLitePin := buildSimulatedTargetV1Package(t, tc.target, tc.binary, true)
				if _, err := verifyProgramPackageForTarget(noSQLiteBase, noSQLitePin, tc.target); err == nil {
					t.Fatalf("%s distribution without explicit SQLite was accepted", tc.name)
				}

				// 3. Case-folded duplicate path in manifest fails closed (Windows NTFS safety).
				dupBase, _ := buildSimulatedTargetV1Package(t, tc.target, tc.binary, false)
				dupInv := inv
				dupInv.Files = append(append([]programFile(nil), inv.Files...), programFile{
					Path:   strings.ToUpper(inv.Files[0].Path),
					SHA256: inv.Files[0].SHA256,
					Size:   inv.Files[0].Size,
				})
				dupRaw := v1JSON(t, dupInv)
				if err := os.WriteFile(filepath.Join(dupBase, "workspace-programs.json"), dupRaw, 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := verifyProgramPackageForTarget(dupBase, bytesDigest(dupRaw), tc.target); err == nil {
					t.Fatalf("%s case-folded duplicate manifest path was accepted", tc.name)
				}

				// 4. Dedicated subdir inside GUI root (matching macOS StarryService/bin) passes strictly.
				guiRoot, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(guiRoot, 0700); err != nil {
					t.Fatal(err)
				}
				for rel, content := range tc.guiFiles {
					full := filepath.Join(guiRoot, filepath.FromSlash(rel))
					if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, content, 0600); err != nil {
						t.Fatal(err)
					}
				}
				isolatedSubdir := filepath.Join(guiRoot, "StarryService", "bin")
				if err := os.MkdirAll(filepath.Dir(isolatedSubdir), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(base, isolatedSubdir); err != nil {
					t.Fatal(err)
				}
				if _, err := verifyProgramPackageForTarget(isolatedSubdir, pin, tc.target); err != nil {
					t.Fatalf("%s dedicated subdir GUI install tree rejected: %v", tc.name, err)
				}

				// 5. Same-directory CMake GUI install layout is strictly rejected without weakening verification.
				sameDirBase, sameDirPin := buildSimulatedTargetV1Package(t, tc.target, tc.binary, false)
				for rel, content := range tc.guiFiles {
					full := filepath.Join(sameDirBase, filepath.FromSlash(rel))
					if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, content, 0600); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := verifyProgramPackageForTarget(sameDirBase, sameDirPin, tc.target); err == nil || !strings.Contains(err.Error(), "unlisted file") {
					t.Fatalf("%s same-dir GUI tree should be strictly rejected with unlisted file, got %v", tc.name, err)
				}
			})
		}
	})

	t.Run("native-packagedHostInventory-rejects-same-dir-gui-and-accepts-dedicated-subdir", func(t *testing.T) {
		base, pin, cliExe := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
		if err := os.WriteFile(filepath.Join(base, "flutter_windows.dll"), []byte("unlisted"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := packagedHostInventory(cliExe, pin); err == nil || !strings.Contains(err.Error(), "unlisted file") {
			t.Fatalf("packagedHostInventory must reject unlisted sibling GUI library, got %v", err)
		}

		guiRoot, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(guiRoot, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(guiRoot, "starry"), []byte("gui"), 0600); err != nil {
			t.Fatal(err)
		}
		distSrc, distPin, _ := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
		serviceDir := filepath.Join(guiRoot, "StarryService", "bin")
		if err := os.MkdirAll(filepath.Dir(serviceDir), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(distSrc, serviceDir); err != nil {
			t.Fatal(err)
		}
		isolatedCLI := filepath.Join(serviceDir, "components", "v1", "bin", programName("starry-cli"))
		resolvedBase, inv, err := packagedHostInventory(isolatedCLI, distPin)
		if err != nil || resolvedBase != serviceDir || inv.Release != "v1" {
			t.Fatalf("isolated subdir packagedHostInventory failed: base=%q release=%q err=%v", resolvedBase, inv.Release, err)
		}
	})
}
