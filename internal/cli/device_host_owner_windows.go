package cli

import (
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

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
