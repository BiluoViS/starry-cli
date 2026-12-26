//go:build !windows

package cli

import "os"

func credentialFilePrivate(_ *os.File, info os.FileInfo) bool {
	return info.Mode().Perm()&0077 == 0
}

func createCredentialTemp(dir string) (*os.File, error) {
	return os.CreateTemp(dir, ".starry-credentials-*")
}
