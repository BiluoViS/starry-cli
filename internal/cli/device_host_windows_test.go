package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsHostPathRejectsWritableAndInheritedPublicACL(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, probe := range []struct {
		name    string
		grant   string
		safe    bool
		private bool
	}{
		{"owner only", "", true, true},
		{"public read", "(A;;FR;;;WD)", true, false},
		{"public write", "(A;;FW;;;WD)", false, false},
		{"inheritable public read", "(A;OICIIO;FR;;;WD)", true, false},
	} {
		t.Run(probe.name, func(t *testing.T) {
			dir := filepath.Join(root, probe.name)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			descriptor, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" +
				user.User.Sid.String() + ")" + probe.grant)
			if err != nil {
				t.Fatal(err)
			}
			dacl, _, err := descriptor.DACL()
			if err != nil {
				t.Fatal(err)
			}
			if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
				windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
				nil, nil, dacl, nil); err != nil {
				t.Fatal(err)
			}
			if safeHostTree(dir) != probe.safe || privateHostPath(dir) != probe.private {
				t.Fatal("path trust did not match the effective and inherited DACL")
			}
		})
	}
}

func TestWindowsHostProcessHasStableNativeCreationMarker(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, marker, running, err := localProcessImage(context.Background(), os.Getpid())
	if err != nil || !running || !strings.EqualFold(image, executable) {
		t.Fatalf("current image not verified: running=%v err=%v", running, err)
	}
	ticks, err := strconv.ParseUint(marker, 10, 64)
	if err != nil || ticks == 0 {
		t.Fatal("missing creation timestamp")
	}
	if _, next, running, err := localProcessImage(context.Background(), os.Getpid()); err != nil || !running || next != marker {
		t.Fatal("native creation timestamp changed for the same process")
	}
}

func TestWindowsForegroundHostCancelBoundedExit(t *testing.T) {
	prevDelay := foregroundWaitDelay
	foregroundWaitDelay = 200 * time.Millisecond
	t.Cleanup(func() { foregroundWaitDelay = prevDelay })

	cmdExe := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	if _, err := os.Stat(cmdExe); err != nil {
		t.Skipf("cmd.exe unavailable: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := foregroundHost(ctx, cmdExe, []string{"/C", "ping -n 6 127.0.0.1 >nul"}, io.Discard)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected cancelled Windows foreground host to return an error")
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("Windows foreground host cancel exceeded bounded exit: %v", elapsed)
	}
}

func TestWindowsTrustedProgramPrivateDACLContract(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	userSID := user.User.Sid.String()
	// Make root private so privateHostPath accepts the workspace tree.
	rootSD, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + userSID + ")")
	if err != nil {
		t.Fatal(err)
	}
	rootDACL, _, err := rootSD.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(root, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, rootDACL, nil); err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := registerProgram(root, exe); err != nil {
		t.Fatalf("registerProgram failed on Windows: %v", err)
	}
	registry := filepath.Join(root, "runtime", "trusted-programs", jsonDigest(exe)+".json")
	sd, err := windows.GetNamedSecurityInfo(registry, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo failed: %v", err)
	}
	sddl := sd.String()
	if sddl != "D:P(A;;FA;;;OW)(A;;FA;;;SY)" && sddl != "D:P(A;;FA;;;SY)(A;;FA;;;OW)" {
		t.Fatalf("trusted-programs file SDDL = %q, want GUI-compatible protected OW+SY DACL", sddl)
	}
	if _, err := readTrustedProgramFile(registry, 4096); err != nil {
		t.Fatalf("readTrustedProgramFile rejected CLI-written protected registration: %v", err)
	}
	// Idempotent re-registration must succeed without breaking the protected DACL.
	if err := registerProgram(root, exe); err != nil {
		t.Fatalf("second registerProgram failed: %v", err)
	}

	applySDDL := func(t *testing.T, sddlText string, flags windows.SECURITY_INFORMATION) {
		t.Helper()
		desc, err := windows.SecurityDescriptorFromString(sddlText)
		if err != nil {
			t.Fatal(err)
		}
		dacl, _, err := desc.DACL()
		if err != nil {
			t.Fatal(err)
		}
		if err := windows.SetNamedSecurityInfo(registry, windows.SE_FILE_OBJECT, flags, nil, nil, dacl, nil); err != nil {
			t.Fatal(err)
		}
	}

	// GUI alternate ACE order (SY)(OW) must be accepted.
	applySDDL(t, "D:P(A;;FA;;;SY)(A;;FA;;;OW)", windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if _, err := readTrustedProgramFile(registry, 4096); err != nil {
		t.Fatalf("readTrustedProgramFile rejected GUI (SY)(OW) protected DACL: %v", err)
	}

	// Unprotected inherited DACL must be rejected.
	applySDDL(t, "D:(A;;FA;;;"+userSID+")(A;;FA;;;SY)", windows.DACL_SECURITY_INFORMATION|windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	if _, err := readTrustedProgramFile(registry, 4096); err == nil {
		t.Fatal("readTrustedProgramFile accepted unprotected inherited DACL")
	}

	// Protected DACL granting BUILTIN\Administrators (BA) or Everyone (WD) must be rejected.
	for _, bad := range []string{
		"D:P(A;;FA;;;OW)(A;;FA;;;SY)(A;;FA;;;BA)",
		"D:P(A;;FA;;;OW)(A;;FA;;;SY)(A;;FR;;;WD)",
	} {
		applySDDL(t, bad, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION)
		if _, err := readTrustedProgramFile(registry, 4096); err == nil {
			t.Fatalf("readTrustedProgramFile accepted overly broad DACL %q", bad)
		}
	}
}
