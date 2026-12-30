package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Only test subprocess trees use this profile. The deny rules are inherited
// by detached owners and supervised companions. There is no unsandboxed retry.
const isolatedMacProfile = `(version 1)
(allow default)
(deny mach-lookup (global-name-regex #"^com\.apple\.(security|Security|keychain|Keychain|authd|LocalAuthentication)"))
(deny file-read* file-write* (regex #"/(Keychains|Keychain)(/|$)"))
(deny process-exec (literal "/usr/bin/security"))
(deny network-outbound (remote ip "*:*"))
(allow network-outbound (remote ip "localhost:*"))`

// sandbox-exec cannot apply a second profile inside a macOS seatbelt.
// The isolated runner may instead pre-create a synthetic denial fixture and
// apply its stricter profile to the entire Go process tree. The launcher must
// check the inherited kernel policy in the child before every exec. Neither an
// environment switch nor an inaccessible file alone authorizes an exec.
const inheritedMacLauncher = `
import ctypes, os, sys
check = ctypes.CDLL("/usr/lib/libsandbox.dylib").sandbox_check
check.argtypes = [ctypes.c_int, ctypes.c_char_p, ctypes.c_int]
def require(ok):
    if not ok:
        raise SystemExit("required inherited test sandbox is missing")
def denied(op, kind, path):
    require(check(os.getpid(), op, kind, os.fsencode(path)) == 1)
require(check(os.getpid(), None, 0) == 1)
require(check(os.getpid(), b"network-outbound", 0) == 1)
require(check(os.getpid(), b"mach-lookup", 0) == 1)
for service in ["securityd", "secd", "SecurityServer", "security.agent",
                "trustd", "authd", "WindowServer", "windowserver.active",
                "coreservices.launchservicesd"]:
    denied(b"mach-lookup", 2, "com.apple." + service)
for name in ["security", "open", "osascript"]:
    denied(b"file-read-data", 1, "/usr/bin/" + name)
canary = os.path.join(sys.argv[1], "fixture", "Keychains", "canary")
for path in [canary, "/Users/synthetic/denial-control", "/Library/Keychains/denial-control"]:
    for op in [b"file-read-data", b"file-write-data"]:
        denied(op, 1, path)
with open(os.path.join(sys.argv[1], "control"), "rb") as f:
    require(f.read(11).strip() == b"synthetic")
try:
    open(canary, "rb").close()
except PermissionError:
    pass
else:
    raise SystemExit("synthetic read was not denied")
os.execv(sys.argv[2], sys.argv[2:])
`

// The parent must opt into BOTH constraints. Do not silently repair a
// missing lock on a machine whose ordinary CLI defaults to the OS vault.
func deviceTestIsolation() error {
	if os.Getenv("STARRY_CLI_TEST_MODE") != "isolated-mock" || os.Getenv("STARRY_VAULT_MODE") != "locked" {
		return errors.New("real device tests require STARRY_CLI_TEST_MODE=isolated-mock and STARRY_VAULT_MODE=locked")
	}
	return nil
}

func isolatedDeviceCommand(ctx context.Context, home, executable string, args ...string) (*exec.Cmd, error) {
	if err := deviceTestIsolation(); err != nil {
		return nil, err
	}
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil || !filepath.IsAbs(home) || !plainPath(home) || !strings.HasPrefix(home, tmp+string(filepath.Separator)) {
		return nil, errors.New("isolated device tests require a canonical private temporary home")
	}
	info, err := os.Stat(home)
	if err != nil || !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0700) {
		return nil, errors.New("isolated device test home is not private")
	}
	for i, arg := range args {
		if strings.HasPrefix(arg, "--vault-mode=") || (arg == "--vault-mode" && (i+1 == len(args) || args[i+1] != "locked")) {
			return nil, errors.New("refusing non-locked vault in device test")
		}
	}
	if !filepath.IsAbs(executable) {
		return nil, errors.New("isolated device executable must be absolute")
	}
	if runtime.GOOS == "darwin" {
		switch os.Getenv("STARRY_CLI_TEST_SANDBOX") {
		case "":
			args = append([]string{"-p", isolatedMacProfile, executable}, args...)
			executable = "/usr/bin/sandbox-exec"
		case "inherited":
			args = append([]string{"-I", "-S", "-B", "-c", inheritedMacLauncher, tmp, executable}, args...)
			executable = "/Applications/Xcode.app/Contents/Developer/usr/bin/python3"
		default:
			return nil, errors.New("unknown device test sandbox")
		}
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.Dir = home
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "CFFIXED_USER_HOME=" + home, "TMPDIR=" + home, "TMP=" + home, "TEMP=" + home,
		"STARRY_CLI_TEST_MODE=isolated-mock", "STARRY_VAULT_MODE=locked"}
	if runtime.GOOS == "windows" {
		cmd.Env = append(cmd.Env, "USERPROFILE="+home, "LOCALAPPDATA="+home, "APPDATA="+home, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	return cmd, nil
}

func TestIsolatedDeviceCommandFailsClosed(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARRY_VAULT_KEY_HEX", "must-not-inherit")
	for _, pair := range [][2]string{{"", "locked"}, {"real", "locked"}, {"isolated-mock", ""}, {"isolated-mock", "os"}, {"isolated-mock", "ephemeral"}} {
		t.Setenv("STARRY_CLI_TEST_MODE", pair[0])
		t.Setenv("STARRY_VAULT_MODE", pair[1])
		if cmd, err := isolatedDeviceCommand(context.Background(), home, exe); err == nil || cmd != nil {
			t.Fatal("unsafe environment created a command")
		}
	}
	t.Setenv("STARRY_VAULT_MODE", "locked")
	for _, args := range [][]string{{"--vault-mode", "os"}, {"--vault-mode"}, {"--vault-mode=os"}} {
		if cmd, err := isolatedDeviceCommand(context.Background(), home, exe, args...); err == nil || cmd != nil {
			t.Fatal("unsafe argument created a command")
		}
	}
	if cmd, err := isolatedDeviceCommand(context.Background(), "", exe); err == nil || cmd != nil {
		t.Fatal("missing isolated home accepted")
	}
	if runtime.GOOS == "darwin" {
		t.Setenv("STARRY_CLI_TEST_SANDBOX", "disabled")
		if cmd, err := isolatedDeviceCommand(context.Background(), home, exe); err == nil || cmd != nil {
			t.Fatal("unknown sandbox accepted")
		}
		t.Setenv("STARRY_CLI_TEST_SANDBOX", "")
	}
	cmd, err := isolatedDeviceCommand(context.Background(), home, exe)
	if err != nil {
		t.Fatal(err)
	}
	env := "\n" + strings.Join(cmd.Env, "\n") + "\n"
	if !strings.Contains(env, "\nSTARRY_VAULT_MODE=locked\n") || !strings.Contains(env, "\nHOME="+home+"\n") || strings.Contains(env, "STARRY_VAULT_KEY_HEX") {
		t.Fatal("child environment not isolated")
	}
	if runtime.GOOS == "darwin" && cmd.Path != "/usr/bin/sandbox-exec" {
		t.Fatal("missing macOS isolation")
	}
}

// Exercise the sandbox against a disposable denial canary only. No system
// keychain path, credential API or credential utility is probed.
func TestIsolatedDeviceSandbox(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("STARRY_CLI_TEST_MODE") == "" {
		t.Skip("opt-in macOS sandbox check")
	}
	if err := deviceTestIsolation(); err != nil {
		t.Fatal(err)
	}
	fixture := "sandbox-fixture/Keychains/denial-canary"
	if os.Getenv("STARRY_TEST_CANARY") == "1" {
		home, err := os.Getwd()
		if err != nil || os.Getenv("HOME") != home || os.Getenv("TMPDIR") != home {
			t.Fatal("child directories not isolated")
		}
		if base := os.Getenv("STARRY_TEST_INHERITED_CANARY"); base != "" {
			if !filepath.IsAbs(base) || !strings.HasPrefix(home, base+string(filepath.Separator)) {
				t.Fatal("invalid canary root")
			}
			fixture = filepath.Join(base, "fixture", "Keychains", "canary")
		}
		if _, err := os.ReadFile(fixture); !os.IsPermission(err) {
			t.Fatal("synthetic canary read was not denied")
		}
		child := strings.Join(hostProcessEnvironment([]string{"--v1-http-host", "--vault-mode", "locked"}), "\n")
		for _, item := range []string{"STARRY_VAULT_MODE=locked", "STARRY_CLI_TEST_MODE=isolated-mock", "HOME=" + home, "CFFIXED_USER_HOME=" + home, "TMPDIR=" + home} {
			if !strings.Contains(child, item) {
				t.Fatal("second exec dropped the isolated environment")
			}
		}
		return
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	inherited := os.Getenv("STARRY_CLI_TEST_SANDBOX") == "inherited"
	if !inherited {
		path := filepath.Join(home, fixture)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := isolatedDeviceCommand(t.Context(), home, exe, "-test.run=^TestIsolatedDeviceSandbox$", "-test.v")
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(cmd.Env, "STARRY_TEST_CANARY=1")
	if inherited {
		base, err := filepath.EvalSymlinks(os.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		cmd.Env = append(cmd.Env, "STARRY_TEST_INHERITED_CANARY="+base)
	}
	raw, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(raw), "--- PASS: TestIsolatedDeviceSandbox") {
		t.Fatalf("sandbox canary failed: %v %s", err, raw)
	}
	t.Log("private synthetic canary denied, child and Host environment locked")
}
