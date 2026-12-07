package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/windows"
)

func hashProgramFile(file *os.File) (string, error) {
	hash := sha256.New()
	_, err := io.Copy(hash, io.LimitReader(file, 2<<30))
	return hex.EncodeToString(hash.Sum(nil)), err
}

func localProcessImage(ctx context.Context, pid int) (string, string, bool, error) {
	if pid <= 0 || uint64(pid) > uint64(^uint32(0)) {
		return "", "", false, errors.New("invalid Host process ID")
	}
	if err := ctx.Err(); err != nil {
		return "", "", false, err
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, errors.New("cannot verify live Host process")
	}
	defer windows.CloseHandle(handle)
	state, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		return "", "", false, errors.New("cannot verify Host process state")
	}
	if state == windows.WAIT_OBJECT_0 {
		return "", "", false, nil
	}
	if state != uint32(windows.WAIT_TIMEOUT) {
		return "", "", false, errors.New("unexpected Host process state")
	}
	var token windows.Token
	if err := windows.OpenProcessToken(handle, windows.TOKEN_QUERY, &token); err != nil {
		return "", "", false, errors.New("cannot verify Host process owner")
	}
	defer token.Close()
	owner, err := token.GetTokenUser()
	current, currentErr := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || currentErr != nil || !owner.User.Sid.Equals(current.User.Sid) {
		return "", "", false, errors.New("Host is not owned by the current system user")
	}
	var start, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &start, &exit, &kernel, &user); err != nil {
		return "", "", false, errors.New("cannot verify Host process start")
	}
	var buffer [32768]uint16
	n := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &n); err != nil {
		return "", "", false, errors.New("cannot verify live Host executable")
	}
	image, err := filepath.EvalSymlinks(windows.UTF16ToString(buffer[:n]))
	if err != nil || !filepath.IsAbs(image) || !safeHostTree(image) {
		return "", "", false, errors.New("Host executable is missing or redirected")
	}
	marker := uint64(start.HighDateTime)<<32 | uint64(start.LowDateTime)
	return image, strconv.FormatUint(marker, 10), true, nil
}

func configureDetachedProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	}
}
