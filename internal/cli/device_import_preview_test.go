package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevicePreviewOfflineIsMetadataOnly(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "local.starry")
	if err := os.WriteFile(input, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, logs bytes.Buffer
	count := 0
	dest := ""
	probe := func(ctx context.Context, action, kind, path, output string) error {
		count++
		dest = output
		if action != "probe-ingress" || kind != "auto" || path != input {
			t.Fatal("incorrect call")
		}
		return os.WriteFile(output, []byte(`{"file_ingress":1,"resource_type":"collection","format":"starry","size":3,"sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","offline":true,"uploaded_to_official":false,"body":"never-echo"}`), 0600)
	}
	if code := previewDeviceImport(context.Background(), []string{"--input", input}, &out, &logs, probe); code != 0 {
		t.Fatal(logs.String())
	}
	if count != 1 || strings.Contains(out.String(), "never-echo") || strings.Contains(out.String(), input) {
		t.Fatal("preview exposed source content or path")
	}
	var r filePreviewReceipt
	if json.Unmarshal(out.Bytes(), &r) != nil || !r.Offline || r.Type != "collection" {
		t.Fatal("incomplete receipt")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("metadata scratch not retired")
	}
	if code := previewDeviceImport(context.Background(), []string{"--input", input, "--grant-file", input}, &out, &logs, probe); code == 0 || count != 1 {
		t.Fatal("offline command accepts unrelated authorization")
	}
}

func TestDevicePreviewRouteRejectsHostOptionsBeforeProbe(t *testing.T) {
	var out, logs bytes.Buffer
	code := runDevice(context.Background(), []string{"preview-import", "--origin", "http://127.0.0.1:1"}, &out, &logs)
	if code == 0 || out.Len() != 0 || !strings.Contains(logs.String(), "preview-import requires") {
		t.Fatalf("offline preview route did not reject Host arguments: code=%d output=%q logs=%q", code, out.String(), logs.String())
	}
}
