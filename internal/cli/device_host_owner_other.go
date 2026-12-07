//go:build !linux && !darwin && !windows

package cli

func safeHostTree(string) bool    { return false }
func privateHostPath(string) bool { return false }
