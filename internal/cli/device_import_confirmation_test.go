package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDeviceCLIImportConfirmationAndNoSilentRenewal(t *testing.T) {
	var requests atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer s.Close()
	for _, args := range [][]string{
		{"import-draft", "--origin", s.URL, "--workspace", "w", "--instance", "i", "--components", strings.Repeat("a", 64)},
		{"import-draft", "--confirm-device-import", "--workspace-root", "test-root", "--credential-file", "test-credential"},
		{"import-status", "--origin", s.URL, "--workspace", "w", "--instance", "i", "--components", strings.Repeat("a", 64), "--input", "should-not-be-read"},
		{"import-status", "--workspace-root", "test-root", "--credential-file", "test-credential"},
	} {
		var out, err bytes.Buffer
		if code := runDevice(context.Background(), args, &out, &err); code == 0 || out.Len() != 0 || err.Len() == 0 {
			t.Fatalf("invalid confirmation produced success: %s %s", &out, &err)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("invalid selection contacted the device")
	}
}
