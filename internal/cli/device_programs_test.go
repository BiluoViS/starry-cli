package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testLibraryComponents() map[string]any {
	return map[string]any{
		"release": "test",
		"service": map[string]any{"protocol": "starry-workspace", "version": 1},
		"data":    map[string]any{"workspace": 1, "conversation": 1, "authoring": 2, "resource_envelope": 1},
	}
}

const fixtureCompilerBuild = "48aa71f432b80f0a"

func writeProgramTestInventory(t *testing.T, root string, inv programInventory) string {
	t.Helper()
	raw, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, "workspace-programs.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return bytesDigest(raw)
}

// The receipt fixture verifies inventory and trusted identity consistency, not
// execution of a real compiled FFI library. The complete component inventory
// remains the same one used by the start/install tests.
func addCompilerTestInventory(t *testing.T, root string, inv *programInventory) {
	t.Helper()
	data := inv.Components["data"].(map[string]any)
	data["conversation"], data["authoring"] = 2, 4
	inv.Components["rust"] = map[string]any{"native_compiler": fixtureCompilerBuild}
	inv.Components["agent"] = map[string]any{"layout": 2}
	name := map[string]string{"linux": "libstarry_prompt_compiler_ffi.so", "macos": "libstarry_prompt_compiler_ffi.dylib", "windows": "starry_prompt_compiler_ffi.dll"}[inv.Platform]
	if name == "" {
		t.Fatal("unsupported fixture platform")
	}
	write := func(name string, raw []byte) programFile {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
		return programFile{Path: name, Size: int64(len(raw)), SHA256: bytesDigest(raw)}
	}
	lib := write(name, []byte("compiler inventory fixture; never execute"))
	inv.Compiler = &compilerReceipt{Version: 1, Provenance: "trusted_build_runtime_probe", Path: name,
		Size: lib.Size, SHA256: lib.SHA256, Revision: strings.Repeat("a", 40), Content: bytesDigest([]byte("source")),
		Build: fixtureCompilerBuild, ABI: "1", Schema: "starry-prompt-compiler-ffi-v1"}
	slice := *inv
	slice.Files = []programFile{lib}
	raw, err := json.Marshal(slice)
	if err != nil {
		t.Fatal(err)
	}
	inv.Files = append(inv.Files, lib, write("workspace-compiler-ffi.json", raw))
}

func TestCompilerInventoryRequiresExactDataPairAndMatchingSlice(t *testing.T) {
	root, pin := testNativePackage(t, "")
	inv, err := verifyProgramPackage(root, pin)
	if err != nil {
		t.Fatal(err)
	}
	data := inv.Components["data"].(map[string]any)
	data["conversation"] = 2
	if compatibleLibraryComponents(inv.Components) {
		t.Fatal("mixed data versions accepted")
	}
	data["authoring"] = 4
	if compatibleLibraryComponents(inv.Components) {
		t.Fatal("current data accepted without compiler identity")
	}
	inv.Components["rust"] = map[string]any{"native_compiler": fixtureCompilerBuild}
	inv.Components["agent"] = map[string]any{"layout": 2}
	check := func(want bool) {
		t.Helper()
		if _, err := verifyProgramPackage(root, writeProgramTestInventory(t, root, inv)); (err == nil) != want {
			t.Fatalf("wanted valid=%t, got %v", want, err)
		}
	}
	check(false)
	addCompilerTestInventory(t, root, &inv)
	check(true)
	inv.Compiler.Build = "0000000000000000"
	check(false)
	inv.Compiler.Build = fixtureCompilerBuild
	inv.Compiler.ABI = "2"
	check(false)
	inv.Compiler.ABI = "1"
	inv.Compiler.Revision = strings.Repeat("b", 40)
	check(false)
	inv.Compiler.Revision = strings.Repeat("a", 40)
	check(true)
	inv.Compiler = nil
	check(false)
}

func testNativePackage(t *testing.T, host string) (string, string) {
	t.Helper()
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
	var files []programFile
	inner := componentProgramInventory{
		Version: 1, Release: "v1", Platform: nativePackagePlatform(), Architecture: nativePackageArch(),
		BuiltinManifestSHA256: bytesDigest([]byte("fixture")),
	}
	write := func(name string, raw []byte, executable bool) programFile {
		target := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0600)
		if executable {
			mode = 0700
		}
		if err := os.WriteFile(target, raw, mode); err != nil {
			t.Fatal(err)
		}
		file := programFile{Path: name, Size: int64(len(raw)), SHA256: bytesDigest(raw), Executable: executable}
		files = append(files, file)
		return file
	}
	const prefix = "components/v1/bin/"
	for _, name := range []string{"starry-workspace-host", "starry-host-desktop", "starry-workspace-migrate"} {
		source := exe
		if name == "starry-workspace-host" && host != "" {
			source = host
		}
		raw, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		write(programName(name), raw, true)
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"starry-cli", "starry-format-host", "starry-forge", "starry-host-desktop"} {
		name = prefix + programName(name)
		file := write(name, raw, true)
		inner.Files = append(inner.Files, componentProgramFile{programFile: file, Version: "content-sha256:" + file.SHA256})
		inner.NoticeFiles = append(inner.NoticeFiles, write(name+".NOTICES", []byte("fixture notice"), false))
	}
	inner.Files = append(inner.Files, componentProgramFile{programFile: write(
		prefix+"file-capabilities.json", []byte("{\"fileImportExport\":true}"), false,
	)})
	innerRaw, err := json.Marshal(inner)
	if err != nil {
		t.Fatal(err)
	}
	write("agent-components.json", innerRaw, false)
	write("identity/ailore.md", []byte("fixture identity"), false)
	if runtime.GOOS == "linux" {
		write("lib/libsqlite3.so", []byte("isolated non-executed SQLite fixture"), false)
	} else if runtime.GOOS == "windows" {
		write("sqlite3.dll", []byte("isolated non-executed SQLite fixture"), false)
	}
	raw, err = json.Marshal(programInventory{
		Version: 1, Release: "v1", Platform: nativePackagePlatform(), Architecture: nativePackageArch(),
		Components: testLibraryComponents(), Files: files,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "workspace-programs.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return root, bytesDigest(raw)
}

func TestForgePreviewComponentInventoriesAreConsistent(t *testing.T) {
	const prefix = "components/v1/bin/"
	companion := prefix + programName("starry-host-desktop")
	for _, scenario := range []string{"valid", "outer nonexecutable", "inner nonexecutable", "missing outer companion",
		"missing inner companion", "different inner digest", "unlisted inner path", "outer-only nested file", "different nested runtime bytes"} {
		t.Run(scenario, func(t *testing.T) {
			source, _ := testNativePackage(t, "")
			outerPath := filepath.Join(source, "workspace-programs.json")
			innerPath := filepath.Join(source, "agent-components.json")
			outerRaw, err := os.ReadFile(outerPath)
			if err != nil {
				t.Fatal(err)
			}
			innerRaw, err := os.ReadFile(innerPath)
			if err != nil {
				t.Fatal(err)
			}
			var outer programInventory
			var inner componentProgramInventory
			if json.Unmarshal(outerRaw, &outer) != nil || json.Unmarshal(innerRaw, &inner) != nil {
				t.Fatal("cannot read fixture inventories")
			}
			for n, file := range outer.Files {
				if file.Path == companion {
					switch scenario {
					case "outer nonexecutable":
						outer.Files[n].Executable = false
					case "missing outer companion":
						outer.Files = append(outer.Files[:n], outer.Files[n+1:]...)
						if err := os.Remove(filepath.Join(source, filepath.FromSlash(companion))); err != nil {
							t.Fatal(err)
						}
					}
					break
				}
			}
			for n, file := range inner.Files {
				if file.Path == companion {
					switch scenario {
					case "inner nonexecutable":
						inner.Files[n].Executable = false
					case "missing inner companion":
						inner.Files = append(inner.Files[:n], inner.Files[n+1:]...)
					case "different inner digest":
						inner.Files[n].SHA256 = bytesDigest([]byte("different"))
					case "unlisted inner path":
						inner.Files[n].Path = prefix + "other"
					}
					break
				}
			}
			if scenario == "different nested runtime bytes" {
				// Both inventories agree, but the companion is not the root
				// runtime. A native image with trailing fixture data remains
				// an executable image; do not execute this changed fixture.
				path := filepath.Join(source, filepath.FromSlash(companion))
				value, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				value = append(value, 1)
				if err := os.WriteFile(path, value, 0700); err != nil {
					t.Fatal(err)
				}
				for n, file := range outer.Files {
					if file.Path == companion {
						outer.Files[n].Size = int64(len(value))
						outer.Files[n].SHA256 = bytesDigest(value)
					}
				}
				for n, file := range inner.Files {
					if file.Path == companion {
						inner.Files[n].Size = int64(len(value))
						inner.Files[n].SHA256 = bytesDigest(value)
						inner.Files[n].Version = "content-sha256:" + bytesDigest(value)
					}
				}
			}
			if scenario == "outer-only nested file" {
				name := prefix + "other"
				value := []byte("unexpected artifact")
				if err := os.WriteFile(filepath.Join(source, filepath.FromSlash(name)), value, 0600); err != nil {
					t.Fatal(err)
				}
				outer.Files = append(outer.Files, programFile{
					Path: name, Size: int64(len(value)), SHA256: bytesDigest(value),
				})
			}
			innerRaw, err = json.Marshal(inner)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(innerPath, innerRaw, 0600); err != nil {
				t.Fatal(err)
			}
			listed := map[string]programFile{}
			for n, file := range outer.Files {
				if file.Path == "agent-components.json" {
					file.Size = int64(len(innerRaw))
					file.SHA256 = bytesDigest(innerRaw)
					outer.Files[n] = file
				}
				listed[file.Path] = file
			}
			outerRaw, err = json.Marshal(outer)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(outerPath, outerRaw, 0600); err != nil {
				t.Fatal(err)
			}
			// The inner/outer contract must reject these even with matching
			// trusted outer digest; this check is independent of OS execution bits.
			err = verifyComponentProgramInventory(source, outer, listed)
			if (scenario == "valid") != (err == nil) {
				t.Fatalf("unexpected manifest verification outcome: %v", err)
			}
			if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
				return
			}
			directory, err := managedProgramRoot(filepath.Join(t.TempDir(), "programs"))
			if err != nil {
				t.Fatal(err)
			}
			result, err := installProgramPackage(context.Background(), source, bytesDigest(outerRaw), directory, true)
			if scenario == "valid" {
				if err != nil {
					t.Fatal(err)
				}
				installed := filepath.Join(result.Directory, filepath.FromSlash(companion))
				st, err := os.Stat(installed)
				if err != nil || st.Mode().Perm() != 0700 {
					t.Fatalf("published companion lacks private executable mode: %v, %v", st, err)
				}
			} else {
				if err == nil {
					t.Fatal("invalid paired inventory installed")
				}
				if _, err := os.Stat(filepath.Join(directory, "active.json")); !os.IsNotExist(err) {
					t.Fatal("failed verification published an active pointer")
				}
			}
		})
	}
}

func TestCompletePackageInstallIsAtomicAndRejectsUnlistedOrChangedAssets(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("native protected process path")
	}
	source, pin := testNativePackage(t, "")
	directory, err := managedProgramRoot(filepath.Join(t.TempDir(), "programs"))
	if err != nil {
		t.Fatal(err)
	}
	result, err := installProgramPackage(context.Background(), source, pin, directory, true)
	if err != nil {
		t.Fatal(err)
	}
	if result.Directory == source {
		t.Fatal("installation reused the mutable source")
	}
	before, err := os.ReadFile(filepath.Join(directory, "active.json"))
	if err != nil {
		t.Fatal(err)
	}
	asset := filepath.Join(source, "identity/ailore.md")
	if err := os.WriteFile(asset, []byte("changed asset"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := installProgramPackage(context.Background(), source, pin, directory, true); err == nil {
		t.Fatal("changed nested asset accepted")
	}
	after, _ := os.ReadFile(filepath.Join(directory, "active.json"))
	if !bytes.Equal(before, after) {
		t.Fatal("failed install changed the active pointer")
	}
	if _, err := activeProgramPackage(directory); err != nil {
		t.Fatal("failed source install damaged existing programs", err)
	}
	unlisted := filepath.Join(result.Directory, "unexpected.so")
	if err := os.WriteFile(unlisted, []byte("unexpected"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := activeProgramPackage(directory); err == nil {
		t.Fatal("unlisted dynamic library accepted")
	}
}

// realCLITestDistribution selects the same verified package in lifecycle and content tests.
func realCLITestDistribution(t *testing.T) (string, string, string) {
	t.Helper()
	distribution := os.Getenv("STARRY_WORKSPACE_TEST_DISTRIBUTION")
	host, cli := os.Getenv("STARRY_WORKSPACE_HOST_TEST_EXECUTABLE"), os.Getenv("STARRY_DEVICE_CLI_TEST_EXECUTABLE")
	var packageSource, packageDigest string
	if distribution != "" {
		packageSource = distribution
		raw, err := os.ReadFile(filepath.Join(distribution, "workspace-programs.json"))
		if err != nil {
			t.Fatal(err)
		}
		packageDigest = bytesDigest(raw)
		inventory, err := verifyProgramPackage(distribution, packageDigest)
		if err != nil {
			t.Fatal(err)
		}
		cli = filepath.Join(distribution, "components", inventory.Release, "bin", programName("starry-cli"))
		t.Logf("validated complete distribution: %s; %d files", packageDigest, len(inventory.Files))
	} else if filepath.IsAbs(host) && filepath.IsAbs(cli) {
		packageSource, packageDigest = testNativePackage(t, host)
	} else {
		t.Skip("requires current real CLI and AOT Host")
	}
	return packageSource, packageDigest, cli
}

func TestRealCLITestDistributionUsesVerifiedCompleteInventory(t *testing.T) {
	root, pin := testNativePackage(t, "")
	t.Setenv("STARRY_WORKSPACE_TEST_DISTRIBUTION", root)
	t.Setenv("STARRY_WORKSPACE_HOST_TEST_EXECUTABLE", filepath.Join(root, "must-not-use-host"))
	t.Setenv("STARRY_DEVICE_CLI_TEST_EXECUTABLE", filepath.Join(root, "must-not-use-cli"))
	source, digest, cli := realCLITestDistribution(t)
	if source != root || digest != pin || cli != filepath.Join(root, "components", "v1", "bin", programName("starry-cli")) {
		t.Fatal("supplied verified distribution was not the sole selected test package")
	}
}
