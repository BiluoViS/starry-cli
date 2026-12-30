package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func localProcessImage(ctx context.Context, pid int) (string, string, bool, error) {
	if pid <= 0 {
		return "", "", false, errors.New("invalid Host process ID")
	}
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
