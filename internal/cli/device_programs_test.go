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

func TestCompilerInventoryRequiresExactV1PairAndMatchingSlice(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("native protected process path")
	}
	if compatibleLibraryComponents(testLibraryComponents()) {
		t.Fatal("retired legacy starry-workspace components must be rejected")
	}
	root, pin, _ := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
	inv, err := verifyProgramPackage(root, pin)
	if err != nil {
		t.Fatal(err)
	}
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
	check(true)
	origBuild := inv.Compiler.Build
	inv.Compiler.Build = "0000000000000000"
	check(false)
	inv.Compiler.Build = origBuild
	inv.Compiler.ABI = "2"
	check(false)
	inv.Compiler.ABI = "1"
	inv.Compiler.Revision = strings.Repeat("b", 40)
	check(false)
	inv.Compiler.Revision = strings.Repeat("a", 40)
	inv.Compiler = nil
	check(false)
}

func testNativePackage(t *testing.T, _ string) (string, string) {
	t.Helper()
	root, pin, _ := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
	return root, pin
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
func realCLITestDistribution(t *testing.T) (string, string, string, bool) {
	t.Helper()
	distribution := os.Getenv("STARRY_WORKSPACE_TEST_DISTRIBUTION")
	host, cli := os.Getenv("STARRY_WORKSPACE_HOST_TEST_EXECUTABLE"), os.Getenv("STARRY_DEVICE_CLI_TEST_EXECUTABLE")
	if distribution != "" || host != "" || cli != "" || os.Getenv("STARRY_WORKSPACE_TEST_COMPILER_DISTRIBUTION") != "" {
		if err := deviceTestIsolation(); err != nil {
			t.Fatal(err)
		}
	}
	var v1 bool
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
		v1 = isV1RustHostInventory(inventory)
		cli = filepath.Join(distribution, "components", inventory.Release, "bin", programName("starry-cli"))
		t.Logf("validated complete distribution: %s; %d files", packageDigest, len(inventory.Files))
	} else if filepath.IsAbs(host) && filepath.IsAbs(cli) {
		packageSource, packageDigest = testNativePackage(t, host)
	} else if host != "" || cli != "" || os.Getenv("STARRY_WORKSPACE_TEST_COMPILER_DISTRIBUTION") != "" {
		t.Fatal("provide both standalone Host and CLI as absolute paths")
	} else {
		t.Skip("requires current real CLI and AOT Host")
	}
	return packageSource, packageDigest, cli, v1
}

func TestRetiredProgramRejectedEvenWithPinnedManifest(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("native protected process path")
	}
	for _, retired := range []string{"starry-workspace-migrate", "starry-workspace-host"} {
		t.Run(retired, func(t *testing.T) {
			root, pin, _ := buildTestV1TwoPartyPackage(t, testV1EngineComponents(), false)
			inv, err := verifyProgramPackage(root, pin)
			if err != nil {
				t.Fatal(err)
			}
			name := programName(retired)
			data := []byte("inert")
			if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
				t.Fatal(err)
			}
			inv.Files = append(inv.Files, programFile{Path: name, Size: int64(len(data)), SHA256: bytesDigest(data)})
			raw := v1JSON(t, inv)
			if err := os.WriteFile(filepath.Join(root, "workspace-programs.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := verifyProgramPackage(root, bytesDigest(raw)); err == nil {
				t.Fatalf("expected rejection of listed retired program %s", retired)
			}
		})
	}
}

func TestServiceInventoryNeedsBothHostsAndAllCLITools(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("native protected process path")
	}
	root, pin := testNativePackage(t, "")
	complete, err := verifyProgramPackage(root, pin)
	if err != nil {
		t.Fatal(err)
	}
	for i, file := range complete.Files {
		if !file.Executable {
			continue
		}
		t.Run(filepath.Base(file.Path), func(t *testing.T) {
			source := filepath.Join(root, filepath.FromSlash(file.Path))
			saved := filepath.Join(t.TempDir(), filepath.Base(file.Path))
			if err := os.Rename(source, saved); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Rename(saved, source); err != nil {
					t.Error(err)
				}
			})
			inv := complete
			inv.Files = append(complete.Files[:i:i], complete.Files[i+1:]...)
			raw := v1JSON(t, inv)
			if err := os.WriteFile(filepath.Join(root, "workspace-programs.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := verifyProgramPackage(root, bytesDigest(raw)); err == nil {
				t.Fatal("incomplete service package accepted")
			}
		})
	}
}
