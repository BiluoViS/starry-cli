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
