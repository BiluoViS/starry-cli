//go:build !windows

package cli

import (
	"os"
	"testing"
)

func publicCredentialFixture(t *testing.T, path string) string {
	t.Helper()
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertCredentialPrivate(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("credential file not private")
	}
}
