package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

type programFile struct {
	Path       string `json:"path"`
	SHA256     string `json:"sha256"`
	Size       int64  `json:"size"`
	Executable bool   `json:"executable"`
}

type programInventory struct {
	Compiler     *compilerReceipt `json:"compiler_ffi_receipt,omitempty"`
	Version      int              `json:"schema_version"`
	Release      string           `json:"release"`
	Platform     string           `json:"platform"`
	Architecture string           `json:"architecture"`
	Components   map[string]any   `json:"components"`
	Files        []programFile    `json:"files"`
}

type compilerReceipt struct {
	Version    int    `json:"schema_version"`
	Provenance string `json:"provenance"`
	Path       string `json:"path"`
	SHA256     string `json:"sha256"`
	Size       int64  `json:"size"`
	Revision   string `json:"compiler_revision"`
	Content    string `json:"compiler_content_sha256"`
	Build      string `json:"core_build_id"`
	ABI        string `json:"ffi_abi_version"`
	Schema     string `json:"schema_digest"`
}

func validLowerHex(s string, length int) bool {
	if len(s) != length || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func verifyCompilerInventory(directory string, inventory programInventory, listed map[string]programFile) error {
	const manifest = "workspace-compiler-ffi.json"
	fail := errors.New("Workspace compiler receipt or library differs from inventory")
	data, _ := inventory.Components["data"].(map[string]any)
	if componentVersion(data["conversation"], 1) {
		// Released v1.1.0 installations predate the native compiler receipt.
		if inventory.Compiler != nil || listed[manifest].Path != "" {
			return fail
		}
		return nil
	}
	name := map[string]string{"linux": "libstarry_prompt_compiler_ffi.so", "macos": "libstarry_prompt_compiler_ffi.dylib", "windows": "starry_prompt_compiler_ffi.dll"}[inventory.Platform]
	lib := listed[name]
	r := inventory.Compiler
	rust, _ := inventory.Components["rust"].(map[string]any)
	if name == "" || r == nil || r.Version != 1 || r.Provenance != "trusted_build_runtime_probe" ||
		r.Path != name || lib.Size <= 0 || lib.Executable || r.Size != lib.Size || r.SHA256 != lib.SHA256 ||
		!validLowerHex(r.Revision, 40) || !validDigest(r.Content) || !validLowerHex(r.Build, 16) ||
		r.Build != rust["native_compiler"] || r.ABI != "1" || r.Schema != "starry-prompt-compiler-ffi-v1" ||
		listed[manifest].Size <= 0 || listed[manifest].Executable {
		return fail
	}
	raw, err := smallRegular(filepath.Join(directory, manifest), 8<<20)
	var slice programInventory
	inventory.Files = []programFile{lib}
	if err != nil || bytesDigest(raw) != listed[manifest].SHA256 ||
		transport.DecodeInputBounded(raw, &slice, 8<<20) != nil || jsonDigest(slice) != jsonDigest(inventory) {
		return fail
	}
	return nil
}

type installedPrograms struct {
	Directory string `json:"directory"`
	Digest    string `json:"programs_sha256"`
}

func nativePackagePlatform() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

func nativePackageArch() string {
	if runtime.GOARCH == "amd64" {
		return "x64"
	}
	return runtime.GOARCH
}

func programName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func jsonDigest(value any) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	return bytesDigest(bytes.TrimSuffix(buffer.Bytes(), []byte("\n")))
}

func bytesDigest(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func validDigest(value string) bool {
	return validLowerHex(value, 64)
}

func verifyNativeProgram(file string) error {
	fail := errors.New("workspace program has an incompatible native image")
	switch runtime.GOOS {
	case "darwin":
		image, err := macho.Open(file)
		if err != nil {
			return fail
		}
		defer image.Close()
		expected := macho.CpuArm64
		if runtime.GOARCH == "amd64" {
			expected = macho.CpuAmd64
		}
		if image.Cpu != expected || image.Type != macho.TypeExec {
			return fail
		}
		libraries, err := image.ImportedLibraries()
		if err != nil {
			return fail
		}
		for _, library := range libraries {
			if !strings.HasPrefix(library, "/usr/lib/") && !strings.HasPrefix(library, "/System/Library/") {
				return errors.New("Workspace executable depends on an unapproved external library")
			}
		}
		if err := exec.Command("/usr/bin/codesign", "--verify", "--strict", file).Run(); err != nil {
			return errors.New("Workspace executable signature verification failed")
		}
	case "linux":
		image, err := elf.Open(file)
		if err != nil {
			return fail
		}
		defer image.Close()
		expected := elf.EM_AARCH64
		if runtime.GOARCH == "amd64" {
			expected = elf.EM_X86_64
		}
		if image.Machine != expected || image.Class != elf.ELFCLASS64 ||
			(image.Type != elf.ET_EXEC && image.Type != elf.ET_DYN) {
			return fail
		}
	case "windows":
		image, err := pe.Open(file)
		if err != nil {
			return fail
		}
		defer image.Close()
		expected := uint16(pe.IMAGE_FILE_MACHINE_ARM64)
		if runtime.GOARCH == "amd64" {
			expected = pe.IMAGE_FILE_MACHINE_AMD64
		}
		if image.Machine != expected || image.Characteristics&pe.IMAGE_FILE_DLL != 0 {
			return fail
		}
	default:
		return fail
	}
	return nil
}

// The trusted digest covers the complete inventory, including libraries,
// notices, nested executables and immutable startup assets.
func verifyProgramPackage(directory, pin string) (programInventory, error) {
	var inventory programInventory
	if !validDigest(pin) || !filepath.IsAbs(directory) || !plainPath(directory) || !safeHostTree(directory) {
		return inventory, errors.New("provide a protected native package and trusted inventory digest")
	}
	raw, err := smallRegular(filepath.Join(directory, "workspace-programs.json"), 8<<20)
	if err != nil || bytesDigest(raw) != pin || transport.DecodeInputBounded(raw, &inventory, 8<<20) != nil ||
		inventory.Version != 1 || inventory.Release == "" || strings.ContainsAny(inventory.Release, "/\\:") ||
		inventory.Platform != nativePackagePlatform() || inventory.Architecture != nativePackageArch() ||
		!compatibleLibraryComponents(inventory.Components) || len(inventory.Files) == 0 || len(inventory.Files) > 50000 {
		return inventory, errors.New("incomplete or incompatible Workspace program inventory")
	}
	listed := map[string]programFile{}
	var total int64
	for _, entry := range inventory.Files {
		relative := filepath.FromSlash(entry.Path)
		if entry.Path == "" || strings.ContainsAny(entry.Path, "\\:\x00") || filepath.IsAbs(relative) ||
			filepath.ToSlash(filepath.Clean(relative)) != entry.Path || entry.Path == ".." ||
			strings.HasPrefix(entry.Path, "../") || entry.Path == "workspace-programs.json" ||
			!validDigest(entry.SHA256) || entry.Size < 0 || entry.Size > 2<<30 {
			return inventory, errors.New("invalid Workspace inventory file")
		}
		if _, duplicate := listed[entry.Path]; duplicate {
			return inventory, errors.New("duplicate Workspace inventory file")
		}
		total += entry.Size
		if total > 4<<30 {
			return inventory, errors.New("Workspace distribution exceeds size budget")
		}
		target := filepath.Join(directory, relative)
		st, err := os.Lstat(target)
		if err != nil || !st.Mode().IsRegular() || st.Size() != entry.Size || !safeHostTree(target) ||
			(entry.Executable && runtime.GOOS != "windows" && st.Mode().Perm()&0111 == 0) {
			return inventory, errors.New("Workspace inventory file is missing, redirected or unprotected")
		}
		file, err := os.Open(target)
		if err != nil {
			return inventory, errors.New("Workspace inventory file unavailable")
		}
		hash := sha256.New()
		n, readErr := io.Copy(hash, io.LimitReader(file, entry.Size+1))
		_ = file.Close()
		if readErr != nil || n != entry.Size || hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
			return inventory, errors.New("Workspace inventory file digest mismatch")
		}
		if entry.Executable {
			if err := verifyNativeProgram(target); err != nil {
				return inventory, err
			}
		}
		listed[entry.Path] = entry
	}
	err = filepath.WalkDir(directory, func(p string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.Type()&os.ModeSymlink != 0 {
			return errors.New("Workspace package contains redirected files")
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(directory, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(relative)
		if _, ok := listed[key]; key != "workspace-programs.json" && !ok {
			return errors.New("Workspace package contains an unlisted file")
		}
		return nil
	})
	if err != nil {
		return inventory, err
	}
	for _, name := range []string{"starry-workspace-host", "starry-host-desktop", "starry-workspace-migrate"} {
		if entry, ok := listed[programName(name)]; !ok || !entry.Executable || entry.Size == 0 {
			return inventory, errors.New("Workspace package lacks a required service component")
		}
	}
	for _, name := range []string{"starry-cli", "starry-format-host", "starry-forge", "starry-host-desktop"} {
		path := "components/" + inventory.Release + "/bin/" + programName(name)
		if entry, ok := listed[path]; !ok || !entry.Executable || entry.Size == 0 {
			return inventory, errors.New("Workspace package lacks its complete CLI components")
		}
	}
	library := ""
	if runtime.GOOS == "windows" {
		library = "sqlite3.dll"
	} else if runtime.GOOS == "linux" {
		library = "lib/libsqlite3.so"
	}
	if library != "" {
		if entry, ok := listed[library]; !ok || entry.Size == 0 {
			return inventory, errors.New("Workspace package lacks its explicit SQLite library")
		}
	}
	if err := verifyComponentProgramInventory(directory, inventory, listed); err != nil {
		return inventory, err
	}
	return inventory, verifyCompilerInventory(directory, inventory, listed)
}

// The component loader consumes its own manifest rather than workspace-programs.json.
// Keep the two inventories identical for every component file so installation
// permissions and native-image/signature validation cannot disagree with startup.
type componentProgramFile struct {
	programFile
	Version string `json:"version"`
}

type componentProgramInventory struct {
	Version               int                    `json:"schema_version"`
	Release               string                 `json:"release"`
	Platform              string                 `json:"platform"`
	Architecture          string                 `json:"architecture"`
	BuiltinManifestSHA256 string                 `json:"builtin_manifest_sha256"`
	Files                 []componentProgramFile `json:"files"`
	NoticeFiles           []programFile          `json:"notice_files"`
}

func verifyComponentProgramInventory(directory string, outer programInventory, listed map[string]programFile) error {
	fail := errors.New("Workspace component and program inventories disagree")
	entry, ok := listed["agent-components.json"]
	if !ok || entry.Executable || entry.Size == 0 {
		return fail
	}
	raw, err := smallRegular(filepath.Join(directory, entry.Path), 8<<20)
	var inner componentProgramInventory
	if err != nil || int64(len(raw)) != entry.Size || bytesDigest(raw) != entry.SHA256 ||
		transport.DecodeInputBounded(raw, &inner, 8<<20) != nil ||
		inner.Version != 1 || inner.Release != outer.Release ||
		inner.Platform != outer.Platform || inner.Architecture != outer.Architecture ||
		!validDigest(inner.BuiltinManifestSHA256) {
		return fail
	}
	prefix := "components/" + outer.Release + "/bin/"
	required := map[string]bool{prefix + "file-capabilities.json": false}
	for _, name := range []string{"starry-cli", "starry-format-host", "starry-forge", "starry-host-desktop"} {
		required[prefix+programName(name)] = true
	}
	seen := map[string]bool{}
	for _, component := range inner.Files {
		file := component.programFile
		executable, known := required[file.Path]
		if !known || seen[file.Path] || executable != file.Executable || listed[file.Path] != file {
			return fail
		}
		seen[file.Path] = true
	}
	if len(seen) != len(required) {
		return fail
	}
	for _, notice := range inner.NoticeFiles {
		if notice.Executable || !strings.HasPrefix(notice.Path, prefix) ||
			!strings.HasSuffix(notice.Path, ".NOTICES") || seen[notice.Path] || listed[notice.Path] != notice {
			return fail
		}
		seen[notice.Path] = true
	}
	for path := range listed {
		if strings.HasPrefix(path, prefix) && !seen[path] {
			return fail
		}
	}
	// The desktop runtime is copied both to the workspace root and alongside
	// Forge. The paired preview must be exactly the root runtime shipped.
	root := listed[programName("starry-host-desktop")]
	nested := listed[prefix+programName("starry-host-desktop")]
	if root.SHA256 != nested.SHA256 || root.Size != nested.Size {
		return fail
	}
	return nil
}

func compatibleLibraryComponents(components map[string]any) bool {
	service, ok := components["service"].(map[string]any)
	if !ok || service["protocol"] != "starry-workspace" || !componentVersion(service["version"], 1) {
		return false
	}
	data, ok := components["data"].(map[string]any)
	if !ok || len(data) != 4 || !componentVersion(data["workspace"], 1) || !componentVersion(data["resource_envelope"], 1) {
		return false
	}
	if componentVersion(data["conversation"], 1) && componentVersion(data["authoring"], 2) {
		return true
	}
	agent, _ := components["agent"].(map[string]any)
	rust, _ := components["rust"].(map[string]any)
	build, _ := rust["native_compiler"].(string)
	return componentVersion(data["conversation"], 2) && componentVersion(data["authoring"], 4) &&
		componentVersion(agent["layout"], 2) && validLowerHex(build, 16)
}

func componentVersion(value any, version int) bool {
	raw, err := json.Marshal(value)
	return err == nil && string(raw) == strconv.Itoa(version)
}

func managedProgramRoot(explicit string) (string, error) {
	if explicit == "" {
		config, err := os.UserConfigDir()
		if err != nil {
			return "", errors.New("cannot locate user program directory")
		}
		explicit = filepath.Join(config, "starry-workspace", "programs")
	}
	if !filepath.IsAbs(explicit) || filepath.Clean(explicit) != explicit {
		return "", errors.New("program directory must be absolute")
	}
	if err := os.MkdirAll(explicit, 0700); err != nil {
		return "", errors.New("cannot create managed program directory")
	}
	resolved, err := filepath.EvalSymlinks(explicit)
	if err != nil || !safeHostTree(resolved) {
		return "", errors.New("managed program directory is not protected")
	}
	if !privateHostPath(resolved) {
		return "", errors.New("managed program directory requires private permissions")
	}
	return resolved, nil
}

func writePrivateJSON(target string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(target), ".starry-publish-*")
	if err != nil {
		return errors.New("cannot stage protected file")
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(raw); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return errors.New("cannot persist protected file")
	}
	if err = os.Rename(file.Name(), target); err != nil {
		return errors.New("cannot publish protected file")
	}
	return syncProgramDirectory(filepath.Dir(target))
}

func syncProgramDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func installProgramPackage(ctx context.Context, source, pin, directory string, activate bool) (installedPrograms, error) {
	inventory, err := verifyProgramPackage(source, pin)
	if err != nil {
		return installedPrograms{}, err
	}
	target := filepath.Join(directory, pin)
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		if _, err := verifyProgramPackage(target, pin); err != nil {
			return installedPrograms{}, err
		}
	} else {
		stage, err := os.MkdirTemp(directory, ".package-*")
		if err != nil {
			return installedPrograms{}, errors.New("cannot stage Workspace distribution")
		}
		defer os.RemoveAll(stage)
		buffer := make([]byte, 64<<10)
		for _, entry := range inventory.Files {
			if err := ctx.Err(); err != nil {
				return installedPrograms{}, err
			}
			to := filepath.Join(stage, filepath.FromSlash(entry.Path))
			if err := os.MkdirAll(filepath.Dir(to), 0700); err != nil {
				return installedPrograms{}, err
			}
			from, err := os.Open(filepath.Join(source, filepath.FromSlash(entry.Path)))
			if err != nil {
				return installedPrograms{}, err
			}
			mode := os.FileMode(0600)
			if entry.Executable {
				mode = 0700
			}
			destination, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				from.Close()
				return installedPrograms{}, err
			}
			hash := sha256.New()
			n, copyErr := io.CopyBuffer(io.MultiWriter(destination, hash), io.LimitReader(from, entry.Size+1), buffer)
			from.Close()
			syncErr := destination.Sync()
			closeErr := destination.Close()
			if copyErr != nil || syncErr != nil || closeErr != nil || n != entry.Size ||
				hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 {
				return installedPrograms{}, errors.New("Workspace package changed or storage write failed")
			}
		}
		raw, err := smallRegular(filepath.Join(source, "workspace-programs.json"), 8<<20)
		if err != nil || bytesDigest(raw) != pin {
			return installedPrograms{}, errors.New("Workspace inventory changed during installation")
		}
		if err := os.WriteFile(filepath.Join(stage, "workspace-programs.json"), raw, 0600); err != nil {
			return installedPrograms{}, err
		}
		manifest, err := os.OpenFile(filepath.Join(stage, "workspace-programs.json"), os.O_RDWR, 0)
		if err != nil {
			return installedPrograms{}, err
		}
		syncErr := manifest.Sync()
		closeErr := manifest.Close()
		if syncErr != nil || closeErr != nil {
			return installedPrograms{}, errors.New("cannot persist Workspace inventory")
		}
		if _, err := verifyProgramPackage(stage, pin); err != nil {
			return installedPrograms{}, err
		}
		var directories []string
		if err := filepath.WalkDir(stage, func(path string, entry os.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				directories = append(directories, path)
			}
			return err
		}); err != nil {
			return installedPrograms{}, err
		}
		for index := len(directories) - 1; index >= 0; index-- {
			if err := syncProgramDirectory(directories[index]); err != nil {
				return installedPrograms{}, err
			}
		}
		if err := os.Rename(stage, target); err != nil {
			return installedPrograms{}, err
		}
		if err := syncProgramDirectory(directory); err != nil {
			return installedPrograms{}, err
		}
	}
	result := installedPrograms{Directory: target, Digest: pin}
	if activate {
		err = writePrivateJSON(filepath.Join(directory, "active.json"), result)
	}
	return result, err
}

func activeProgramPackage(directory string) (installedPrograms, error) {
	var active installedPrograms
	raw, err := smallRegular(filepath.Join(directory, "active.json"), 4096)
	if err != nil || transport.DecodeInput(raw, &active) != nil || !validDigest(active.Digest) ||
		active.Directory != filepath.Join(directory, active.Digest) {
		return active, deviceFailure("host_not_installed", "Host is not installed; run device host-install")
	}
	_, err = verifyProgramPackage(active.Directory, active.Digest)
	return active, err
}
