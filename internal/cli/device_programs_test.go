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

func TestCompilerInventoryRequiresExactDataPairAndMatchingSlice(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("native protected process path")
	}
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
	build := "48aa71f432b80f0a"
	inv.Components["rust"] = map[string]any{"native_compiler": build}
	inv.Components["agent"] = map[string]any{"layout": 2}
	write := func(name string, raw []byte) programFile {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
		return programFile{Path: name, Size: int64(len(raw)), SHA256: bytesDigest(raw)}
	}
	check := func(want bool) {
		t.Helper()
		raw, err := json.Marshal(inv)
		if err != nil {
			t.Fatal(err)
		}
		file := write("workspace-programs.json", raw)
		if _, err := verifyProgramPackage(root, file.SHA256); (err == nil) != want {
			t.Fatalf("wanted valid=%t, got %v", want, err)
		}
	}
	check(false)
	name := "libstarry_prompt_compiler_ffi.so"
	if runtime.GOOS == "darwin" {
		name = "libstarry_prompt_compiler_ffi.dylib"
	}
	lib := write(name, []byte("compiler inventory fixture"))
	inv.Compiler = &compilerReceipt{Version: 1, Provenance: "trusted_build_runtime_probe", Path: name, Size: lib.Size, SHA256: lib.SHA256, Revision: strings.Repeat("a", 40), Content: bytesDigest([]byte("source")), Build: build, ABI: "1", Schema: "starry-prompt-compiler-ffi-v1"}
	slice := inv
	slice.Files = []programFile{lib}
	raw, err := json.Marshal(slice)
	if err != nil {
		t.Fatal(err)
	}
	inv.Files = append(inv.Files, lib, write("workspace-compiler-ffi.json", raw))
	check(true)
	inv.Compiler.Build = "0000000000000000"
	check(false)
	inv.Compiler.Build = build
	inv.Compiler.ABI = "2"
	check(false)
	inv.Compiler.ABI = "1"
	inv.Compiler.Revision = strings.Repeat("b", 40)
	check(false)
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
	for _, name := range []string{"starry-workspace-host", "starry-host-desktop", "starry-workspace-migrate",
		"components/v1/bin/starry-cli", "components/v1/bin/starry-format-host", "components/v1/bin/starry-forge", "identity/ailore.md"} {
		source := exe
		if name == "starry-workspace-host" && host != "" {
			source = host
		}
		raw, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, raw, 0700); err != nil {
			t.Fatal(err)
		}
		files = append(files, programFile{Path: name, Size: int64(len(raw)), SHA256: bytesDigest(raw), Executable: name != "identity/ailore.md"})
	}
	if runtime.GOOS == "linux" {
		if err := os.MkdirAll(filepath.Join(root, "lib"), 0700); err != nil {
			t.Fatal(err)
		}
		raw := []byte("isolated non-executed SQLite fixture")
		if err := os.WriteFile(filepath.Join(root, "lib/libsqlite3.so"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		files = append(files, programFile{Path: "lib/libsqlite3.so", Size: int64(len(raw)), SHA256: bytesDigest(raw)})
	}
	raw, err := json.Marshal(programInventory{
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
