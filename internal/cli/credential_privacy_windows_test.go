package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Create an independent synthetic fixture. os.Chmod(0644) on Windows cannot
// grant another principal read access, and no existing ACL should be edited.
func publicCredentialFixture(t *testing.T, _ string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "public-example.json")
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	sd, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;;FA;;;" + sid + ")(A;;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	sa := windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, &sa,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), path)
	_, err = f.WriteString("{\"apiKey\":\"stai_example\"}")
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		t.Fatal("cannot persist example")
	}
	return path
}

// Assert the writer's exact grants independently of the production reader.
func assertCredentialPrivate(t *testing.T, path string) {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !owner.Equals(user.User.Sid) {
		t.Fatal("unexpected config owner")
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil || dacl.AceCount != 2 {
		t.Fatal("unexpected config ACL")
	}
	want := map[string]bool{"S-1-5-18": true, user.User.Sid.String(): true}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, i, &ace) != nil || ace == nil ||
			ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != 0 ||
			ace.Mask != windows.ACCESS_MASK(0x001f01ff) /* FILE_ALL_ACCESS (SDDL FA) */ {
			t.Fatal("unexpected config access entry")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		if !want[sid] {
			t.Fatal("unexpected config access principal")
		}
		delete(want, sid)
	}
	if len(want) != 0 {
		t.Fatal("missing expected config access principal")
	}
}

func TestCreateCredentialTempProtectsDACLUnderInheritedParentACL(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("get token user: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "sandbox-inherited")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// Grant Builtin Users (S-1-5-32-545) an inheritable (OI)(CI) read/execute ACE
	// on the parent directory to simulate sandbox group inheritance (e.g. CodexSandboxUsers).
	sid := user.User.Sid.String()
	parentSD, err := windows.SecurityDescriptorFromString(
		"D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + sid + ")(A;OICI;FRFX;;;BU)",
	)
	if err != nil {
		t.Fatalf("build parent sd: %v", err)
	}
	parentDACL, _, err := parentSD.DACL()
	if err != nil || parentDACL == nil {
		t.Fatalf("extract parent dacl: %v", err)
	}
	if err := windows.SetNamedSecurityInfo(
		dir,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, parentDACL, nil,
	); err != nil {
		t.Fatalf("set parent dacl: %v", err)
	}

	cfgPath := filepath.Join(dir, "config.json")
	if err := saveConfig(cfgPath, config{BackendURL: "https://example.com", APIKey: "stai_private_win"}); err != nil {
		t.Fatalf("saveConfig failed under inherited parent ACL: %v", err)
	}
	assertCredentialPrivate(t, cfgPath)

	file, err := os.Open(cfgPath)
	if err != nil {
		t.Fatalf("open saved config: %v", err)
	}
	defer file.Close()
	if !credentialFilePrivate(file, nil) {
		t.Fatal("saved credential file failed credentialFilePrivate")
	}

	sd, err := windows.GetSecurityInfo(
		windows.Handle(file.Fd()),
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION,
	)
	runtime.KeepAlive(file)
	if err != nil || sd == nil {
		t.Fatalf("get saved file security info: %v", err)
	}
	ctrl, _, err := sd.Control()
	if err != nil {
		t.Fatalf("get security descriptor control: %v", err)
	}
	if ctrl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("expected SE_DACL_PROTECTED to be set, control=0x%x", ctrl)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("get saved file dacl: %v", err)
	}
	if dacl.AceCount != 2 {
		t.Fatalf("expected 2 explicit ACEs (SYSTEM + current user), got %d", dacl.AceCount)
	}

	t.Setenv("STARRY_API_BASE", "")
	t.Setenv("STARRY_API_KEY", "")
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		t.Fatalf("loadConfig failed: %v", err)
	}
	if cfg.APIKey != "stai_private_win" {
		t.Fatalf("unexpected api key: %q", cfg.APIKey)
	}
}
