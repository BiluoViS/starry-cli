package cli

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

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
