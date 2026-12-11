package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

type localServiceRecord struct {
	Format            string         `json:"format"`
	Protocol          string         `json:"protocol"`
	Version           int            `json:"version"`
	Components        map[string]any `json:"components"`
	WorkspaceID       string         `json:"workspace_id"`
	InstanceID        string         `json:"instance_id"`
	Name              string         `json:"name"`
	Storage           string         `json:"storage"`
	PrivateDataUpload string         `json:"private_data_upload"`
	Origin            string         `json:"origin"`
	PID               int            `json:"service_pid"`
	Generation        string         `json:"generation"`
	ServiceDigest     string         `json:"service_sha256"`
	LinuxStart        string         `json:"linux_process_start,omitempty"`
	WindowsStart      string         `json:"windows_process_start,omitempty"`
}

type trustedProgram struct {
	Program      string `json:"program"`
	Digest       string `json:"sha256"`
	Platform     string `json:"platform"`
	Architecture string `json:"architecture"`
}

func canonicalWorkspaceRoot(root string) (string, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return "", errors.New("workspace root must be an explicit absolute directory")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", deviceFailure("workspace_missing", "Workspace root is missing; no other library was selected")
	}
	st, err := os.Stat(resolved)
	if err != nil || !st.IsDir() || !privateHostPath(resolved) {
		return "", errors.New("workspace root must be a protected private directory")
	}
	return resolved, nil
}

func readPrivateDeviceFile(path string, limit int64) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !plainPath(path) || !privateHostPath(path) {
		return nil, errors.New("private device file is missing or redirected")
	}
	return smallRegular(path, limit)
}

func discoverLocalService(ctx context.Context, root string) (workspacehost.Config, *localServiceRecord, error) {
	var cfg workspacehost.Config
	file := filepath.Join(root, "runtime", "local-service.json")
	if _, err := os.Lstat(file); os.IsNotExist(err) {
		return cfg, nil, nil
	}
	raw, err := readPrivateDeviceFile(file, 64<<10)
	var record localServiceRecord
	if err != nil || transport.DecodeInput(raw, &record) != nil || record.Format != "starry-local-service.v1" ||
		record.Protocol != "starry-workspace" || record.Version != 1 || record.Storage != "host" ||
		record.PID <= 0 || record.Generation == "" || !validDigest(record.ServiceDigest) ||
		!compatibleLibraryComponents(record.Components) {
		return cfg, nil, deviceFailure("host_incompatible", "Untrusted or incompatible local service discovery")
	}
	image, start, alive, err := localProcessImage(ctx, record.PID)
	if err != nil {
		return cfg, nil, err
	}
	if !alive || (record.LinuxStart != "" && record.LinuxStart != start) {
		return cfg, nil, nil
	}
	if runtime.GOOS == "windows" && (record.WindowsStart == "" || record.WindowsStart != start) {
		return cfg, nil, nil
	}
	registry := filepath.Join(root, "runtime", "trusted-programs", jsonDigest(image)+".json")
	trust, err := readPrivateDeviceFile(registry, 4096)
	var registered trustedProgram
	if err != nil || transport.DecodeInput(trust, &registered) != nil || registered.Program != image ||
		registered.Digest != record.ServiceDigest || registered.Platform != nativePackagePlatform() ||
		registered.Architecture != nativePackageArch() || !plainPath(image) || !safeHostTree(image) {
		return cfg, nil, deviceFailure("host_untrusted", "Live Host does not belong to a registered trusted installation")
	}
	fileImage, err := os.Open(image)
	if err != nil {
		return cfg, nil, errors.New("live Host image is unavailable")
	}
	hash, err := hashProgramFile(fileImage)
	fileImage.Close()
	if err != nil || hash != registered.Digest {
		return cfg, nil, deviceFailure("host_untrusted", "Live Host image changed after registration")
	}
	cfg = workspacehost.Config{
		Origin: record.Origin, WorkspaceID: record.WorkspaceID, InstanceID: record.InstanceID,
		ComponentsDigest: jsonDigest(record.Components),
	}
	client, err := workspacehost.New(cfg)
	if err == nil {
		err = client.VerifyProcess(ctx, record.PID, record.Generation)
	}
	if err != nil {
		return workspacehost.Config{}, nil, err
	}
	return cfg, &record, nil
}

func registerProgram(root, program string) error {
	directory := filepath.Join(root, "runtime", "trusted-programs")
	for current := directory; current != root; current = filepath.Dir(current) {
		st, err := os.Lstat(current)
		if !os.IsNotExist(err) && (err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0) {
			return errors.New("trusted program registration cannot be redirected")
		}
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	marker := filepath.Join(root, "runtime", "local-bootstrap.json")
	if _, err := os.Lstat(marker); os.IsNotExist(err) {
		if err := writePrivateJSON(marker, map[string]string{"format": "starry-local-bootstrap.v1", "root": root}); err != nil {
			return err
		}
	}
	file, err := os.Open(program)
	if err != nil {
		return err
	}
	digest, err := hashProgramFile(file)
	file.Close()
	if err != nil {
		return err
	}
	return writePrivateJSON(filepath.Join(directory, jsonDigest(program)+".json"), trustedProgram{
		Program: program, Digest: digest, Platform: nativePackagePlatform(), Architecture: nativePackageArch(),
	})
}

func permittedLocalBootstrap(root string) bool {
	raw, err := readPrivateDeviceFile(filepath.Join(root, "runtime", "local-bootstrap.json"), 4096)
	var record struct {
		Format string `json:"format"`
		Root   string `json:"root"`
	}
	if err != nil || transport.DecodeInput(raw, &record) != nil || record.Format != "starry-local-bootstrap.v1" || record.Root != root {
		return false
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	allowed := map[string]bool{".writer.lock": true, "runtime": true, "state": true, "cas": true,
		"cache": true, "backups": true, "AGENTS.md": true, "skills": true, "memory": true, "logs": true, "workspaces": true}
	for _, entry := range entries {
		if !allowed[entry.Name()] || entry.Type()&os.ModeSymlink != 0 {
			return false
		}
	}
	return true
}

type localCredential struct {
	Format       string                     `json:"format"`
	Root         string                     `json:"root"`
	WorkspaceID  string                     `json:"workspace_id"`
	InstanceID   string                     `json:"instance_id"`
	Registration workspacehost.Registration `json:"registration"`
}

func connectLocalCredential(ctx context.Context, root, path string) (*workspacehost.Client, string, error) {
	raw, err := readPrivateDeviceFile(path, 16<<10)
	var held localCredential
	if err != nil || transport.DecodeInput(raw, &held) != nil || held.Format != "starry-local-client.v1" || held.Root != root {
		return nil, "", deviceFailure("workspace_mismatch", "Local credential does not belong to the selected root")
	}
	cfg, record, err := discoverLocalService(ctx, root)
	if err != nil {
		return nil, "", err
	}
	if record == nil {
		return nil, "", deviceFailure("host_not_running", "Host is not running; start the selected workspace")
	}
	if cfg.WorkspaceID != held.WorkspaceID || cfg.InstanceID != held.InstanceID {
		return nil, "", deviceFailure("workspace_mismatch", "Selected root has been replaced by another library")
	}
	client, err := workspacehost.New(cfg)
	if err != nil {
		return nil, "", err
	}
	renewed, err := client.RenewLocal(ctx, held.Registration)
	if err != nil {
		return nil, "", err
	}
	return client, renewed.Grant, nil
}

func runLocalPair(ctx context.Context, args []string, out, stderr io.Writer) int {
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("workspace-root", "", "")
	destination := f.String("credential-file", "", "")
	ticketFile := f.String("ticket-file", "", "")
	scope := f.String("scope", "", "")
	clientID := f.String("client-id", "", "")
	enabled := f.String("enabled", "", "")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || *destination == "" ||
		(*scope != "" && *scope != "editionRead") {
		return report(stderr, errors.New("invalid local pairing options"))
	}
	if args[0] == "local-reference-authority" {
		if *clientID == "" || (*enabled != "true" && *enabled != "false") {
			return report(stderr, errors.New("reference authority requires an explicit client ID and --enabled=true or --enabled=false"))
		}
	} else if *enabled != "" || (args[0] == "local-renew" && *clientID != "") {
		return report(stderr, errors.New("unexpected local client options"))
	}
	canonical, err := canonicalWorkspaceRoot(*root)
	if err != nil {
		return report(stderr, err)
	}
	if args[0] != "local-pair" {
		if *ticketFile != "" || *scope != "" {
			return report(stderr, errors.New("renewal cannot change the approved scope"))
		}
		c, grant, err := connectLocalCredential(ctx, canonical, *destination)
		if err != nil {
			return report(stderr, err)
		}
		if args[0] == "local-revoke" {
			if err := c.RevokeLocal(ctx, grant, *clientID); err != nil {
				return report(stderr, err)
			}
			return reportDeviceJSON(out, stderr, map[string]bool{"revoked": true})
		}
		if args[0] == "local-reference-authority" {
			allow := *enabled == "true"
			if err := c.SetLocalReferenceAuthority(ctx, grant, *clientID, allow); err != nil {
				return report(stderr, err)
			}
			return reportDeviceJSON(out, stderr, map[string]bool{"enabled": allow})
		}
		return reportDeviceJSON(out, stderr, map[string]bool{"renewed": true})
	}
	if *ticketFile == "" || *clientID != "" {
		return report(stderr, errors.New("local pairing requires a private one-use ticket file"))
	}
	if err := privateNewPath(*destination); err != nil {
		return report(stderr, err)
	}
	cfg, record, err := discoverLocalService(ctx, canonical)
	if err != nil {
		return report(stderr, err)
	}
	if record == nil {
		return report(stderr, errors.New("Host is not running"))
	}
	var ticket string
	if *scope == "editionRead" {
		invitation, err := loadEditionInvitation(*ticketFile)
		if err != nil {
			return report(stderr, err)
		}
		if invitation.Config() != cfg || invitation.Connection.WorkspaceRoot != canonical {
			return report(stderr, deviceFailure("workspace_mismatch", "Reader invitation does not match the running workspace"))
		}
		ticket = invitation.Ticket
	} else {
		raw, err := readPrivateDeviceFile(*ticketFile, 256)
		if err != nil {
			return report(stderr, err)
		}
		ticket = string(raw)
	}
	c, err := workspacehost.New(cfg)
	if err != nil {
		return report(stderr, err)
	}
	// Reserve the output before consuming the one-use ticket; existing files
	// cannot be overwritten by concurrent pairing commands.
	file, err := os.OpenFile(*destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return report(stderr, errors.New("cannot reserve private local credential destination"))
	}
	created, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return report(stderr, errors.New("cannot inspect private local credential destination"))
	}
	held, err := c.PairLocal(ctx, ticket, *scope == "editionRead")
	if err != nil {
		// The exchange failed before anything was written. Release only the
		// reservation this command created and keep the Host's reason, so the
		// same destination can be retried with a fresh ticket.
		_ = file.Close()
		if current, statErr := os.Lstat(*destination); statErr == nil && os.SameFile(current, created) {
			_ = os.Remove(*destination)
		}
		return report(stderr, err)
	}
	encoded, err := json.Marshal(localCredential{
		Format: "starry-local-client.v1", Root: canonical, WorkspaceID: cfg.WorkspaceID,
		InstanceID: cfg.InstanceID, Registration: held,
	})
	if err == nil {
		_, err = file.Write(encoded)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return report(stderr, errors.New("local pairing was not durably saved; obtain a new local approval"))
	}
	if err := syncProgramDirectory(filepath.Dir(*destination)); err != nil {
		return report(stderr, err)
	}
	return reportDeviceJSON(out, stderr, map[string]any{"paired": true, "client_id": held.ClientID, "scopes": held.Scopes})
}

func reportDeviceJSON(out, stderr io.Writer, value any) int {
	if err := json.NewEncoder(out).Encode(value); err != nil {
		return report(stderr, errors.New("cannot write device status"))
	}
	return 0
}

func deviceFailure(code, message string) error {
	return &transport.APIError{Status: 400, Code: code, Message: message}
}
