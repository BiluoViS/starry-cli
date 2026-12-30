package cli

import (
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

type agentFile struct {
	programFile
	Version string `json:"version,omitempty"`
}

type agentInventory struct {
	Version         int           `json:"schema_version"`
	Release         string        `json:"release"`
	Platform        string        `json:"platform"`
	Architecture    string        `json:"architecture"`
	BuiltinManifest string        `json:"builtin_manifest_sha256"`
	Files           []agentFile   `json:"files"`
	Notices         []programFile `json:"notice_files"`
}

func sqliteProgramPath(platform string) string {
	switch platform {
	case "windows":
		return "sqlite3.dll"
	case "linux":
		return "lib/libsqlite3.so"
	}
	return ""
}

func verifySQLiteProgram(platform string, listed map[string]programFile) error {
	// The Rust engine's bundled SQLite does not supply the Dart companions.
	if path := sqliteProgramPath(platform); path != "" {
		if file := listed[path]; file.Size <= 0 || file.Executable {
			return errors.New("Workspace package lacks its explicit SQLite library")
		}
	}
	return nil
}

// Verify the exact V1 payload, including the independent index consumed by
// AgentComponents. A trusted hash over an incomplete inventory is insufficient.
func verifyV1Programs(directory string, inv programInventory, listed map[string]programFile) error {
	return verifyV1ProgramsForTarget(directory, inv, listed, nativePackageTarget())
}

func verifyV1ProgramsForTarget(directory string, inv programInventory, listed map[string]programFile, target packageTarget) error {
	if inv.Components["release"] != inv.Release || inv.Compiler == nil {
		return errors.New("Workspace engine release or compiler receipt missing or incompatible")
	}
	if _, found := listed[target.programName("starry-workspace-host")]; found {
		return errors.New("V1 cannot include legacy Workspace programs")
	}
	expected := map[string]struct{}{}
	for _, program := range []string{"starry-host-desktop", "starry-library-host", "starry-dsh-gateway"} {
		path := target.programName(program)
		bin, notice := listed[path], listed[path+".NOTICES"]
		if !bin.Executable || bin.Size <= 0 || notice.Executable || notice.Size <= 0 {
			return errors.New("Workspace package lacks required program or notices: " + program)
		}
		expected[path] = struct{}{}
		expected[path+".NOTICES"] = struct{}{}
	}
	if err := verifyCompilerInventory(directory, inv, listed); err != nil {
		return err
	}
	expected[inv.Compiler.Path] = struct{}{}
	expected["workspace-compiler-ffi.json"] = struct{}{}
	if sqlite := sqliteProgramPath(inv.Platform); sqlite != "" {
		expected[sqlite] = struct{}{}
	}
	const index = "agent-components.json"
	for _, name := range []string{index, "builtin-skills-v1.json", "identity/ailore.md", "identity/aivril.md", "models_dev_upstream_full.json"} {
		if row := listed[name]; row.Executable || row.Size <= 0 {
			return errors.New("Workspace package lacks required data: " + name)
		}
		expected[name] = struct{}{}
	}
	raw, err := smallRegular(filepath.Join(directory, index), 8<<20)
	var agent agentInventory
	fail := errors.New("Workspace agent manifest does not match the required V1 components")
	if err != nil || bytesDigest(raw) != listed[index].SHA256 ||
		transport.DecodeInputBounded(raw, &agent, 8<<20) != nil || agent.Version != inv.Version ||
		agent.Release != inv.Release || agent.Platform != inv.Platform || agent.Architecture != inv.Architecture ||
		!validDigest(agent.BuiltinManifest) {
		return fail
	}
	prefix := "components/" + inv.Release + "/bin/"
	required := map[string]bool{prefix + "file-capabilities.json": false}
	for _, name := range []string{"starry-cli", "starry-format-host", "starry-forge", "starry-prompt-preview"} {
		required[prefix+target.programName(name)] = true
	}
	for _, file := range agent.Files {
		executable, ok := required[file.Path]
		if !ok || file.Size <= 0 || file.Executable != executable || file.programFile != listed[file.Path] {
			return fail
		}
		if executable && file.Version != "content-sha256:"+file.SHA256 {
			return fail
		}
		expected[file.Path] = struct{}{}
		delete(required, file.Path)
	}
	if len(required) != 0 {
		return fail
	}
	for _, file := range agent.Files {
		if file.Executable {
			required[file.Path+".NOTICES"] = true
		}
	}
	for _, notice := range agent.Notices {
		if !required[notice.Path] || notice.Executable || notice.Size <= 0 || notice != listed[notice.Path] {
			return fail
		}
		expected[notice.Path] = struct{}{}
		delete(required, notice.Path)
	}
	if len(required) != 0 {
		return fail
	}
	if err := verifyV1DataForTarget(directory, prefix, inv.Release, listed, expected, target); err != nil {
		return err
	}
	if len(listed) != len(expected) {
		return errors.New("Workspace package inventory includes an unexpected component")
	}
	return nil
}

// Check the data actually consumed by the packaged CLI and Forge. The Skill
// lock has additional descriptive fields and records paths relative to each Skill.
func verifyV1DataForTarget(directory, prefix, release string, listed map[string]programFile, expected map[string]struct{}, target packageTarget) error {
	read := func(name string, value any) bool {
		raw, err := smallRegular(filepath.Join(directory, filepath.FromSlash(name)), 8<<20)
		return err == nil && bytesDigest(raw) == listed[name].SHA256 && json.Unmarshal(raw, value) == nil
	}
	var capabilities struct {
		Enabled bool   `json:"fileImportExport"`
		Host    string `json:"host"`
	}
	if !read(prefix+"file-capabilities.json", &capabilities) || !capabilities.Enabled ||
		capabilities.Host != target.programName("starry-format-host") {
		return errors.New("incompatible Workspace format host capabilities")
	}
	var lock struct {
		Version int    `json:"schema_version"`
		Release string `json:"release"`
		Skills  []struct {
			ID    string        `json:"stable_id"`
			Files []programFile `json:"files"`
		} `json:"skills"`
	}
	fail := errors.New("incomplete or incompatible Workspace Skill bundle")
	if !read("builtin-skills-v1.json", &lock) || lock.Version != 1 || lock.Release != release || len(lock.Skills) == 0 {
		return fail
	}
	for _, skill := range lock.Skills {
		if skill.ID == "" || len(skill.Files) == 0 {
			return fail
		}
		for _, file := range skill.Files {
			path := "skills/" + skill.ID + "/" + file.Path
			row := listed[path]
			if row.Size <= 0 || row.Executable || row.Size != file.Size || row.SHA256 != file.SHA256 {
				return fail
			}
			expected[path] = struct{}{}
		}
	}

	return nil
}

func matchesV1Host(inv programInventory, digest string) bool {
	if isV1RustHostInventory(inv) {
		for _, file := range inv.Files {
			if file.Path == programName("starry-host-desktop") {
				return file.SHA256 == digest
			}
		}
	}
	return false
}
