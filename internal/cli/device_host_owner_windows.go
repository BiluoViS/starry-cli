package cli

import (
	"errors"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows private file DACL contract shared with GUI (workspace_private_file_io.dart):
// protected DACL granting Full Access strictly to OWNER RIGHTS (OW) and SYSTEM (SY).
const windowsPrivateFileSDDL = "D:P(A;;FA;;;OW)(A;;FA;;;SY)"

func protectPrivateFile(path string) error {
	sd, err := windows.SecurityDescriptorFromString(windowsPrivateFileSDDL)
	if err != nil {
		return errors.New("cannot build protected Windows DACL")
	}
	dacl, present, err := sd.DACL()
	if err != nil || !present || dacl == nil {
		return errors.New("cannot extract protected Windows DACL")
	}
	if err := windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	); err != nil {
		return errors.New("cannot apply protected Windows DACL")
	}
	return nil
}

func replacePrivateFile(src, dst string) error {
	from, err := windows.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func verifyTrustedProgramHandle(file *os.File, _ os.FileInfo) bool {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	userSID := user.User.Sid.String()
	privilegedOwner := func(sid string) bool {
		switch sid {
		case userSID, "S-1-5-18", "S-1-5-32-544",
			"S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464":
			return true
		}
		return false
	}
	sd, err := windows.GetSecurityInfo(
		windows.Handle(file.Fd()),
		windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil || !privilegedOwner(owner.String()) {
		return false
	}
	flags, _, err := sd.Control()
	if err != nil {
		return false
	}
	dacl, present, err := sd.DACL()
	if err != nil || !present || dacl == nil {
		return false
	}
	aces := make([]windowsDACLACE, 0, dacl.AceCount)
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if windows.GetAce(dacl, i, &ace) != nil || ace == nil {
			return false
		}
		entry := windowsDACLACE{
			Type:  ace.Header.AceType,
			Flags: ace.Header.AceFlags,
			Mask:  uint32(ace.Mask),
		}
		if ace.Header.AceType == windows.ACCESS_ALLOWED_ACE_TYPE {
			entry.SID = (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		}
		aces = append(aces, entry)
	}
	return isValidWindowsTrustedProgramDACL(flags&windows.SE_DACL_PROTECTED != 0, userSID, aces)
}

// Verify the NTFS ACLs all the way up the path: a trusted file can still be
// replaced or redirected by an untrusted principal with parent delete rights.
func safeHostTree(path string) bool {
	return protectedWindowsPath(path, false)
}

func privateHostPath(path string) bool {
	return protectedWindowsPath(path, true)
}

func protectedWindowsPath(path string, private bool) bool {
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' || !filepath.IsAbs(path) {
		return false
	}
	root, err := windows.UTF16PtrFromString(volume + `\`)
	if err != nil || windows.GetDriveType(root) != windows.DRIVE_FIXED {
		return false
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false
	}
	userSID := user.User.Sid.String()
	privileged := func(sid string) bool {
		switch sid {
		case userSID, "S-1-5-18", "S-1-5-32-544",
			"S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464":
			return true
		}
		return false
	}
	for current := path; ; current = filepath.Dir(current) {
		name, err := windows.UTF16PtrFromString(current)
		if err != nil {
			return false
		}
		attrs, err := windows.GetFileAttributes(name)
		if err != nil || attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return false
		}
		sd, err := windows.GetNamedSecurityInfo(current, windows.SE_FILE_OBJECT,
			windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			return false
		}
		owner, _, err := sd.Owner()
		if err != nil || owner == nil || !privileged(owner.String()) {
			return false
		}
		dacl, _, err := sd.DACL()
		if err != nil || dacl == nil {
			return false
		}
		const (
			writeData       = 0x0002
			appendData      = 0x0004
			writeEA         = 0x0010
			deleteChild     = 0x0040
			writeAttributes = 0x0100
		)
		write := windows.ACCESS_MASK(writeData | appendData | writeEA | deleteChild | writeAttributes |
			windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL)
		if current != path && attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
			// Creation of an unrelated child cannot replace an existing plain
			// protected entry. DELETE_CHILD and ACL/redirect rights still fail.
			write &^= writeData | appendData
		}
		for i := uint32(0); i < uint32(dacl.AceCount); i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			if windows.GetAce(dacl, i, &ace) != nil || ace == nil {
				return false
			}
			if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 &&
				!(private && current == path && attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0) {
				continue
			}
			switch ace.Header.AceType {
			case windows.ACCESS_DENIED_ACE_TYPE:
				continue // A deny entry grants no rights.
			case windows.ACCESS_ALLOWED_ACE_TYPE:
				sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
				name := sid.String()
				if privileged(name) || name == "S-1-3-4" { // OWNER RIGHTS
					continue
				}
				if (private && current == path && ace.Mask != 0) || ace.Mask&write != 0 {
					return false
				}
			default:
				return false // Unknown/conditional grants fail closed.
			}
		}
		if parent := filepath.Dir(current); parent == current {
			return true
		}
	}
}
