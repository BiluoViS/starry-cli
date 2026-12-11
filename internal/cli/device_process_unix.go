//go:build darwin || linux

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
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func hashProgramFile(file *os.File) (string, error) {
	hash := sha256.New()
	_, err := io.Copy(hash, io.LimitReader(file, 2<<30))
	return hex.EncodeToString(hash.Sum(nil)), err
}

func localProcessImage(ctx context.Context, pid int) (string, string, bool, error) {
	if pid <= 0 {
		return "", "", false, errors.New("invalid Host process ID")
	}
	if runtime.GOOS == "linux" {
		image, err := filepath.EvalSymlinks("/proc/" + strconv.Itoa(pid) + "/exe")
		if os.IsNotExist(err) {
			return "", "", false, nil
		}
		if err != nil {
			return "", "", false, errors.New("cannot verify live Host executable")
		}
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		boot, bootErr := os.ReadFile("/proc/sys/kernel/random/boot_id")
		status, statusErr := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
		if os.IsNotExist(err) || os.IsNotExist(statusErr) {
			return "", "", false, nil
		}
		fields := strings.Fields(string(raw)[strings.LastIndex(string(raw), ")")+1:])
		if err != nil || bootErr != nil || statusErr != nil || len(fields) <= 19 {
			return "", "", false, errors.New("cannot verify live Host start marker")
		}
		if fields[0] == "Z" || fields[0] == "X" {
			return "", "", false, nil
		}
		leader := false
		for _, line := range strings.Split(string(status), "\n") {
			if strings.HasPrefix(line, "Tgid:") {
				leader = strings.TrimSpace(strings.TrimPrefix(line, "Tgid:")) == strconv.Itoa(pid)
			}
		}
		if !leader {
			return "", "", false, errors.New("Host receipt refers to a thread instead of its process")
		}
		return image, strings.TrimSpace(string(boot)) + ":" + fields[19], true, nil
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probe, "/bin/ps", "-p", strconv.Itoa(pid), "-o", "stat=", "-o", "comm=")
	raw, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "", "", false, nil
		}
		return "", "", false, errors.New("cannot inspect Host process")
	}
	return parseUnixProcessImage(string(raw))
}

func parseUnixProcessImage(raw string) (string, string, bool, error) {
	state, image, found := strings.Cut(strings.TrimSpace(raw), " ")
	if !found || state == "" {
		return "", "", false, errors.New("cannot inspect Host process state")
	}
	if state[0] == 'Z' || state[0] == 'X' {
		return "", "", false, nil
	}
	image = strings.TrimSpace(image)
	if !filepath.IsAbs(image) {
		return "", "", false, errors.New("Host process has no verifiable executable path")
	}
	return image, "", true, nil
}

func configureDetachedProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
