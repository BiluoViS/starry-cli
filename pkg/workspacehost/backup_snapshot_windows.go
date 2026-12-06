package workspacehost

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func createBackupSnapshot() (*os.File, error) {
	dir, err := filepath.Abs(os.TempDir())
	if err != nil {
		return nil, err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	drive := filepath.VolumeName(dir)
	if len(drive) != 2 || drive[1] != ':' {
		return nil, errors.New("private edition snapshot requires a local volume")
	}
	root, err := windows.UTF16PtrFromString(drive + `\`)
	if err != nil || windows.GetDriveType(root) != windows.DRIVE_FIXED {
		return nil, errors.New("private edition snapshot requires a local fixed volume")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return nil, err
	}
	attributes := windows.SecurityAttributes{SecurityDescriptor: sd}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, ".starry-edition-archive-"+hex.EncodeToString(entropy[:]))
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	// Create the ACL before writing any bytes, admit no sharing, and leave
	// deletion to the kernel even when the CLI is terminated.
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE,
		0, &attributes, windows.CREATE_NEW,
		windows.FILE_ATTRIBUTE_TEMPORARY|windows.FILE_FLAG_DELETE_ON_CLOSE, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(handle), path)
	if f == nil {
		windows.CloseHandle(handle)
		return nil, errors.New("cannot open private edition snapshot")
	}
	return f, nil
}
