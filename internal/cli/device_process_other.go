//go:build !darwin && !linux && !windows

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

func hashProgramFile(file *os.File) (string, error) {
	hash := sha256.New()
	_, err := io.Copy(hash, io.LimitReader(file, 2<<30))
	return hex.EncodeToString(hash.Sum(nil)), err
}

func localProcessImage(context.Context, int) (string, string, bool, error) {
	return "", "", false, errors.New("native process verification is unavailable on this platform")
}

func configureDetachedProcess(*exec.Cmd) {}

func configureForegroundProcess(*exec.Cmd) {}

func cancelForegroundProcess(cmd *exec.Cmd, _ *workspacehost.V1HostClient, waitDelay time.Duration) error {
	if cmd == nil || cmd.Process == nil {
		return os.ErrProcessDone
	}
	return cancelForegroundWithFallback(false, waitDelay, foregroundCancelOps{
		interrupt: func() error { return cmd.Process.Signal(os.Interrupt) },
		kill:      cmd.Process.Kill,
	})
}
