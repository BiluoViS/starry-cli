//go:build !linux && !darwin && !windows

package cli

import (
	"errors"
	"os"
)

func protectPrivateFile(string) error                       { return errors.New("unsupported platform") }
func replacePrivateFile(string, string) error               { return errors.New("unsupported platform") }
func verifyTrustedProgramHandle(*os.File, os.FileInfo) bool { return false }
func safeHostTree(string) bool                              { return false }
func privateHostPath(string) bool                           { return false }
