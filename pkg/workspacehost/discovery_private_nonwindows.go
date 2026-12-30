//go:build !windows

package workspacehost

import "os"

func privateV1Ticket(_ *os.File, info os.FileInfo) bool {
	return info.Mode().Perm() == 0o600
}
