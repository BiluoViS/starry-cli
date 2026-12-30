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
	Format            string                                 `json:"format"`
	Protocol          string                                 `json:"protocol"`
	Version           int                                    `json:"version"`
	Components        map[string]any                         `json:"components"`
	WorkspaceID       string                                 `json:"workspace_id"`
	InstanceID        string                                 `json:"instance_id"`
	Name              string                                 `json:"name"`
	Storage           string                                 `json:"storage"`
	PrivateDataUpload string                                 `json:"private_data_upload"`
	Origin            string                                 `json:"origin"`
	PID               int                                    `json:"service_pid"`
	Generation        string                                 `json:"generation"`
	ServiceDigest     string                                 `json:"service_sha256"`
	LinuxStart        string                                 `json:"linux_process_start,omitempty"`
	WindowsStart      string                                 `json:"windows_process_start,omitempty"`
	V1                bool                                   `json:"-"`
	V1Ticket          *workspacehost.V1LocalConnectionTicket `json:"-"`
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

type windowsDACLACE struct {
	Type  uint8
	Flags uint8
	Mask  uint32
	SID   string
}

// isValidWindowsTrustedProgramDACL enforces the shared Windows private file
// DACL contract for runtime/trusted-programs/*.json:
//   - DACL must be protected (SE_DACL_PROTECTED, no inherited ACEs),
//   - every ACE must be a non-inherited ACCESS_ALLOWED_ACE with non-zero rights
//     granted strictly to OWNER RIGHTS (S-1-3-4), SYSTEM (S-1-5-18), or the
//     current user SID,
//   - at least one ACE must grant owner/current-user access.
//
// This accepts GUI's `D:P(A;;FA;;;OW)(A;;FA;;;SY)` / `(SY)(OW)`, CLI's identical
// protected DACL, and owner-only `D:P(A;;FA;;;<userSID>)`, while rejecting
// unprotected inherited DACLs, Administrators (BA), Users, or Everyone (WD).
func isValidWindowsTrustedProgramDACL(protected bool, userSID string, aces []windowsDACLACE) bool {
	const accessAllowedACEType uint8 = 0
	if !protected || userSID == "" || len(aces) == 0 {
		return false
	}
	hasOwnerGrant := false
	for _, ace := range aces {
		if ace.Type != accessAllowedACEType || ace.Flags != 0 || ace.Mask == 0 {
			return false
		}
		switch ace.SID {
		case "S-1-3-4", userSID:
			hasOwnerGrant = true
		case "S-1-5-18":
		default:
			return false
		}
	}
	return hasOwnerGrant
}

func readPrivateDeviceFile(path string, limit int64) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !plainPath(path) || !privateHostPath(path) {
		return nil, errors.New("private device file is missing or redirected")
	}
	return smallRegular(path, limit)
}

func readTrustedProgramFile(path string, limit int64) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !plainPath(path) || !privateHostPath(path) {
		return nil, errors.New("trusted program file is missing, redirected or unprotected")
	}
	lstat, err := os.Lstat(path)
	if err != nil || lstat.Mode()&os.ModeSymlink != 0 || !lstat.Mode().IsRegular() || lstat.Size() > limit {
		return nil, errors.New("trusted program file is invalid")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(lstat, opened) || !opened.Mode().IsRegular() || opened.Size() > limit || !verifyTrustedProgramHandle(f, opened) {
		return nil, errors.New("trusted program file is not protected")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(raw)) > limit {
		return nil, errors.New("trusted program file too large")
	}
	return raw, err
}

func isV1DiscoveryDocument(raw []byte) bool {
	var probe struct {
		SchemaVersion  uint32 `json:"schema_version"`
		Format         string `json:"format"`
		ContractDigest string `json:"contract_digest"`
	}
	return json.Unmarshal(raw, &probe) == nil &&
		probe.SchemaVersion == 1 &&
		probe.Format == "" &&
		probe.ContractDigest != ""
}

func discoverV1LocalService(ctx context.Context, root string, rawSvc []byte) (workspacehost.Config, *localServiceRecord, error) {
	var cfg workspacehost.Config
	// A real V1 Host acquires an exclusive OS lock on runtime/host.lock before
	// publishing local-service.json and holds it for its entire lifetime. If
	// host.lock exists and is unlocked (e.g. after SIGKILL/TerminateProcess),
	// local-service.json is stale even if the OS recycled its PID to another
	// live process — treat as not running instead of failing with host_untrusted
	// or contacting a stale origin.
	hostLock := filepath.Join(root, "runtime", "host.lock")
	if lockInfo, lockErr := os.Lstat(hostLock); !os.IsNotExist(lockErr) {
		if lockErr != nil || lockInfo.Mode()&os.ModeSymlink != 0 || !lockInfo.Mode().IsRegular() || lockInfo.Size() > 4096 || !plainPath(hostLock) {
			return cfg, nil, deviceFailure("host_incompatible", "Local V1 Host lock file is invalid or redirected")
		}
		if !liveV1HostLock(ctx, root) {
			return cfg, nil, nil
		}
	}
	// Check PID liveness before rejecting stale discovery files so a leftover
	// local-service.json from an exited process does not block relaunch (`S1-M-324`).
	var probe struct {
		PID uint32 `json:"pid"`
	}
	if json.Unmarshal(rawSvc, &probe) == nil && probe.PID > 0 {
		_, _, alive, err := localProcessImage(ctx, int(probe.PID))
		if err != nil {
			return cfg, nil, err
		}
		if !alive {
			return cfg, nil, nil
		}
	}
	ticket, err := workspacehost.DiscoverV1LocalHost(root)
	if err != nil {
		return cfg, nil, deviceFailure("host_incompatible", err.Error())
	}
	if ticket.PID == 0 {
		return cfg, nil, deviceFailure("host_incompatible", "Local V1 Host process identity is missing")
	}
	image, _, alive, err := localProcessImage(ctx, int(ticket.PID))
	if err != nil {
		return cfg, nil, err
	}
	if !alive {
		return cfg, nil, nil
	}
	registry := filepath.Join(root, "runtime", "trusted-programs", jsonDigest(image)+".json")
	trust, err := readTrustedProgramFile(registry, 4096)
	var registered trustedProgram
	if err != nil || transport.DecodeInput(trust, &registered) != nil || registered.Program != image ||
		registered.Platform != nativePackagePlatform() || registered.Architecture != nativePackageArch() ||
		!plainPath(image) || !safeHostTree(image) {
		return cfg, nil, deviceFailure("host_untrusted", "Live V1 Host does not belong to a registered trusted installation")
	}
	fileImage, err := os.Open(image)
	if err != nil {
		return cfg, nil, errors.New("live V1 Host image is unavailable")
	}
	hash, err := hashProgramFile(fileImage)
	fileImage.Close()
	if err != nil || hash != registered.Digest {
		return cfg, nil, deviceFailure("host_untrusted", "Live V1 Host image changed after registration")
	}
	id, err := v1WorkspaceID(root)
	if err != nil || id != ticket.WorkspaceID {
		return cfg, nil, deviceFailure("workspace_mismatch", "Live V1 Host does not match the selected volume")
	}
	v1Client, err := workspacehost.NewV1HostClient(ticket)
	if err != nil {
		return cfg, nil, deviceFailure("host_incompatible", err.Error())
	}
	hs, err := v1Client.Handshake(ctx, nil)
	if err != nil {
		return cfg, nil, deviceFailure("component_mismatch", err.Error())
	}
	cfg = workspacehost.Config{
		Origin:           ticket.Origin,
		WorkspaceID:      ticket.WorkspaceID,
		InstanceID:       ticket.InstanceID,
		ComponentsDigest: hs.ContractDigest,
	}
	ticketCopy := ticket
	rec := &localServiceRecord{
		Protocol:      "starry-engine-v1",
		Version:       int(ticket.ProtocolVersion),
		WorkspaceID:   ticket.WorkspaceID,
		InstanceID:    ticket.InstanceID,
		Storage:       "host",
		Origin:        ticket.Origin,
		PID:           int(ticket.PID),
		Generation:    ticket.InstanceID,
		ServiceDigest: registered.Digest,
		V1:            true,
		V1Ticket:      &ticketCopy,
	}
	return cfg, rec, nil
}

func discoverLocalService(ctx context.Context, root string) (workspacehost.Config, *localServiceRecord, error) {
	var cfg workspacehost.Config
	if info, err := os.Lstat(filepath.Join(root, "runtime")); !os.IsNotExist(err) && (err != nil || !info.IsDir()) {
		return cfg, nil, deviceFailure("host_incompatible", "Local runtime directory must not be redirected")
	}
	file := filepath.Join(root, "runtime", "local-service.json")
	if _, err := os.Lstat(file); os.IsNotExist(err) {
		return cfg, nil, nil
	}
	raw, err := smallRegular(file, 64<<10)
	if err == nil && isV1DiscoveryDocument(raw) {
		return discoverV1LocalService(ctx, root, raw)
	}
	raw, err = readPrivateDeviceFile(file, 64<<10)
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
	trust, err := readTrustedProgramFile(registry, 4096)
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
	want := trustedProgram{
		Program: program, Digest: digest, Platform: nativePackagePlatform(), Architecture: nativePackageArch(),
	}
	registry := filepath.Join(directory, jsonDigest(program)+".json")
	matchesExisting := func() bool {
		raw, readErr := readTrustedProgramFile(registry, 4096)
		var existing trustedProgram
		return readErr == nil && transport.DecodeInput(raw, &existing) == nil && existing == want
	}
	if matchesExisting() {
		return nil
	}
	if err := writePrivateJSON(registry, want); err != nil {
		// Another launcher (e.g. GUI) may have concurrently published the same
		// verified protected registration while Windows holds a read handle.
		if runtime.GOOS == "windows" && matchesExisting() {
			return nil
		}
		return err
	}
	return nil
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
	ticket, err := readPrivateDeviceFile(*ticketFile, 256)
	if err != nil {
		return report(stderr, err)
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
	held, err := c.PairLocal(ctx, string(ticket), *scope == "editionRead")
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
