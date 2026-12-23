//go:build !windows

package workspacehost

import (
	"errors"
	"os"
	"path/filepath"
)

func createPrivateDeviceSnapshot(prefix string) (*os.File, error) {
	dir, err := filepath.Abs(os.TempDir())
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, prefix+"*")
	if err != nil {
		return nil, err
	}
	st, statErr := f.Stat()
	cur, pathErr := os.Lstat(f.Name())
	if statErr != nil || pathErr != nil || filepath.Dir(f.Name()) != dir ||
		!os.SameFile(st, cur) || os.Remove(f.Name()) != nil {
		f.Close()
		return nil, errors.New("cannot unlink private device snapshot")
	}
	return f, nil
}
