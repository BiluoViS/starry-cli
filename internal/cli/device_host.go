package cli

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

func plainPath(p string) bool {
	resolved, err := filepath.EvalSymlinks(p)
	return err == nil && resolved == p
}
func smallRegular(p string, max int64) ([]byte, error) {
	if !plainPath(p) {
		return nil, errors.New("redirected or absent file")
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > max {
		return nil, errors.New("invalid file")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, max+1))
	if int64(len(raw)) > max {
		return nil, errors.New("file too large")
	}
	return raw, err
}

func privateNewPath(p string) error {
	parent := filepath.Dir(p)
	if p == "" || !filepath.IsAbs(p) || filepath.Clean(p) != p || !plainPath(parent) || !safeHostTree(parent) {
		return errors.New("provide a new absolute file under a protected, non-symlink directory")
	}
	if runtime.GOOS == "windows" && !privateHostPath(parent) {
		return errors.New("credential destination must inherit private Windows permissions")
	}
	if _, err := os.Lstat(p); !os.IsNotExist(err) {
		return errors.New("credential destination must be a new file")
	}
	return nil
}
