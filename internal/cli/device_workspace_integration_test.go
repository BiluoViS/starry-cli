package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"runtime"
	"testing"
)

// Run by the Dart Workspace Host integration test against its disposable Host
// using a read/write grant and only synthetic account-delegation state.
func TestDeviceCLIInstallAgainstDartWorkspace(t *testing.T) {
	if os.Getenv("STARRY_DEVICE_WORKSPACE_TEST") != "isolated-fixture-v1" {
		t.Skip("started by the isolated Dart Workspace fixture")
	}
	args := []string{"install"}
	for _, name := range []struct{ flag, env string }{
		{"origin", "ORIGIN"}, {"workspace", "WORKSPACE"}, {"instance", "INSTANCE"}, {"components", "COMPONENTS"},
		{"edition", "EDITION"}, {"type", "TYPE"}, {"request-key", "REQUEST_KEY"}, {"operation-id", "OPERATION_ID"}, {"account", "ACCOUNT"},
	} {
		value := os.Getenv("STARRY_DEVICE_TEST_" + name.env)
		if value == "" {
			t.Fatalf("missing fixture option %s", name.flag)
		}
		args = append(args, "--"+name.flag, value)
	}
	var out, logs bytes.Buffer
	if code := runDevice(context.Background(), args, &out, &logs); code != 0 {
		t.Fatalf("device install failed: exit %d, %s", code, logs.String())
	}
	var result struct {
		Edition string `json:"edition_id"`
		Status  string `json:"status"`
	}
	if json.Unmarshal(out.Bytes(), &result) != nil || result.Edition != os.Getenv("STARRY_DEVICE_TEST_EDITION") || result.Status != "ready" {
		t.Fatal("CLI did not confirm the exact ready edition")
	}
	if path := os.Getenv("STARRY_DEVICE_TEST_BACKUP"); path != "" {
		if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
			t.Fatal("this backup export fixture requires Unix")
		}
		t.Setenv("STARRY_DEVICE_GRANT", os.Getenv("STARRY_DEVICE_TEST_READER"))
		out.Reset()
		logs.Reset()
		backup := append([]string{"backup-export"}, args[1:11]...)
		backup = append(backup, "--output", path)
		if code := runDevice(context.Background(), backup, &out, &logs); code != 0 {
			t.Fatalf("backup export failed: exit %d, %s", code, logs.String())
		}
		if archive, err := os.Stat(path); err != nil || archive.Mode().Perm() != 0600 {
			t.Fatal("backup archive is not private")
		}
	}
}

func TestDeviceCLIRepairsDartBackupUsingAdminHost(t *testing.T) {
	if os.Getenv("STARRY_DEVICE_WORKSPACE_TEST") != "isolated-fixture-v1" {
		t.Skip("started by the isolated Dart Workspace fixture")
	}
	t.Setenv("STARRY_DEVICE_OFFICIAL_CONTEXT", "")
	args := []string{"backup-repair", "--operation-id", "offline-repair"}
	for _, field := range []struct{ flag, env string }{
		{"origin", "ORIGIN"}, {"workspace", "WORKSPACE"}, {"instance", "INSTANCE"}, {"components", "COMPONENTS"}, {"edition", "EDITION"}, {"input", "BACKUP"},
	} {
		args = append(args, "--"+field.flag, os.Getenv("STARRY_DEVICE_TEST_"+field.env))
	}
	var out, logs bytes.Buffer
	if code := runDevice(context.Background(), args, &out, &logs); code != 0 {
		t.Fatalf("administrative Host backup repair failed: exit %d, %s", code, logs.String())
	}
	var result struct {
		Edition string `json:"edition_id"`
		Status  string `json:"status"`
	}
	if json.Unmarshal(out.Bytes(), &result) != nil || result.Edition != os.Getenv("STARRY_DEVICE_TEST_EDITION") || result.Status != "ready" {
		t.Fatal("CLI did not report the exact ready edition")
	}
}

func TestDeviceCLIVerifiesDartBackupOffline(t *testing.T) {
	if os.Getenv("STARRY_DEVICE_WORKSPACE_TEST") != "isolated-fixture-v1" {
		t.Skip("started by the isolated Dart Workspace fixture")
	}
	t.Setenv("STARRY_DEVICE_GRANT", "")
	t.Setenv("STARRY_DEVICE_OFFICIAL_CONTEXT", "")
	var out, logs bytes.Buffer
	if code := runDevice(context.Background(), []string{"backup-verify", "--input", os.Getenv("STARRY_DEVICE_TEST_BACKUP"),
		"--edition", os.Getenv("STARRY_DEVICE_TEST_EDITION")}, &out, &logs); code != 0 {
		t.Fatalf("offline backup verification failed: exit %d, %s", code, logs.String())
	}
	var summary struct {
		Edition string `json:"edition_id"`
		Status  string `json:"status"`
	}
	if json.Unmarshal(out.Bytes(), &summary) != nil || summary.Edition != os.Getenv("STARRY_DEVICE_TEST_EDITION") || summary.Status != "verified" {
		t.Fatal("CLI did not verify the same edition")
	}
}
