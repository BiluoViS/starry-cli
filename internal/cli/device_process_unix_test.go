//go:build darwin || linux

package cli

import (
	"context"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestUnixProcessImageRequiresLiveAbsoluteImage(t *testing.T) {
	for _, item := range []struct {
		name, output, image string
		alive, invalid      bool
	}{
		{"live", " Ss  /private/Application Support/starry-workspace-host\n", "/private/Application Support/starry-workspace-host", true, false},
		{"zombie", " Z    <defunct>\n", "", false, false},
		{"dead", " X    starry-workspace-host\n", "", false, false},
		{"unverified", " S    starry-workspace-host\n", "", false, true},
		{"missing", "", "", false, true},
	} {
		t.Run(item.name, func(t *testing.T) {
			image, _, alive, err := parseUnixProcessImage(item.output)
			if image != item.image || alive != item.alive || (err != nil) != item.invalid {
				t.Fatalf("image=%q alive=%v error=%v", image, alive, err)
			}
		})
	}
}

func TestShutdownAcceptsExitedUnreapedProcess(t *testing.T) {
	child := exec.Command("/bin/sh", "-c", "exit 0")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		raw, err := exec.CommandContext(ctx, "/bin/ps", "-p", strconv.Itoa(child.Process.Pid), "-o", "stat=").Output()
		if err == nil && strings.HasPrefix(strings.TrimSpace(string(raw)), "Z") {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("did not observe an unreaped child on %s: %v", runtime.GOOS, err)
		case <-ticker.C:
		}
	}
	owner := &localServiceRecord{PID: child.Process.Pid, Generation: "exited"}
	if err := waitForStoppedHost(ctx, t.TempDir(), owner, "/bin/sh", ""); err != nil {
		t.Fatalf("an exited process blocked restart: %v", err)
	}
}
