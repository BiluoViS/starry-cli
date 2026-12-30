//go:build darwin || linux

package cli

import (
	"os"
	"path/filepath"
	"syscall"
)

func protectPrivateFile(path string) error {
	return os.Chmod(path, 0600)
}

func replacePrivateFile(src, dst string) error {
	return os.Rename(src, dst)
}

func verifyTrustedProgramHandle(_ *os.File, info os.FileInfo) bool {
	return info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0
}

func privateHostPath(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().Perm()&0077 == 0 && safeHostTree(path)
}

// A pinned file digest cannot prevent path replacement after verification. Never
// launch from a package or workspace controlled by a different local principal.
func safeHostTree(path string) bool {
	for p := path; ; p = filepath.Dir(p) {
		st, err := os.Lstat(p)
		if err != nil {
			return false
		}
		stat, ok := st.Sys().(*syscall.Stat_t)
		if !ok || (stat.Uid != 0 && uint32(os.Geteuid()) != stat.Uid) {
			return false
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return false
		}
		if st.Mode().Perm()&0022 != 0 && !(st.IsDir() && st.Mode()&os.ModeSticky != 0 && p != path) {
			return false
		}
		if p == filepath.Dir(p) {
			return true
		}
	}
}
