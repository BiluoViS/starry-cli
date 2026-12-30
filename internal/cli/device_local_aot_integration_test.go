package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// skipUnlessUnix hides the opt-in tests that depend on Unix permission bits,
// process signals and paths.
func skipUnlessUnix(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("depends on Unix permission bits, process signals and paths")
	}
}

// killHost is the last resort when the CLI could not stop a Host. It ends only
// a live process that runs the Host installed under the test's root.
func killHost(ctx context.Context, root string, results ...map[string]any) {
	for _, result := range results {
		pid, ok := result["service_pid"].(float64)
		if !ok || pid <= 0 {
			continue
		}
		image, _, alive, err := localProcessImage(ctx, int(pid))
		if err != nil || !alive || filepath.Base(image) != programName("starry-host-desktop") {
			continue
		}
		if relative, err := filepath.Rel(root, image); err != nil || relative == ".." ||
			strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			continue
		}
		if process, err := os.FindProcess(int(pid)); err == nil {
			_ = process.Kill()
		}
	}
}

// An owner may already have published discovery when a later readiness
// check fails before the CLI has returned a PID. Only consider test images.
func reapTestOwner(t *testing.T, temporary, root string) {
	t.Helper()
	t.Cleanup(func() {
		raw, err := smallRegular(filepath.Join(root, "runtime", "local-service.json"), 64<<10)
		if err != nil {
			return
		}
		var d struct {
			PID        int `json:"pid"`
			ServicePID int `json:"service_pid"`
		}
		if json.Unmarshal(raw, &d) != nil {
			return
		}
		if d.ServicePID == 0 {
			d.ServicePID = d.PID
		}
		killHost(context.Background(), temporary, map[string]any{"service_pid": float64(d.ServicePID)})
	})
}

// The real CLI and AOT Host run without cloud credentials in disposable roots.
// Release verification supplies the complete distribution. With explicit standalone
// binaries the unit fixture supplies the inert companions instead.
func TestManagedLocalServiceAgainstAOT(t *testing.T) {
	skipUnlessUnix(t)
	source, pin, cli, v1 := realCLITestDistribution(t)
	temporary, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(temporary, 0700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(temporary, "workspace")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	programs := []string{filepath.Join(temporary, "programs-a"), filepath.Join(temporary, "programs-b")}
	credential := filepath.Join(temporary, "manager.json")
	run := func(args ...string) (map[string]any, string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		cmd, setupErr := isolatedDeviceCommand(ctx, temporary, cli, append([]string{"device"}, args...)...)
		if setupErr != nil {
			return nil, setupErr.Error(), setupErr
		}
		raw, err := cmd.CombinedOutput()
		var result map[string]any
		if err == nil {
			err = json.Unmarshal(raw, &result)
		}
		return result, string(raw), err
	}
	mustRun := func(args ...string) map[string]any {
		t.Helper()
		result, output, err := run(args...)
		if err != nil {
			t.Fatalf("real CLI failed %v: %v %s", args, err, output)
		}
		if strings.Contains(output, `"credential"`) || strings.Contains(output, `"grant"`) {
			t.Fatal("credential exposed in CLI output")
		}
		return result
	}
	for _, directory := range programs {
		mustRun("host-install", "--package", source, "--programs-sha256", pin, "--program-directory", directory)
	}
	reapTestOwner(t, temporary, root)
	var started []map[string]any
	stopped := false
	t.Cleanup(func() {
		if stopped {
			return
		}
		if _, err := os.Stat(credential); !v1 && os.IsNotExist(err) {
			_, _, _ = run("local-pair", "--workspace-root", root, "--credential-file", credential,
				"--ticket-file", filepath.Join(root, "runtime", "admin-pairing-ticket"))
		}
		stopArgs := []string{"host-stop", "--workspace", root}
		if !v1 {
			stopArgs = append(stopArgs, "--credential-file", credential)
		}
		_, output, err := run(stopArgs...)
		if err != nil {
			t.Errorf("isolated Host cleanup failed: %v %s", err, output)
			if len(started) == 0 {
				if result, _, err := run("host-discover", "--workspace", root); err == nil {
					started = append(started, result)
				}
			}
			killHost(context.Background(), temporary, started...)
		}
	})
	var wait sync.WaitGroup
	results := make(chan map[string]any, 6)
	failures := make(chan string, 6)
	for index := range 6 {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			result, output, err := run("host-start", "--workspace", root, "--program-directory", programs[index%2])
			if err != nil {
				failures <- output
				return
			}
			results <- result
		}(index)
	}
	wait.Wait()
	close(results)
	close(failures)
	for failure := range failures {
		t.Error("concurrent real CLI startup failed", failure)
	}
	var initial map[string]any
	for result := range results {
		started = append(started, result)
		if initial == nil {
			initial = result
		}
		if result["service_pid"] != initial["service_pid"] || result["instance_id"] != initial["instance_id"] {
			t.Fatal("concurrent startup selected two owners")
		}
	}
	if initial == nil {
		t.Fatal("no CLI selected a live owner")
	}
	if v1 {
		discovered := mustRun("host-discover", "--workspace", root)
		reused := mustRun("host-start", "--workspace", root, "--program-directory", programs[1])
		if len(started) != 6 || reused["status"] != "reused" || discovered["service_pid"] != initial["service_pid"] || reused["instance_id"] != initial["instance_id"] || initial["workspace_id"] == nil {
			t.Fatal("concurrent V1 starts did not reuse the same owner")
		}
		restarted := mustRun("host-restart", "--workspace", root, "--program-directory", programs[1])
		started = append(started, restarted)
		if restarted["instance_id"] == initial["instance_id"] || restarted["generation"] == initial["generation"] || restarted["workspace_id"] != initial["workspace_id"] || restarted["service_pid"] == initial["service_pid"] {
			t.Fatal("V1 restart failed to retain workspace or rotate owner")
		}
		if r := mustRun("host-stop", "--workspace", root); r["status"] != "stopped" {
			t.Fatal("V1 stop not acknowledged")
		}
		stopped = true
		if _, _, err := run("host-discover", "--workspace", root); err == nil {
			t.Fatal("stale owner was still discoverable")
		}
		t.Log("six V1 starts, shared owner, selected-package reuse, restart with a new generation, stop and stale discovery rejection verified")
		return
	}
	mustRun("local-pair", "--workspace-root", root, "--credential-file", credential,
		"--ticket-file", filepath.Join(root, "runtime", "admin-pairing-ticket"))
	discovered := mustRun("host-discover", "--workspace", root)
	if discovered["service_pid"] != initial["service_pid"] {
		t.Fatal("terminal exit stopped the shared owner")
	}
	mustRun("local-renew", "--workspace-root", root, "--credential-file", credential)
	writer := filepath.Join(temporary, "writer.json")
	mustRun("local-pair", "--workspace-root", root, "--credential-file", writer,
		"--ticket-file", filepath.Join(root, "runtime", "pairing-ticket"))
	invitation := filepath.Join(temporary, "reader-invite.json")
	if _, output, err := run("local-reader-invite", "--workspace-root", root, "--credential-file", writer, "--output", invitation); err == nil || strings.Contains(output, `"ticket"`) {
		t.Fatal("writer obtained an invitation or received secret output")
	}
	if _, err := os.Stat(invitation); !os.IsNotExist(err) {
		t.Fatal("rejected invitation left a file")
	}
	issue := []string{"local-reader-invite", "--workspace-root", root, "--credential-file", credential, "--output", invitation}
	if result := mustRun(issue...); result["invitation_created"] != true || len(result) != 1 {
		t.Fatal("unexpected invitation result")
	}
	if info, err := os.Stat(invitation); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("invitation not protected")
	}
	contents, err := os.ReadFile(invitation)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := run(issue...); err == nil {
		t.Fatal("overwrote private invitation")
	}
	if after, err := os.ReadFile(invitation); err != nil || string(after) != string(contents) {
		t.Fatal("private invitation was changed")
	}
	readerGrant := filepath.Join(temporary, "reader.grant")
	mustRun("pair", "--invite-file", invitation, "--grant-file", readerGrant)
	if _, _, err := run("pair", "--invite-file", invitation, "--grant-file", filepath.Join(temporary, "second.grant")); err == nil {
		t.Fatal("one-use invitation accepted a replay")
	}
	if current := mustRun("host-discover", "--workspace", root); current["service_pid"] != discovered["service_pid"] ||
		current["generation"] != discovered["generation"] {
		t.Fatal("invitation changed the shared owner")
	}
	alias := filepath.Join(temporary, "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	mustRun("local-renew", "--workspace-root", alias, "--credential-file", credential)
	restarted := mustRun("host-restart", "--workspace", root, "--credential-file", credential, "--program-directory", programs[1])
	if restarted["generation"] == initial["generation"] || restarted["instance_id"] != initial["instance_id"] ||
		restarted["workspace_id"] != initial["workspace_id"] {
		t.Fatal("restart changed library identity or retained a stale generation")
	}
	started = append(started, restarted)
	mustRun("local-renew", "--workspace-root", root, "--credential-file", credential)
	publicPath := filepath.Join(root, "runtime", "local-service.json")
	original, err := os.ReadFile(publicPath)
	if err != nil {
		t.Fatal(err)
	}
	var public map[string]any
	if err := json.Unmarshal(original, &public); err != nil {
		t.Fatal(err)
	}
	public["generation"] = "stale-generation"
	changed, _ := json.Marshal(public)
	if err := os.WriteFile(publicPath, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("host-stop", "--workspace", root, "--credential-file", credential); err == nil {
		t.Fatal("stale process generation accepted for shutdown")
	}
	if err := os.WriteFile(publicPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	mustRun("host-stop", "--workspace", root, "--credential-file", credential)
	stopped = true
}
