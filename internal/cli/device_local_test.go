package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

func TestShutdownRequiresProcessExitAfterDiscoveryWithdrawal(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix process fixture")
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("requires a sleep program as a live process image")
	}
	child := exec.Command(sleep, "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	ctx := context.Background()
	owner := &localServiceRecord{PID: child.Process.Pid, Generation: "previous-host"}
	image, started, alive, err := localProcessImage(ctx, owner.PID)
	if err != nil || !alive {
		t.Fatalf("read fixture process: alive=%v err=%v", alive, err)
	}
	root := t.TempDir()
	shortWait, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	if err := waitForStoppedHost(shortWait, root, owner, image, started); err == nil ||
		!strings.Contains(err.Error(), "shutdown is pending") {
		t.Fatalf("discovery alone marked the Host stopped: %v", err)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	if err := waitForStoppedHost(ctx, root, owner, image, started); err != nil {
		t.Fatalf("wait after process exit: %v", err)
	}
}

// A rejected local pairing must not leave the reserved credential file behind.
// The empty file would block a retry at the same path and hide the Host's reason.
func TestLocalPairReleasesDestinationWhenHostRejectsTicket(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix process image and private files")
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("requires a sleep program as a live process image")
	}
	live := exec.Command(sleep, "60")
	if err = live.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = live.Process.Kill(); _ = live.Wait() }()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	image, _, alive, err := localProcessImage(context.Background(), live.Process.Pid)
	if err != nil || !alive || !plainPath(image) {
		t.Fatalf("live process image is not a canonical path: %q %v", image, err)
	}
	if err = registerProgram(root, image); err != nil {
		t.Fatal(err)
	}
	imageFile, err := os.Open(image)
	if err != nil {
		t.Fatal(err)
	}
	serviceDigest, err := hashProgramFile(imageFile)
	imageFile.Close()
	if err != nil {
		t.Fatal(err)
	}
	components := map[string]any{
		"service": map[string]any{"protocol": "starry-workspace", "version": 1},
		"data":    map[string]any{"workspace": 1, "conversation": 2, "authoring": 4, "resource_envelope": 1},
	}
	encoded, err := json.Marshal(components)
	if err != nil {
		t.Fatal(err)
	}
	const generation = "local-pairing-generation"
	accepted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Starry-Workspace-Components", jsonDigest(components))
		if r.URL.Path == "/api/workspace/v1/identity" {
			fmt.Fprintf(w, `{"protocol":"starry-workspace","version":1,"workspace_id":"w","instance_id":"i","components":%s,"service_pid":%d,"generation":%q}`,
				encoded, live.Process.Pid, generation)
			return
		}
		if r.URL.Path != "/api/workspace/v1/local-clients/pair" || !accepted {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"unauthorized"}`)
			return
		}
		var input map[string]string
		if json.NewDecoder(r.Body).Decode(&input) != nil || input["ticket"] != "private-test-ticket" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		scope := input["scope"]
		if scope == "" {
			scope = "write"
		}
		fmt.Fprintf(w, `{"protocol":"starry-workspace","version":1,"workspace_id":"w","instance_id":"i","components":%s,"client_id":"local-client","credential":"local-credential","grant":"local-grant","scopes":[%q]}`,
			encoded, scope)
	}))
	defer server.Close()
	if err = writePrivateJSON(filepath.Join(root, "runtime", "local-service.json"), localServiceRecord{
		Format: "starry-local-service.v1", Protocol: "starry-workspace", Version: 1,
		Components: components, WorkspaceID: "w", InstanceID: "i", Storage: "host",
		Origin: server.URL, PID: live.Process.Pid, Generation: generation, ServiceDigest: serviceDigest,
	}); err != nil {
		t.Fatal(err)
	}
	ticket := filepath.Join(root, "runtime", "pairing-ticket")
	if err = os.WriteFile(ticket, []byte("private-test-ticket"), 0600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "client.json")
	pair := func(options ...string) (int, string) {
		t.Helper()
		var out, stderr bytes.Buffer
		code := Run(context.Background(), append([]string{"device", "local-pair", "--workspace-root", root,
			"--ticket-file", ticket, "--credential-file", destination}, options...), nil, &out, &stderr)
		return code, out.String() + stderr.String()
	}
	if code, output := pair(); code == 0 {
		t.Fatal("rejected pairing succeeded")
	} else if _, statErr := os.Lstat(destination); !os.IsNotExist(statErr) {
		t.Fatal("rejected pairing left its reserved credential file")
	} else if !strings.Contains(output, `"code":"unauthorized"`) || strings.Contains(output, "private-test-") {
		t.Fatalf("Host reason was replaced or the ticket was disclosed: %s", output)
	}
	accepted = true
	if code, output := pair(); code != 0 {
		t.Fatalf("retry with the same destination failed: %s", output)
	}
	held, err := os.ReadFile(destination)
	info, statErr := os.Stat(destination)
	if err != nil || statErr != nil || info.Mode().Perm() != 0600 || !strings.Contains(string(held), `"grant":"local-grant"`) {
		t.Fatal("accepted pairing did not save the private registration")
	}
	ticket = filepath.Join(root, "reader-invitation.json")
	destination = filepath.Join(root, "reader.json")
	var invitation workspacehost.ReaderInvitation
	invitation.Ticket = "private-test-ticket"
	invitation.Connection.Origin = server.URL
	invitation.Connection.WorkspaceID = "w"
	invitation.Connection.InstanceID = "i"
	invitation.Connection.ComponentsDigest = jsonDigest(components)
	invitation.Connection.WorkspaceRoot = filepath.Join(root, "another-library")
	saveInvitation := func() {
		t.Helper()
		payload, err := json.Marshal(invitation)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ticket, payload, 0600); err != nil {
			t.Fatal(err)
		}
	}
	saveInvitation()
	if code, output := pair("--scope", "editionRead"); code == 0 || !strings.Contains(output, `"code":"workspace_mismatch"`) {
		t.Fatalf("invitation for another library accepted: %s", output)
	}
	invitation.Connection.WorkspaceRoot = root
	saveInvitation()
	if code, output := pair("--scope", "editionRead"); code != 0 || !strings.Contains(output, `"scopes":["editionRead"]`) {
		t.Fatalf("reader invitation did not produce a scoped registration: %s", output)
	}
}
