package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDarwinProcessImage(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	name, _, live, err := localProcessImage(context.Background(), os.Getpid())
	if err != nil || !live || name != exe {
		t.Fatalf("unverified process path %q expected %q: %v", name, exe, err)
	}
	if _, _, _, err := localProcessImage(context.Background(), os.Getpid()+1<<32); err == nil {
		t.Fatal("truncated pid")
	}
}
