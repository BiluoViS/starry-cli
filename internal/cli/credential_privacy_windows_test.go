package cli

import (
	"os"
	"path/filepath"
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
