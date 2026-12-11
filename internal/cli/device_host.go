package cli

import (
	"bufio"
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
		f.StringVar(&cfg.Origin, "origin", "", "")
		f.StringVar(&cfg.WorkspaceID, "workspace", "", "")
		f.StringVar(&cfg.InstanceID, "instance", "", "")
		f.StringVar(&cfg.ComponentsDigest, "components", "", "")
		if f.Parse(args[1:]) != nil || f.NArg() != 0 {
			return report(stderr, errors.New("invalid host-status options"))
		}
		c, err := workspacehost.New(cfg)
		if err != nil {
			return report(stderr, err)
		}
		probe, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		if err = c.Identify(probe); err != nil {
			return report(stderr, err)
		}
		if err = json.NewEncoder(out).Encode(map[string]string{"status": "identity_verified"}); err != nil {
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
	*root = canonicalRoot
	if args[0] != "host-discover" && !*foreground {
		// Serialize management for the library, even when callers use
		// different program directories. The Host still owns the writer lock.
		runtimeDir := filepath.Join(*root, "runtime")
		if err := os.Mkdir(runtimeDir, 0700); err != nil && !os.IsExist(err) {
			return report(stderr, errors.New("cannot prepare Host management directory"))
		}
		if !plainPath(runtimeDir) || !safeHostTree(runtimeDir) {
			return report(stderr, errors.New("Host management requires a protected runtime directory"))
		}
		lockDir := filepath.Join(runtimeDir, hostControlDirectory)
		if err := os.Mkdir(lockDir, 0700); err != nil && !os.IsExist(err) {
			return report(stderr, errors.New("cannot prepare Host management lock"))
		}
		if !plainPath(lockDir) || !privateHostPath(lockDir) {
			return report(stderr, errors.New("Host management requires a private lock directory"))
		}
		lock, err := lockConfig(ctx, filepath.Join(lockDir, "owner"))
		if err != nil {
			return report(stderr, errors.New("Host management is busy or the selected library cannot be locked"))
		}
		defer closeConfigLock(lock)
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
	var staged installedPrograms
	var managed string
	var installLock *os.File
	if args[0] == "host-upgrade" {
		if *source == "" || *credential == "" || *invite != "" || *foreground {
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
	}
	if args[0] == "host-stop" || args[0] == "host-restart" || args[0] == "host-upgrade" {
		if *credential == "" || owner == nil {
			return report(stderr, errors.New("Host management requires a running selected library and its admin credential"))
		}
		if args[0] == "host-restart" {
			programs, err := managedProgramRoot(*directory)
			if err != nil {
				return report(stderr, err)
			}
			if _, err := activeProgramPackage(programs); err != nil {
				return report(stderr, err)
			}
			*directory = programs
		}
		client, grant, err := connectLocalCredential(ctx, *root, *credential)
		if err != nil {
			return report(stderr, err)
		}
		image, started, alive, err := localProcessImage(ctx, owner.PID)
		if err != nil {
			return report(stderr, err)
		}
		if !alive {
			return report(stderr, errors.New("Host stopped before the management request"))
		}
		if err := client.VerifyProcess(ctx, owner.PID, owner.Generation); err != nil {
			return report(stderr, err)
		}
		if err := client.Stop(ctx, grant); err != nil {
			return report(stderr, err)
		}
		if err := waitForStoppedHost(ctx, *root, owner, image, started); err != nil {
			return report(stderr, err)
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
		return writeDiscoveredHost(out, stderr, cfg, owner, "reused")
	}
	if *source != "" && args[0] != "host-upgrade" {
		return report(stderr, errors.New("install the package before starting its service"))
	}
	exe, err := executable()
	if err != nil {
		return report(stderr, errors.New("cannot locate packaged CLI"))
	}
	if *directory != "" || *pin == "" {
		managed, err := managedProgramRoot(*directory)
		if err != nil {
			return report(stderr, err)
		}
		active, err := activeProgramPackage(managed)
		if err != nil {
			return report(stderr, err)
		}
		inventory, err := verifyProgramPackage(active.Directory, active.Digest)
		if err != nil {
			return report(stderr, err)
		}
		exe = filepath.Join(active.Directory, "components", inventory.Release, "bin", programName("starry-cli"))
		*pin = active.Digest
	}
	program, argv, err := hostLaunch(exe, *root, *pin, *port)
	if err != nil {
		return report(stderr, err)
	}
	if *invite != "" {
		if err = privateNewPath(*invite); err != nil {
			return report(stderr, err)
		}
		argv = append(argv, "--edition-pairing-file", *invite)
	}
	if err := registerProgram(*root, program); err != nil {
		return report(stderr, err)
	}
	if *foreground {
		run = foregroundHost
	}
	if err = run(ctx, program, argv, out); err != nil {
		return report(stderr, err)
	}
	return 0
}

const hostControlDirectory = ".host-management"

func hostLaunch(exe, root, pin string, port int) (string, []string, error) {
	fail := func(msg string) (string, []string, error) { return "", nil, errors.New(msg) }
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || !plainPath(root) || !safeHostTree(root) {
		return fail("provide an existing private absolute workspace directory without links")
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() || !privateHostPath(root) {
		return fail("workspace must be a private directory")
	}
	// A management lock by itself is not a workspace layout.
	entries, err := os.ReadDir(root)
	if err != nil {
		return fail("cannot inspect workspace")
	}
	empty := len(entries) == 0
	if len(entries) == 1 && entries[0].IsDir() && entries[0].Name() == "runtime" {
		runtimeDir := filepath.Join(root, "runtime")
		runtimeEntries, err := os.ReadDir(runtimeDir)
		if err == nil && len(runtimeEntries) == 1 &&
			runtimeEntries[0].Name() == hostControlDirectory && runtimeEntries[0].IsDir() {
			lockDir := filepath.Join(runtimeDir, hostControlDirectory)
			lockEntries, err := os.ReadDir(lockDir)
			empty = err == nil && len(lockEntries) == 1 &&
				lockEntries[0].Name() == "owner.lock" && lockEntries[0].Type().IsRegular() &&
				privateHostPath(filepath.Join(lockDir, "owner.lock"))
		}
	}
	if !empty {
		layout := filepath.Join(root, "runtime", "layout-v1.json")
		data, e := smallRegular(layout, 64<<10)
		var marker struct {
			Storage string `json:"storage_mode"`
			Status  string `json:"status"`
			Version int    `json:"layout_version"`
		}
		if e != nil || json.Unmarshal(data, &marker) != nil || marker.Storage != "host" || marker.Status != "committed" || (marker.Version != 1 && marker.Version != 2) {
			if e == nil || !permittedLocalBootstrap(root) {
				return fail("workspace must be empty or a committed Host layout; no migration is performed")
			}
		}
	}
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
		return "", nil, err
	}
	if inventory.Release != filepath.Base(release) {
		return fail("incompatible workspace distribution")
	}
	return filepath.Join(base, programName("starry-workspace-host")), []string{"--workspace", root, "--runtime", filepath.Join(base, programName("starry-host-desktop")), "--local-service", "1", "--bind", "127.0.0.1", "--port", strconv.Itoa(port), "--injection-port", "0", "--injection-discovery", filepath.Join(root, "runtime", "terminal-injection.json")}, nil
}

func writeDiscoveredHost(out, stderr io.Writer, cfg workspacehost.Config, owner *localServiceRecord, status string) int {
	return reportDeviceJSON(out, stderr, map[string]any{
		"status": status, "origin": cfg.Origin, "workspace_id": cfg.WorkspaceID,
		"instance_id": cfg.InstanceID, "components_sha256": cfg.ComponentsDigest,
		"service_pid": owner.PID, "generation": owner.Generation,
	})
}

func waitForStoppedHost(ctx context.Context, root string, owner *localServiceRecord, image, started string) error {
	deadline, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		file := filepath.Join(root, "runtime", "local-service.json")
		if _, err := os.Lstat(file); os.IsNotExist(err) {
			// The Host withdraws discovery before draining its workers and
			// releasing the workspace writer handle.
			current, currentStart, alive, err := localProcessImage(deadline, owner.PID)
			if err != nil && deadline.Err() == nil {
				return err
			}
			if err == nil && (!alive || current != image || currentStart != started) {
				return nil
			}
		} else {
			raw, err := readPrivateDeviceFile(file, 64<<10)
			var record localServiceRecord
			if err != nil || transport.DecodeInput(raw, &record) != nil || record.Generation != owner.Generation {
				// Withdrawal can race opening the record.
				if _, statErr := os.Lstat(file); os.IsNotExist(statErr) {
					continue
				}
				return errors.New("Host changed during shutdown; no other owner was stopped")
			}
		}
		select {
		case <-deadline.Done():
			return errors.New("Host shutdown is pending; repeat discovery before another management action")
		case <-ticker.C:
		}
	}
}

func detachedHost(ctx context.Context, program string, argv []string, out io.Writer) error {
	cmd := exec.Command(program, argv...)
	configureDetachedProcess(cmd)
	cmd.Dir = filepath.Dir(program)
	cmd.Env = localHostEnvironment()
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
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	deadline, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	root := argv[1]
	for {
		cfg, owner, err := discoverLocalService(deadline, root)
		if err != nil {
			return err
		}
		if owner != nil {
			return json.NewEncoder(out).Encode(map[string]any{
				"status": "started", "origin": cfg.Origin, "workspace_id": cfg.WorkspaceID,
				"instance_id": cfg.InstanceID, "components_sha256": cfg.ComponentsDigest,
				"service_pid": owner.PID, "generation": owner.Generation,
			})
		}
		select {
		case err := <-exited:
			return hostStartupExit(err)
		case <-deadline.Done():
			return errors.New("Host startup is pending; inspect the selected workspace")
		case <-ticker.C:
		}
	}
}

func hostStartupExit(err error) error {
	var failure *exec.ExitError
	if errors.As(err, &failure) && failure.ExitCode() >= 0 {
		return errors.New("Host exited before reporting startup (exit " + strconv.Itoa(failure.ExitCode()) + ")")
	}
	return errors.New("Host exited before reporting startup")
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

func foregroundHost(ctx context.Context, program string, argv []string, out io.Writer) error {
	// The terminal owns this foreground child; an interrupt asks the official Host to shut down normally.
	cmd := exec.CommandContext(ctx, program, argv...)
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.Dir = filepath.Dir(program)
	// Only project the public startup identity. Service diagnostics, tickets,
	// availability details and any future extra fields are never forwarded.
	reader, writer := io.Pipe()
	cmd.Stdout = writer
	ready := make(chan error, 1)
	go func() {
		ready <- readStartIdentity(reader, out)
		_, _ = io.Copy(io.Discard, reader)
		_ = reader.Close()
	}()
	cmd.Env = localHostEnvironment()
	err := cmd.Run()
	_ = writer.Close()
	identityErr := <-ready
	if err != nil {
		return errors.New("packaged Host failed or workspace is already owned; no process was replaced")
	}
	return identityErr
}

func readStartIdentity(input io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	var id struct {
		Protocol, Origin string
		Version          int
		WorkspaceID      string `json:"workspace_id"`
		InstanceID       string `json:"instance_id"`
		Components       map[string]any
	}
	if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &id) != nil || id.Protocol != "starry-workspace" || id.Version != 1 || id.Components == nil {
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
