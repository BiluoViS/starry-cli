package cli

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32     = syscall.NewLazyDLL("kernel32.dll")
	lockFileEx   = kernel32.NewProc("LockFileEx")
	unlockFileEx = kernel32.NewProc("UnlockFileEx")
)

func lockState(file *os.File) error {
	var overlapped syscall.Overlapped
	ok, _, err := lockFileEx.Call(file.Fd(), 3, 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
	if ok == 0 {
		return err
	}
	return nil
}

func unlockState(file *os.File) {
	var overlapped syscall.Overlapped
	unlockFileEx.Call(file.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
}

func hostLockHeld(path string) bool {
	if !plainPath(path) {
		return false
	}
	st, err := os.Lstat(path)
	if err != nil || st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() || st.Size() > 4096 {
		return false
	}
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		var errno syscall.Errno
		return errors.As(err, &errno) && (errno == 32 || errno == 33)
	}
	defer f.Close()
	var overlapped syscall.Overlapped
	ok, _, err := lockFileEx.Call(f.Fd(), 1, 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
	if ok == 0 {
		var errno syscall.Errno
		return errors.As(err, &errno) && errno == 33
	}
	unlockState(f)
	return false
}
