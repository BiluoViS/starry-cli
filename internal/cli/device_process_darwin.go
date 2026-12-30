package cli

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"syscall"
	"unsafe"
)

// Query the kernel's executable path, not argv. /bin/ps is setuid on macOS
// and cannot be executed by a sandboxed CLI. Keep CGO-disabled builds working.
func localProcessImage(ctx context.Context, pid int) (string, string, bool, error) {
	if pid <= 0 || int(int32(pid)) != pid {
		return "", "", false, errors.New("invalid Host process ID")
	}
	if err := ctx.Err(); err != nil {
		return "", "", false, err
	}
	const (
		procInfoCallPIDInfo    = 2
		procPIDPathInfo        = 11
		procPIDPathInfoMaxSize = 4096
	)
	var buf [procPIDPathInfoMaxSize]byte
	n, _, errno := syscall.Syscall6(syscall.SYS_PROC_INFO, procInfoCallPIDInfo, uintptr(pid), procPIDPathInfo, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if errno == syscall.ESRCH {
		return "", "", false, nil
	}
	if errno != 0 || n > uintptr(len(buf)) {
		return "", "", false, errors.New("cannot inspect Host process")
	}
	end := bytes.IndexByte(buf[:], 0)
	if end <= 0 || !filepath.IsAbs(string(buf[:end])) {
		return "", "", false, errors.New("Host process has no verifiable executable path")
	}
	return string(buf[:end]), "", true, nil
}
