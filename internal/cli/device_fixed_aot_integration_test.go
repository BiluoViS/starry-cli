package cli

import (
	"archive/zip"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Actual CLI processes and the current AOT Host exercise isolated content
// operations. A prepared distribution can replace the inert companion fixtures.
func TestFixedContentCLIBackupRestoreAgainstAOT(t *testing.T) {
	skipUnlessUnix(t)
	distribution := os.Getenv("STARRY_WORKSPACE_TEST_DISTRIBUTION")
	host, cli := os.Getenv("STARRY_WORKSPACE_HOST_TEST_EXECUTABLE"), os.Getenv("STARRY_DEVICE_CLI_TEST_EXECUTABLE")
	var packageSource, packageDigest string
	if distribution != "" {
		packageSource = distribution
		raw, err := os.ReadFile(filepath.Join(distribution, "workspace-programs.json"))
		if err != nil {
			t.Fatal(err)
		}
		packageDigest = bytesDigest(raw)
		inventory, err := verifyProgramPackage(distribution, packageDigest)
		if err != nil {
			t.Fatal(err)
		}
		if cli == "" {
			cli = filepath.Join(distribution, "components", inventory.Release, "bin", programName("starry-cli"))
		}
		t.Logf("validated complete distribution: %s; %d files", packageDigest, len(inventory.Files))
	} else if filepath.IsAbs(host) && filepath.IsAbs(cli) {
		packageSource, packageDigest = testNativePackage(t, host)
	} else {
		t.Skip("requires current real CLI and AOT Host")
	}
	temporary, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(temporary, 0700); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) map[string]any {
		t.Helper()
		commandContext, commandCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer commandCancel()
		cmd := exec.CommandContext(commandContext, cli, append([]string{"device"}, args...)...)
		cmd.Env = []string{"HOME=" + temporary, "PATH=/usr/bin:/bin"}
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("real CLI %s failed: %v %s", args[0], err, raw)
		}
		var result map[string]any
		if json.Unmarshal(raw, &result) != nil {
			t.Fatalf("invalid CLI output: %s", raw)
		}
		if strings.Contains(string(raw), `"grant"`) || strings.Contains(string(raw), `"credential"`) {
			t.Fatal("CLI exposed credentials")
		}
		return result
	}
	programs := filepath.Join(temporary, "programs")
	run("host-install", "--package", packageSource, "--programs-sha256", packageDigest, "--program-directory", programs)
	roots := []string{filepath.Join(temporary, "source"), filepath.Join(temporary, "restored")}
	credentials := []string{filepath.Join(temporary, "source-client.json"), filepath.Join(temporary, "target-client.json")}
	live := map[string]*map[string]any{}
	requireString := func(receipt map[string]any, key string) string {
		t.Helper()
		value, ok := receipt[key].(string)
		if !ok || value == "" {
			t.Fatalf("expected nonempty %s in receipt: %v", key, receipt)
		}
		return value
	}
	requireRows := func(receipt map[string]any, key string) []any {
		t.Helper()
		value, ok := receipt[key].([]any)
		if !ok {
			t.Fatalf("expected %s array in receipt: %v", key, receipt)
		}
		return value
	}
	requireResult := func(receipt map[string]any) map[string]any {
		t.Helper()
		value, ok := receipt["result"].(map[string]any)
		if !ok {
			t.Fatalf("missing operation result: %v", receipt)
		}
		return value
	}
	start := func(root, editionTicket string) func() {
		t.Helper()
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		args := []string{"host-start", "--workspace", root, "--program-directory", programs}
		if editionTicket != "" {
			args = append(args, "--edition-pairing-file", editionTicket)
		}
		var started map[string]any
		t.Cleanup(func() { killDiscoveredTestHost(temporary, root) })
		started = run(args...)
		live[root] = &started
		credential := credentials[0]
		if root == roots[1] {
			credential = credentials[1]
		}
		stopped := false
		// Registered first, so it runs last: a stop the CLI could not complete
		// must not leave the Host running.
		t.Cleanup(func() {
			if !stopped {
				killHost(context.Background(), temporary, started)
			}
		})
		stop := func() {
			if stopped {
				return
			}
			if _, err := os.Stat(credential); os.IsNotExist(err) {
				run("local-pair", "--workspace-root", root, "--credential-file", credential,
					"--ticket-file", filepath.Join(root, "runtime", "admin-pairing-ticket"))
			}
			run("host-stop", "--workspace", root, "--credential-file", credential)
			stopped = true
		}
		t.Cleanup(stop)
		if _, err := os.Stat(credential); os.IsNotExist(err) {
			run("local-pair", "--workspace-root", root, "--credential-file", credential,
				"--ticket-file", filepath.Join(root, "runtime", "admin-pairing-ticket"))
		}
		return stop
	}
	stopSource := start(roots[0], "")
	stopTarget := start(roots[1], "")
	local := func(index int, action string, options ...string) map[string]any {
		t.Helper()
		args := []string{action, "--workspace-root", roots[index], "--credential-file", credentials[index]}
		return run(append(args, options...)...)
	}
	source := filepath.Join(temporary, "card.json")
	if err := os.WriteFile(source, []byte(`{"spec":"chara_card_v2","spec_version":"2.0","data":{"name":"Offline A","description":"Exact A","personality":"quiet","scenario":"lighthouse","first_mes":"Hello","mes_example":"","creator_notes":"","system_prompt":"","post_history_instructions":"","alternate_greetings":[],"tags":[],"creator":"Fixture","character_version":"1","extensions":{},"character_book":{"name":"Exact lore","extensions":{},"entries":[{"keys":["lore"],"content":"Original lore A.","enabled":true,"insertion_order":7,"extensions":{}}]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	imported := local(0, "import-draft", "--type", "character", "--format", "json", "--input", source, "--operation-id", "import-A")
	role, ok := imported["id"].(string)
	if !ok {
		t.Fatal("missing imported draft")
	}
	graph := local(0, "source-graph", "--id", role)
	revision, ok := graph["revision"].(string)
	if !ok {
		t.Fatal("missing graph revision")
	}
	a := local(0, "freeze", "--id", role, "--expected-revision", revision, "--operation-id", "freeze-A")
	edition, ok := a["edition_id"].(string)
	if !ok || a["origin"] != "local" {
		t.Fatal("missing local edition")
	}
	if upgrade := os.Getenv("STARRY_WORKSPACE_TEST_UPGRADE"); upgrade != "" {
		raw, err := os.ReadFile(filepath.Join(upgrade, "workspace-programs.json"))
		if err != nil {
			t.Fatal(err)
		}
		pin := bytesDigest(raw)
		if distribution == "" || pin == packageDigest {
			t.Fatal("upgrade requires two distinct full distributions")
		}
		priorHost, err := os.ReadFile(filepath.Join(distribution, programName("starry-workspace-host")))
		if err != nil {
			t.Fatal(err)
		}
		nextHost, err := os.ReadFile(filepath.Join(upgrade, programName("starry-workspace-host")))
		if err != nil || bytesDigest(priorHost) == bytesDigest(nextHost) {
			t.Fatal("upgrade requires a different compatible Host image", err)
		}
		before := run("host-discover", "--workspace", roots[0])
		after := run("host-upgrade", "--workspace", roots[0],
			"--program-directory", programs, "--credential-file", credentials[0],
			"--package", upgrade, "--programs-sha256", pin)
		*live[roots[0]] = after
		if after["workspace_id"] != before["workspace_id"] || after["instance_id"] != before["instance_id"] ||
			after["generation"] == before["generation"] || after["service_pid"] == before["service_pid"] {
			t.Fatal("upgrade did not replace the owner while preserving library identity")
		}
		local(0, "local-renew")
		t.Logf("compatible Host upgrade %s → %s retained identity and authorization", bytesDigest(priorHost), bytesDigest(nextHost))
	}
	if replay := local(0, "freeze", "--id", role, "--expected-revision", revision, "--operation-id", "freeze-A"); replay["edition_id"] != edition {
		t.Fatal("freeze response loss duplicated edition")
	}
	archive := filepath.Join(temporary, "A.zip")
	local(0, "backup-export", "--edition", edition, "--output", archive)
	// Offline verification executes without contacting either Host.
	stopSource()
	run("backup-verify", "--edition", edition, "--input", archive)
	restored := local(1, "backup-restore", "--edition", edition, "--input", archive, "--operation-id", "restore-A")
	restoredID, ok := restored["edition_id"].(string)
	if !ok || restoredID == edition || restored["origin"] != "local" {
		t.Fatal("restore fabricated the original installation")
	}
	copy := local(1, "copy-to-draft", "--edition", restoredID, "--operation-id", "copy-A")
	other := local(1, "copy-to-draft", "--edition", restoredID, "--operation-id", "copy-A-again")
	if copy["id"] == nil || copy["id"] == other["id"] {
		t.Fatal("explicit copies share draft identity")
	}
	copyID := requireString(copy, "id")
	copiedGraph := local(1, "source-graph", "--id", copyID)
	b := local(1, "freeze", "--id", copyID, "--expected-revision", requireString(copiedGraph, "revision"), "--operation-id", "freeze-B")
	if b["edition_id"] == restoredID || b["origin"] != "local" {
		t.Fatal("copied B did not acquire an independent content identity")
	}
	local(1, "reference-register", "--edition", restoredID, "--client-key", "dsh-fixture", "--reference-key", "offline-session")
	stopTarget()
	consumer := os.Getenv("STARRY_WORKSPACE_TEST_DSH")
	var editionTicket string
	if consumer != "" {
		editionTicket = filepath.Join(temporary, "edition-reader.json")
	}
	stopTarget = start(roots[1], editionTicket)
	defer stopTarget()
	local(1, "local-renew")
	if consumer != "" {
		run("pair", "--invite-file", editionTicket, "--grant-file", filepath.Join(temporary, "first-use.grant"))
		liveTicket := filepath.Join(temporary, "live-reader-invite.json")
		local(1, "local-reader-invite", "--output", liveTicket)
		nodeContext, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		check := exec.CommandContext(nodeContext, "node", "--test", "--test-name-pattern",
			"durable restored edition from a cold AOT Host", "test/installed-role-core.test.mjs")
		check.Dir = consumer
		check.Env = append(os.Environ(), "STARRY_DSH_AOT_TICKET_FILE="+liveTicket, "STARRY_DSH_AOT_EDITION="+restoredID)
		if raw, err := check.CombinedOutput(); err != nil {
			t.Fatalf("cold AOT role Worker check failed: %v\n%s", err, raw)
		} else {
			t.Logf("cold AOT role Worker:\n%s", raw)
		}
	}
	preview := local(1, "removal-preview", "--edition", restoredID)
	if preview["external_references"] != "unconfirmed" || len(requireRows(preview, "references")) != 3 {
		t.Fatal("cold restart lost copied drafts or external reference protection", preview)
	}
	replay := local(1, "backup-restore", "--edition", edition, "--input", archive, "--operation-id", "restore-A")
	if replay["edition_id"] != restoredID {
		t.Fatal("cold restart did not recover restore receipt")
	}
	operation := local(1, "operation", "--operation-id", "restore-A")
	if operation["state"] != "committed" {
		t.Fatal("restore operation status was lost")
	}
	if cancelled := local(1, "operation-cancel", "--operation-id", "restore-A"); cancelled["state"] != "committed" ||
		requireResult(cancelled)["edition_id"] != restoredID {
		t.Fatal("cancelling a committed restore changed its receipt")
	}
	if cancelled := local(1, "operation-cancel", "--operation-id", "copy-A"); cancelled["state"] != "committed" ||
		requireResult(cancelled)["id"] != copyID {
		t.Fatal("cancelling a committed copy changed its draft")
	}
	if missing := local(1, "operation-cancel", "--operation-id", "never-started"); missing["state"] != "not_found" {
		t.Fatal("cancellation fabricated an operation")
	}
	secondArchive := filepath.Join(temporary, "restored.zip")
	local(1, "backup-export", "--edition", restoredID, "--output", secondArchive)
	run("backup-verify", "--edition", restoredID, "--input", secondArchive)
	checkRestoredArchiveContent(t, secondArchive)
	local(1, "backup-repair", "--edition", restoredID, "--input", secondArchive, "--operation-id", "repair-restored")
	if repaired := local(1, "operation", "--operation-id", "repair-restored"); repaired["state"] != "committed" ||
		requireResult(repaired)["edition_id"] != restoredID {
		t.Fatal("repair did not persist the original edition receipt", repaired)
	}
	if cancelled := local(1, "operation-cancel", "--operation-id", "repair-restored"); cancelled["state"] != "committed" {
		t.Fatal("cancellation changed a committed repair")
	}
	local(1, "backup-repair", "--edition", restoredID, "--input", secondArchive, "--operation-id", "repair-restored")
	second := local(1, "backup-restore", "--edition", restoredID, "--input", secondArchive, "--operation-id", "restore-again")
	if second["edition_id"] == restoredID {
		t.Fatal("second restore did not retain its source identity separately")
	}
	local(1, "reference-release", "--edition", restoredID, "--client-key", "dsh-fixture", "--reference-key", "offline-session")
	preview = local(1, "removal-preview", "--edition", restoredID)
	if len(requireRows(preview, "references")) != 2 || preview["busy"] != false {
		t.Fatal("reference release changed independent draft protection", preview)
	}
	removed := local(1, "edition-remove", "--edition", restoredID, "--expected-revision", requireString(preview, "revision"),
		"--operation-id", "remove-reviewed", "--force-unbind", "--acknowledge-external-unknown")
	if removed["removed"] != true || len(requireRows(removed, "affected_references")) != 2 {
		t.Fatal("removal did not report reviewed draft impact", removed)
	}
	repeated := local(1, "edition-remove", "--edition", restoredID, "--expected-revision", requireString(preview, "revision"),
		"--operation-id", "remove-reviewed", "--force-unbind", "--acknowledge-external-unknown")
	if repeated["edition_id"] != removed["edition_id"] || repeated["removed"] != true {
		t.Fatal("removal response loss changed its result")
	}
	if graph := local(1, "source-graph", "--id", copyID); graph["revision"] != copiedGraph["revision"] {
		t.Fatal("removal changed an independent copied draft")
	}
	run("backup-verify", "--edition", restoredID, "--input", secondArchive)
}

func checkRestoredArchiveContent(t *testing.T, name string) {
	t.Helper()
	archive, err := zip.OpenReader(name)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	want := map[string]bool{"Exact A": false, "Original lore A.": false}
	for _, item := range archive.File {
		if !strings.HasPrefix(item.Name, "blobs/") || item.UncompressedSize64 > 1<<20 {
			continue
		}
		blob, err := item.Open()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(blob)
		blob.Close()
		if err != nil {
			t.Fatal(err)
		}
		for text, found := range want {
			want[text] = found || strings.Contains(string(raw), text)
		}
	}
	for text, found := range want {
		if !found {
			t.Fatalf("restored archive lost fixture content %q", text)
		}
	}
}
