//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestMCPShutdownHelper(t *testing.T) {
	if os.Getenv("STARRY_MCP_SHUTDOWN_HELPER") != "1" {
		return
	}
	main()
	os.Exit(0)
}

func TestMCPShutdownDrainsInFlightRequest(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/v1/integration-token/exchange" {
			io.WriteString(w, `{"success":true,"data":{"token":"delegate","principal":{"ownerUserId":"1000","scopes":["identity.read"]}}}`)
			return
		}
		close(entered)
		<-release
		io.WriteString(w, `{"success":true,"data":{"owner":"1000"}}`)
	}))
	defer backend.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, "-test.run=^TestMCPShutdownHelper$")
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "STARRY_MCP_") && !strings.HasPrefix(value, "STARRY_BACKEND_URL=") {
			command.Env = append(command.Env, value)
		}
	}
	command.Env = append(command.Env, "STARRY_MCP_SHUTDOWN_HELPER=1",
		"STARRY_BACKEND_URL="+backend.URL, "STARRY_MCP_EXCHANGE_SECRET="+strings.Repeat("s", 32),
		"STARRY_MCP_LISTEN="+address)
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	defer func() {
		unblock()
		command.Process.Kill()
	}()
	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	waitForListener := func(open bool) {
		t.Helper()
		for {
			connection, dialErr := net.DialTimeout("tcp", address, 50*time.Millisecond)
			if connection != nil {
				connection.Close()
			}
			if (dialErr == nil) == open {
				return
			}
			select {
			case err := <-exited:
				t.Fatalf("process exited before request drain: %v", err)
			case <-deadline.C:
				t.Fatal("listener did not reach expected state")
			case <-ticker.C:
			}
		}
	}
	waitForListener(true)
	data, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "account_get_identity", "arguments": map[string]any{}, "_meta": map[string]any{
			"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
			"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "shutdown-test", "version": "1"},
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, "POST", "http://"+address+"/mcp", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer stai_manual")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("MCP-Protocol-Version", "2026-07-28")
	request.Header.Set("Mcp-Method", "tools/call")
	request.Header.Set("Mcp-Name", "account_get_identity")
	responseDone := make(chan error, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		if err == nil {
			defer response.Body.Close()
			body, readErr := io.ReadAll(response.Body)
			if readErr != nil || response.StatusCode != 200 || !bytes.Contains(body, []byte(`"owner":"1000"`)) {
				err = fmt.Errorf("in-flight response lost: status=%d body=%s err=%v", response.StatusCode, body, readErr)
			}
		}
		responseDone <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("request did not reach backend")
	}
	if err := command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitForListener(false)
	select {
	case err := <-exited:
		t.Fatalf("process exited with backend request still blocked: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	unblock()
	select {
	case err := <-responseDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("in-flight response did not complete")
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("shutdown failed: %v\n%s", err, output.String())
		}
	case <-ctx.Done():
		t.Fatal("process did not exit after request completed")
	}
}
