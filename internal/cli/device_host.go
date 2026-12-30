package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

type hostRunner func(context.Context, string, []string, io.Writer) error

func runDeviceHost(ctx context.Context, args []string, out, stderr io.Writer, executable func() (string, error), run hostRunner) int {
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	if args[0] == "host-status" {
		var cfg workspacehost.Config
		v1Mode := f.Bool("v1", true, "")
		f.StringVar(&cfg.Origin, "origin", "", "")
		f.StringVar(&cfg.WorkspaceID, "workspace", "", "")
		f.StringVar(&cfg.InstanceID, "instance", "", "")
		f.StringVar(&cfg.ComponentsDigest, "components", "", "")
		if f.Parse(args[1:]) != nil || f.NArg() != 0 || !*v1Mode {
			return report(stderr, errors.New("invalid host-status options"))
		}
		probe, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		id, err := workspacehost.VerifyV1HostIdentity(probe, cfg.Origin, cfg.WorkspaceID, cfg.InstanceID, cfg.ComponentsDigest)
		if err != nil {
			return report(stderr, err)
		}
		row := map[string]any{
			"status":            "identity_verified",
			"origin":            cfg.Origin,
			"workspace_id":      id.WorkspaceID,
			"instance_id":       id.InstanceID,
			"authority_id":      id.AuthorityID,
			"node_id":           id.NodeID,
			"protocol_version":  id.ProtocolVersion,
			"contract_digest":   id.ContractDigest,
			"components_sha256": id.ContractDigest,
			"prompt_estimator":  id.PromptEstimator,
		}
		if err := json.NewEncoder(out).Encode(row); err != nil {
			return report(stderr, errors.New("cannot write Host status"))
		}
		return 0
	}
	root := f.String("workspace", "", "")
	pin := f.String("programs-sha256", "", "")
	source := f.String("package", "", "")
	directory := f.String("program-directory", "", "")
	credential := f.String("credential-file", "", "")
	create := f.Bool("create", false, "")
	foreground := f.Bool("foreground", false, "")
	invite := f.String("edition-pairing-file", "", "")
	port := f.Int("port", 0, "")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || *port < 0 || *port > 65535 {
		return report(stderr, errors.New("invalid Host management options"))
	}
	if args[0] == "host-install" {
		if *root != "" || *credential != "" || *invite != "" || *create || *foreground {
			return report(stderr, errors.New("installation does not operate on a workspace"))
		}
		managed, err := managedProgramRoot(*directory)
		if err != nil {
			return report(stderr, err)
		}
		lock, err := lockConfig(ctx, filepath.Join(managed, ".install"))
		if err != nil {
			return report(stderr, err)
		}
		defer closeConfigLock(lock)
		installed, err := installProgramPackage(ctx, *source, *pin, managed, true)
		if err != nil {
			return report(stderr, err)
		}
		return reportDeviceJSON(out, stderr, map[string]any{"status": "installed", "programs": installed})
	}
	if *create {
		if !filepath.IsAbs(*root) || filepath.Clean(*root) != *root {
			return report(stderr, errors.New("--create requires a canonical absolute workspace root"))
		}
		if _, err := os.Lstat(*root); !os.IsNotExist(err) {
			return report(stderr, errors.New("--create requires a new workspace root"))
		}
		parent, err := canonicalWorkspaceRoot(filepath.Dir(*root))
		if err != nil || parent != filepath.Dir(*root) {
			return report(stderr, errors.New("create the selected workspace under a private canonical parent"))
		}
		if err := os.Mkdir(*root, 0700); err != nil {
			return report(stderr, errors.New("cannot create the selected workspace"))
		}
	}
	canonicalRoot, err := canonicalWorkspaceRoot(*root)
	if err != nil {
		return report(stderr, err)
	}
	if canonicalRoot != *root {
		return report(stderr, errors.New("workspace root must be canonical and without links"))
	}
	cfg, owner, err := discoverLocalService(ctx, *root)
	if err != nil {
		return report(stderr, err)
	}
	if args[0] == "host-discover" {
		if owner == nil {
			return report(stderr, errors.New("Host is not running for the selected workspace"))
		}
		return writeDiscoveredHost(out, stderr, cfg, owner, "identity_verified")
	}
	var restartID string
	if owner != nil && owner.V1 && (args[0] == "host-restart" || args[0] == "host-upgrade") {
		if *invite != "" {
			return report(stderr, errors.New("--edition-pairing-file is not supported by V1 starry-host-desktop"))
		}
		restartID = owner.WorkspaceID
	}
	var staged installedPrograms
	var managed string
	var installLock *os.File
	if args[0] == "host-upgrade" {
		if *source == "" || (owner != nil && !owner.V1 && *credential == "") || *invite != "" || *foreground {
			return report(stderr, errors.New("upgrade requires a verified package and local management credential"))
		}
		managed, err = managedProgramRoot(*directory)
		if err != nil {
			return report(stderr, err)
		}
		installLock, err = lockConfig(ctx, filepath.Join(managed, ".install"))
		if err != nil {
			return report(stderr, err)
		}
		defer closeConfigLock(installLock)
		staged, err = installProgramPackage(ctx, *source, *pin, managed, false)
		if err != nil {
			return report(stderr, err)
		}
		if owner != nil {
			next, err := verifyProgramPackage(staged.Directory, staged.Digest)
			if err != nil {
				return report(stderr, err)
			}
			if isV1RustHostInventory(next) != owner.V1 {
				return report(stderr, errors.New("cannot switch Host generations for this workspace"))
			}
		}
	}
	if args[0] == "host-stop" || args[0] == "host-restart" || args[0] == "host-upgrade" {
		if owner == nil || (!owner.V1 && *credential == "") {
			return report(stderr, errors.New("Host management requires a running selected library and its admin credential"))
		}
		if args[0] == "host-restart" {
			programs, err := managedProgramRoot(*directory)
			if err != nil {
				return report(stderr, err)
			}
			_, next, err := verifiedActivePrograms(programs, *pin)
			if err != nil {
				return report(stderr, err)
			}
			if isV1RustHostInventory(next) != owner.V1 {
				return report(stderr, errors.New("cannot switch Host generations for this workspace"))
			}
			*directory = programs
		}
		if owner.V1 && owner.V1Ticket != nil {
			v1Client, err := workspacehost.NewV1HostClient(*owner.V1Ticket)
			if err != nil {
				return report(stderr, err)
			}
			if err := v1Client.Stop(ctx); err != nil {
				return report(stderr, err)
			}
			if err := waitForStoppedV1Host(ctx, *root, owner.V1Ticket.InstanceID, owner.V1Ticket.PID); err != nil {
				return report(stderr, err)
			}
		} else {
			client, grant, err := connectLocalCredential(ctx, *root, *credential)
			if err != nil {
				return report(stderr, err)
			}
			if err := client.Stop(ctx, grant); err != nil {
				return report(stderr, err)
			}
			if err := waitForStoppedHost(ctx, *root, owner.Generation); err != nil {
				return report(stderr, err)
			}
		}
		if args[0] == "host-stop" {
			return reportDeviceJSON(out, stderr, map[string]string{"status": "stopped"})
		}
		if args[0] == "host-upgrade" {
			if err := writePrivateJSON(filepath.Join(managed, "active.json"), staged); err != nil {
				return report(stderr, err)
			}
			*directory = managed
		}
		owner = nil
	}
	if owner != nil {
		if *invite != "" || *foreground {
			return report(stderr, errors.New("Host is already shared; use local pairing or explicit restart"))
		}
		if owner.V1 && (*directory != "" || *pin != "") {
			var selected programInventory
			if *directory != "" {
				managed, err := managedProgramRoot(*directory)
				if err != nil {
					return report(stderr, err)
				}
				_, selected, err = verifiedActivePrograms(managed, *pin)
				if err != nil {
					return report(stderr, err)
				}
			} else {
				exe, err := executable()
				if err != nil {
					return report(stderr, err)
				}
				_, selected, err = packagedHostInventory(exe, *pin)
				if err != nil {
					return report(stderr, err)
				}
			}
			if !matchesV1Host(selected, owner.ServiceDigest) {
				return report(stderr, errors.New("running Host does not match the selected package"))
			}
		}
		if err := waitForGateway(ctx, owner); err != nil {
			return report(stderr, err)
		}
		return writeDiscoveredHost(out, stderr, cfg, owner, "reused")
	}
	if *source != "" && args[0] != "host-upgrade" {
		return report(stderr, errors.New("install the package before starting its service"))
	}
	exe, err := executable()
	if err != nil {
		return report(stderr, errors.New("cannot locate packaged CLI"))
	}
	var selected programInventory
	if *directory != "" || *pin == "" {
		managed, err := managedProgramRoot(*directory)
		if err != nil {
			return report(stderr, err)
		}
		active, inventory, err := verifiedActivePrograms(managed, *pin)
		if err != nil {
			return report(stderr, err)
		}
		selected = inventory
		exe = filepath.Join(active.Directory, "components", inventory.Release, "bin", programName("starry-cli"))
		*pin = active.Digest
	} else {
		_, selected, err = packagedHostInventory(exe, *pin)
		if err != nil {
			return report(stderr, err)
		}
	}
	var observedEmpty bool
	var releaseStartLock func()
	if isV1RustHostInventory(selected) {
		if *invite != "" {
			return report(stderr, errors.New("--edition-pairing-file is not supported by V1 starry-host-desktop"))
		}
		if _, err := v1VaultMode(); err != nil {
			return report(stderr, err)
		}
		startLock, empty, err := acquireV1StartLock(ctx, *root)
		if err != nil {
			return report(stderr, err)
		}
		observedEmpty = empty
		var unlockOnce sync.Once
		releaseStartLock = func() {
			unlockOnce.Do(func() {
				if startLock != nil {
					closeConfigLock(startLock)
				}
			})
		}
		defer releaseStartLock()
		cfg, owner, err = discoverLocalService(ctx, *root)
		if err != nil {
			return report(stderr, err)
		}
		if owner != nil {
			releaseStartLock()
			if args[0] != "host-start" {
				return report(stderr, errors.New("another Host started during restart"))
			}
			if *invite != "" || *foreground {
				return report(stderr, errors.New("Host is already shared; use local pairing or explicit restart"))
			}
			if owner.V1 && !matchesV1Host(selected, owner.ServiceDigest) {
				return report(stderr, errors.New("running Host does not match the selected package"))
			}
			if err := waitForGateway(ctx, owner); err != nil {
				return report(stderr, err)
			}
			return writeDiscoveredHost(out, stderr, cfg, owner, "reused")
		}
	}
	program, argv, err := hostLaunchLocked(exe, *root, *pin, *port, observedEmpty)
	if err != nil {
		return report(stderr, err)
	}
	if *invite != "" {
		if len(argv) > 0 && argv[0] == "--v1-http-host" {
			return report(stderr, errors.New("--edition-pairing-file is not supported by V1 starry-host-desktop"))
		}
		if err = privateNewPath(*invite); err != nil {
			return report(stderr, err)
		}
		argv = append(argv, "--edition-pairing-file", *invite)
	}
	if restartID != "" && v1LaunchID(argv) != restartID {
		return report(stderr, errors.New("workspace changed during restart"))
	}
	if err := registerProgram(*root, program); err != nil {
		return report(stderr, err)
	}
	if *foreground {
		if err = foregroundHostWithUnlock(ctx, program, argv, out, releaseStartLock); err != nil {
			return report(stderr, err)
		}
		return 0
	}
	if err = run(ctx, program, argv, out); err != nil {
		return report(stderr, err)
	}
	return 0
}

func packagedHostInventory(exe, pin string) (string, programInventory, error) {
	fail := func(msg string) (string, programInventory, error) { return "", programInventory{}, errors.New(msg) }
	canonical, err := filepath.EvalSymlinks(exe)
	if err != nil || !filepath.IsAbs(canonical) || filepath.Base(canonical) != programName("starry-cli") || !safeHostTree(canonical) {
		return fail("use the CLI included in the full Workspace distribution")
	}
	bin := filepath.Dir(canonical)
	release := filepath.Dir(bin)
	comps := filepath.Dir(release)
	base := filepath.Dir(comps)
	if filepath.Base(bin) != "bin" || filepath.Base(comps) != "components" {
		return fail("the standalone CLI cannot launch a Host; use the CLI in the full Workspace distribution")
	}
	inventory, err := verifyProgramPackage(base, pin)
	if err != nil {
		return "", programInventory{}, err
	}
	if inventory.Release != filepath.Base(release) {
		return fail("incompatible workspace distribution")
	}
	return base, inventory, nil
}

func v1VaultMode() (string, error) {
	vaultMode := strings.TrimSpace(os.Getenv("STARRY_VAULT_MODE"))
	if testMode, set := os.LookupEnv("STARRY_CLI_TEST_MODE"); set && (testMode != "isolated-mock" || vaultMode != "locked") {
		return "", errors.New("isolated device tests require a locked vault")
	}
	if vaultMode == "" {
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			vaultMode = "os"
		} else {
			vaultMode = "locked"
		}
	}
	return vaultMode, nil
}

func hostLaunch(exe, root, pin string, port int) (string, []string, error) {
	return hostLaunchLocked(exe, root, pin, port, false)
}

func hostLaunchLocked(exe, root, pin string, port int, observedEmpty bool) (string, []string, error) {
	fail := func(msg string) (string, []string, error) { return "", nil, errors.New(msg) }
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || !plainPath(root) || !safeHostTree(root) {
		return fail("provide an existing private absolute workspace directory without links")
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() || !privateHostPath(root) {
		return fail("workspace must be a private directory")
	}
	base, inventory, err := packagedHostInventory(exe, pin)
	if err != nil {
		return "", nil, err
	}
	if !isV1RustHostInventory(inventory) {
		return fail("legacy starry-workspace-host is retired; V1 starry-host-desktop package required")
	}
	id, err := v1WorkspaceIDLocked(root, observedEmpty)
	if err != nil {
		return "", nil, err
	}
	vaultMode, err := v1VaultMode()
	if err != nil {
		return "", nil, err
	}
	argv := []string{
		"--v1-http-host",
		"--workspace-root", root,
		"--listen", "127.0.0.1:" + strconv.Itoa(port),
		"--vault-mode", vaultMode,
		"--workspace-id", id,
	}
	companionArgs, err := v1CompanionArgs(base, root, id, port)
	if err != nil {
		return fail("cannot allocate companion loopback ports")
	}
	argv = append(argv, companionArgs...)
	return filepath.Join(base, programName("starry-host-desktop")), argv, nil
}

func waitForStoppedV1Host(ctx context.Context, root, instanceID string, pid uint32) error {
	deadline, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	file := filepath.Join(root, "runtime", "local-service.json")
	for {
		info, err := os.Lstat(file)
		if os.IsNotExist(err) {
			// Also wait until the Host PID has actually exited so `host.lock`
			// is released before `host-restart` spawns a new instance (`B3-13.b`).
			if pid == 0 || !v1HostProcessAlive(ctx, pid) {
				return nil
			}
		} else if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > 64<<10 {
			return errors.New("Host changed during shutdown; no other owner was stopped")
		} else {
			raw, readErr := smallRegular(file, 64<<10)
			if readErr != nil {
				// The shutting-down Host unlinks local-service.json asynchronously;
				// disappearing between Lstat and read is expected shutdown progress, not takeover.
				if _, goneErr := os.Lstat(file); os.IsNotExist(goneErr) {
					if pid == 0 || !v1HostProcessAlive(ctx, pid) {
						return nil
					}
				} else {
					return errors.New("Host changed during shutdown; no other owner was stopped")
				}
			} else {
				var disc workspacehost.V1LocalServiceDiscovery
				if json.Unmarshal(raw, &disc) != nil || disc.InstanceID != instanceID || (pid != 0 && disc.PID != pid) {
					return errors.New("Host changed during shutdown; no other owner was stopped")
				}
			}
		}
		select {
		case <-deadline.Done():
			return errors.New("Host shutdown is pending; repeat discovery before another management action")
		case <-ticker.C:
		}
	}
}

func v1HostProcessAlive(ctx context.Context, pid uint32) bool {
	if pid == 0 || int(pid) == os.Getpid() {
		return false
	}
	_, _, alive, err := localProcessImage(ctx, int(pid))
	return err == nil && alive
}

func writeDiscoveredHost(out, stderr io.Writer, cfg workspacehost.Config, owner *localServiceRecord, status string) int {
	row := map[string]any{
		"status": status, "origin": cfg.Origin, "workspace_id": cfg.WorkspaceID,
		"instance_id": cfg.InstanceID, "components_sha256": cfg.ComponentsDigest,
		"service_pid": owner.PID, "generation": owner.Generation,
	}
	if owner.V1 {
		row["protocol_version"] = owner.Version
		row["contract_digest"] = cfg.ComponentsDigest
	}
	return reportDeviceJSON(out, stderr, row)
}

func waitForStoppedHost(ctx context.Context, root, generation string) error {
	deadline, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	file := filepath.Join(root, "runtime", "local-service.json")
	for {
		info, err := os.Lstat(file)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > 64<<10 {
			return errors.New("Host changed during shutdown; no other owner was stopped")
		}
		raw, readErr := readPrivateDeviceFile(file, 64<<10)
		if readErr != nil {
			if _, goneErr := os.Lstat(file); os.IsNotExist(goneErr) {
				return nil
			}
			return errors.New("Host changed during shutdown; no other owner was stopped")
		}
		var record localServiceRecord
		if transport.DecodeInput(raw, &record) != nil || record.Generation != generation {
			return errors.New("Host changed during shutdown; no other owner was stopped")
		}
		select {
		case <-deadline.Done():
			return errors.New("Host shutdown is pending; repeat discovery before another management action")
		case <-ticker.C:
		}
	}
}

// Publishing the discovery files only means the owner is listening. Its
// supervised Gateway may still be starting. Never replay a write or switch
// owners, and leave discovery and stop available for a degraded service.
func waitForGateway(ctx context.Context, owner *localServiceRecord) error {
	if owner == nil {
		return errors.New("missing Host owner")
	}
	if !owner.V1 {
		return nil
	}
	if owner.V1Ticket == nil {
		return errors.New("missing V1 connection ticket")
	}
	client, err := workspacehost.NewV1HostClient(*owner.V1Ticket)
	if err != nil {
		return err
	}
	deadline, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		err = client.GatewayHealth(deadline)
		if err == nil {
			return nil
		}
		var failure *workspacehost.V1HostError
		if deadline.Err() != nil {
			return deadline.Err()
		}
		if !errors.As(err, &failure) || failure.StatusCode != 503 || failure.Code != "service_unavailable" || !failure.Retryable || failure.SideEffectUncertain {
			return errors.New("Host Gateway health check failed")
		}
		select {
		case <-deadline.Done():
			return errors.New("Host Gateway startup is pending; inspect the selected workspace")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func detachedHost(ctx context.Context, program string, argv []string, out io.Writer) error {
	cmd := exec.Command(program, argv...)
	configureDetachedProcess(cmd)
	cmd.Dir = filepath.Dir(program)
	cmd.Env = hostProcessEnvironment(argv)
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer null.Close()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = null, null, null
	if err := cmd.Start(); err != nil {
		return errors.New("cannot start verified Host")
	}
	// Wait reaps this child while this CLI is alive. Context cancellation never
	// sends a signal to the shared owner.
	go func() { _ = cmd.Wait() }()
	deadline, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	root := workspaceRootFromArgv(argv)
	for {
		cfg, owner, err := discoverLocalService(deadline, root)
		if err != nil {
			return err
		}
		if owner != nil {
			if id := v1LaunchID(argv); id != "" && (!owner.V1 || cfg.WorkspaceID != id) {
				return errors.New("discovered Host does not match the selected V1 workspace")
			}
			if err := waitForGateway(deadline, owner); err != nil {
				return err
			}
			return json.NewEncoder(out).Encode(map[string]any{
				"status": "started", "origin": cfg.Origin, "workspace_id": cfg.WorkspaceID,
				"instance_id": cfg.InstanceID, "components_sha256": cfg.ComponentsDigest,
				"service_pid": owner.PID, "generation": owner.Generation,
			})
		}
		select {
		case <-deadline.Done():
			return errors.New("Host startup is pending; inspect the selected workspace")
		case <-ticker.C:
		}
	}
}

func v1LaunchID(argv []string) string {
	for i := 1; i+1 < len(argv); i += 2 {
		if argv[i] == "--workspace-id" {
			return argv[i+1]
		}
	}
	return ""
}

func workspaceRootFromArgv(argv []string) string {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "--workspace" || argv[i] == "--workspace-root" {
			return argv[i+1]
		}
	}
	if len(argv) > 1 {
		return argv[1]
	}
	return ""
}

func localHostEnvironment() []string {
	env := []string{"PATH=/usr/bin:/bin"}
	if runtime.GOOS == "windows" {
		env = nil
		if root := os.Getenv("SystemRoot"); filepath.IsAbs(root) && safeHostTree(filepath.Join(root, "System32")) {
			env = append(env, "PATH="+filepath.Join(root, "System32"))
		}
	}
	for _, key := range []string{"HOME", "SystemRoot", "WINDIR", "USERPROFILE", "LOCALAPPDATA", "APPDATA"} {
		if value := os.Getenv(key); filepath.IsAbs(value) {
			env = append(env, key+"="+value)
		}
	}
	if os.Getenv("STARRY_CLI_TEST_MODE") == "isolated-mock" && os.Getenv("STARRY_VAULT_MODE") == "locked" {
		// Preserve the isolated child's lock and private directories through the second exec.
		env = append(env, "STARRY_CLI_TEST_MODE=isolated-mock", "STARRY_VAULT_MODE=locked")
		for _, key := range []string{"TMPDIR", "TMP", "TEMP", "CFFIXED_USER_HOME"} {
			if dir := os.Getenv(key); filepath.IsAbs(dir) {
				env = append(env, key+"="+dir)
			}
		}
	}
	return env
}

func plainPath(p string) bool {
	resolved, err := filepath.EvalSymlinks(p)
	return err == nil && resolved == p
}
func smallRegular(p string, max int64) ([]byte, error) {
	if !plainPath(p) {
		return nil, errors.New("redirected or absent file")
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > max {
		return nil, errors.New("invalid file")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, max+1))
	if int64(len(raw)) > max {
		return nil, errors.New("file too large")
	}
	return raw, err
}

var (
	foregroundWaitDelay = 5 * time.Second
	foregroundCancel    = cancelForegroundProcess
)

type foregroundCancelOps struct {
	gracefulStop func(timeout time.Duration) error
	ctrlBreak    func() error
	interrupt    func() error
	kill         func() error
}

func cancelForegroundWithFallback(useWindowsPolicy bool, waitDelay time.Duration, ops foregroundCancelOps) error {
	if useWindowsPolicy {
		if ops.gracefulStop != nil {
			stopTimeout := waitDelay / 2
			if stopTimeout <= 0 || stopTimeout > 2*time.Second {
				stopTimeout = 2 * time.Second
			}
			if stopTimeout < 50*time.Millisecond {
				stopTimeout = 50 * time.Millisecond
			}
			if err := ops.gracefulStop(stopTimeout); err == nil {
				return nil
			}
		}
		if ops.ctrlBreak != nil {
			if err := ops.ctrlBreak(); err == nil {
				return nil
			}
		}
		if ops.kill != nil {
			return ops.kill()
		}
		return nil
	}
	if ops.interrupt != nil {
		if err := ops.interrupt(); err == nil || errors.Is(err, os.ErrProcessDone) {
			return err
		}
	}
	if ops.kill != nil {
		return ops.kill()
	}
	return nil
}

func foregroundHost(ctx context.Context, program string, argv []string, out io.Writer) error {
	return foregroundHostWithUnlock(ctx, program, argv, out, nil)
}

func foregroundHostWithUnlock(ctx context.Context, program string, argv []string, out io.Writer, onReady func()) error {
	// The terminal owns this foreground child; cancellation requests graceful shutdown
	// and enforces a bounded WaitDelay fallback so Windows and hung children always exit.
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	waitDelay := foregroundWaitDelay
	cancelFn := foregroundCancel
	var stopMu sync.Mutex
	var stopClient *workspacehost.V1HostClient
	cmd := exec.CommandContext(child, program, argv...)
	configureForegroundProcess(cmd)
	cmd.WaitDelay = waitDelay
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		stopMu.Lock()
		client := stopClient
		stopMu.Unlock()
		return cancelFn(cmd, client, waitDelay)
	}
	cmd.Dir = filepath.Dir(program)
	// Only project the public startup identity. Service diagnostics, tickets,
	// availability details and any future extra fields are never forwarded.
	reader, writer := io.Pipe()
	cmd.Stdout = writer
	ready := make(chan error, 1)
	go func() {
		var identity bytes.Buffer
		err := readStartIdentity(reader, &identity)
		if err == nil && len(argv) > 0 && argv[0] == "--v1-http-host" {
			cfg, owner, discoveryErr := discoverLocalService(child, workspaceRootFromArgv(argv))
			var started struct {
				InstanceID  string `json:"instance_id"`
				WorkspaceID string `json:"workspace_id"`
				Origin      string `json:"origin"`
			}
			if discoveryErr != nil || owner == nil || !owner.V1 || json.Unmarshal(identity.Bytes(), &started) != nil || started.InstanceID != cfg.InstanceID || started.WorkspaceID != cfg.WorkspaceID || cfg.WorkspaceID != v1LaunchID(argv) || started.Origin != cfg.Origin {
				err = errors.New("foreground V1 Host discovery disagrees with startup")
			} else {
				if owner.V1Ticket != nil {
					if v1Client, clientErr := workspacehost.NewV1HostClient(*owner.V1Ticket); clientErr == nil {
						stopMu.Lock()
						stopClient = v1Client
						stopMu.Unlock()
					}
				}
				err = waitForGateway(child, owner)
			}
		}
		if onReady != nil {
			onReady()
		}
		if err == nil {
			_, err = identity.WriteTo(out)
		}
		if err != nil {
			cancel()
		}
		ready <- err
		_, _ = io.Copy(io.Discard, reader)
		_ = reader.Close()
	}()
	cmd.Env = hostProcessEnvironment(argv)
	err := cmd.Run()
	_ = writer.Close()
	identityErr := <-ready
	if identityErr != nil {
		return identityErr
	}
	if err != nil {
		return errors.New("packaged Host failed or workspace is already owned; no process was replaced")
	}
	return nil
}

func readStartIdentity(input io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	if !scanner.Scan() {
		return errors.New("packaged Host did not report a valid startup identity")
	}
	line := scanner.Bytes()
	if strings.Contains(string(line), "bearer_token") {
		return errors.New("packaged Host startup identity must not include bearer_token")
	}
	var v1 struct {
		Status          string `json:"status"`
		Origin          string `json:"origin"`
		WorkspaceID     string `json:"workspace_id"`
		InstanceID      string `json:"instance_id"`
		ProtocolVersion uint32 `json:"protocol_version"`
		ContractDigest  string `json:"contract_digest"`
	}
	if json.Unmarshal(line, &v1) == nil && v1.Status == "ready" && v1.ContractDigest != "" {
		if v1.ProtocolVersion != workspacehost.AgentEngineProtocolVersion ||
			v1.ContractDigest != workspacehost.AgentCatalogDigest {
			return errors.New("packaged V1 Host reported an incompatible protocol or contract digest")
		}
		if _, err := workspacehost.New(workspacehost.Config{
			Origin:           v1.Origin,
			WorkspaceID:      v1.WorkspaceID,
			InstanceID:       v1.InstanceID,
			ComponentsDigest: v1.ContractDigest,
		}); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]string{
			"status":            "started",
			"origin":            v1.Origin,
			"workspace_id":      v1.WorkspaceID,
			"instance_id":       v1.InstanceID,
			"components_sha256": v1.ContractDigest,
		})
	}
	var id struct {
		Protocol, Origin string
		Version          int
		WorkspaceID      string `json:"workspace_id"`
		InstanceID       string `json:"instance_id"`
		Components       map[string]any
	}
	if json.Unmarshal(line, &id) != nil || id.Protocol != "starry-workspace" || id.Version != 1 || id.Components == nil {
		return errors.New("packaged Host did not report a valid startup identity")
	}
	data, err := json.Marshal(id.Components)
	if err != nil {
		return errors.New("invalid Host components")
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	if _, err = workspacehost.New(workspacehost.Config{Origin: id.Origin, WorkspaceID: id.WorkspaceID, InstanceID: id.InstanceID, ComponentsDigest: digest}); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]string{"status": "started", "origin": id.Origin, "workspace_id": id.WorkspaceID, "instance_id": id.InstanceID, "components_sha256": digest})
}

// The Host atomically creates the invite itself. This preflight never creates, reads,
// replaces or removes a file; the Host must still reject an intervening creator.
func privateNewPath(p string) error {
	parent := filepath.Dir(p)
	if p == "" || !filepath.IsAbs(p) || filepath.Clean(p) != p || !plainPath(parent) || !safeHostTree(parent) {
		return errors.New("provide a new absolute file under a protected, non-symlink directory")
	}
	if runtime.GOOS == "windows" && !privateHostPath(parent) {
		return errors.New("credential destination must inherit private Windows permissions")
	}
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		return errors.New("credential destination must be a new file")
	}
	return nil
}
