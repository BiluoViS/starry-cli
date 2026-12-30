package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Actual CLI processes and the current AOT Host exercise isolated content
// operations. A prepared distribution can replace the inert companion fixtures.
func TestFixedContentCLIBackupRestoreAgainstAOT(t *testing.T) {
	skipUnlessUnix(t)
	packageSource, packageDigest, cli, v1 := realCLITestDistribution(t)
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
		cmd, setupErr := isolatedDeviceCommand(commandContext, temporary, cli, append([]string{"device"}, args...)...)
		if setupErr != nil {
			t.Fatal(setupErr)
		}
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
	installed := run("host-install", "--package", packageSource, "--programs-sha256", packageDigest, "--program-directory", programs)
	roots := []string{filepath.Join(temporary, "source"), filepath.Join(temporary, "restored")}
	credentials := []string{filepath.Join(temporary, "source-client.json"), filepath.Join(temporary, "target-client.json")}
	for _, root := range roots {
		reapTestOwner(t, temporary, root)
	}
	live := map[string]*map[string]any{}
	start := func(root, editionTicket string) func() {
		t.Helper()
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		args := []string{"host-start", "--workspace", root, "--program-directory", programs}
		if editionTicket != "" {
			args = append(args, "--edition-pairing-file", editionTicket)
		}
		started := run(args...)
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
			if v1 {
				run("host-stop", "--workspace", root)
				stopped = true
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
		if v1 {
			return stop
		}
		if _, err := os.Stat(credential); os.IsNotExist(err) {
			run("local-pair", "--workspace-root", root, "--credential-file", credential,
				"--ticket-file", filepath.Join(root, "runtime", "admin-pairing-ticket"))
		}
		return stop
	}
	stopSource := start(roots[0], "")
	if v1 {
		result, _ := installed["programs"].(map[string]any)
		directory, _ := result["directory"].(string)
		if directory != filepath.Join(programs, packageDigest) {
			t.Fatal("unexpected installed package path")
		}
		v1BackupRoundTrip(t, temporary, directory, roots, start, stopSource)
		return
	}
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
	// Each local renewal issues a new grant. Hold one isolated writer grant for
	// capability, staging and same-operation recovery instead of silently renewing.
	canonical, err := canonicalWorkspaceRoot(roots[0])
	if err != nil {
		t.Fatal(err)
	}
	current, grant, err := connectLocalCredential(context.Background(), canonical, credentials[0])
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := discoverLocalService(context.Background(), canonical)
	if err != nil {
		t.Fatal(err)
	}
	cap, err := current.DraftImportTarget(context.Background(), grant)
	if err != nil {
		t.Fatal(err)
	}
	sourceBytes, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	draftGrant := filepath.Join(temporary, "import-writer-grant")
	if err = os.WriteFile(draftGrant, []byte(grant), 0600); err != nil {
		t.Fatal(err)
	}
	imported := run("import-draft", "--origin", cfg.Origin, "--workspace", cfg.WorkspaceID,
		"--instance", cfg.InstanceID, "--components", cfg.ComponentsDigest, "--grant-file", draftGrant,
		"--library-key", cap.LibraryKey, "--generation", strconv.FormatInt(cap.Generation, 10),
		"--target-revision", strconv.FormatInt(cap.Revision, 10), "--sha256", bytesDigest(sourceBytes),
		"--size", strconv.Itoa(len(sourceBytes)), "--confirm-device-import", "--include-embedded-worldbooks",
		"--type", "character", "--format", "json",
		"--input", source, "--operation-id", "import-A")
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
		distribution := os.Getenv("STARRY_WORKSPACE_TEST_DISTRIBUTION")
		if distribution == "" || pin == packageDigest {
			t.Fatal("upgrade requires two distinct full distributions")
		}
		priorHost, err := os.ReadFile(filepath.Join(distribution, programName("starry-host-desktop")))
		if err != nil {
			t.Fatal(err)
		}
		nextHost, err := os.ReadFile(filepath.Join(upgrade, programName("starry-host-desktop")))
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
	copiedGraph := local(1, "source-graph", "--id", copy["id"].(string))
	b := local(1, "freeze", "--id", copy["id"].(string), "--expected-revision", copiedGraph["revision"].(string), "--operation-id", "freeze-B")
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
		node, err := exec.LookPath("node")
		if err != nil {
			t.Fatal(err)
		}
		check, err := isolatedDeviceCommand(nodeContext, temporary, node, "--test", "--test-reporter=tap", "--test-name-pattern",
			"durable restored edition from a cold AOT Host", "test/installed-role-core.test.mjs")
		if err != nil {
			t.Fatal(err)
		}
		check.Dir = consumer
		check.Env = append(check.Env, "STARRY_DSH_AOT_TICKET_FILE="+liveTicket, "STARRY_DSH_AOT_EDITION="+restoredID)
		if raw, err := check.CombinedOutput(); err != nil {
			t.Fatalf("cold AOT role Worker check failed: %v\n%s", err, raw)
		} else if !strings.Contains(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n# pass 1\n") {
			t.Fatalf("expected one passing cold AOT role Worker test:\n%s", raw)
		} else {
			t.Logf("cold AOT role Worker:\n%s", raw)
		}
	}
	preview := local(1, "removal-preview", "--edition", restoredID)
	if preview["external_references"] != "unconfirmed" || len(preview["references"].([]any)) != 3 {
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
		cancelled["result"].(map[string]any)["edition_id"] != restoredID {
		t.Fatal("cancelling a committed restore changed its receipt")
	}
	if cancelled := local(1, "operation-cancel", "--operation-id", "copy-A"); cancelled["state"] != "committed" ||
		cancelled["result"].(map[string]any)["id"] != copy["id"] {
		t.Fatal("cancelling a committed copy changed its draft")
	}
	if missing := local(1, "operation-cancel", "--operation-id", "never-started"); missing["state"] != "not_found" {
		t.Fatal("cancellation fabricated an operation")
	}
	secondArchive := filepath.Join(temporary, "restored.zip")
	local(1, "backup-export", "--edition", restoredID, "--output", secondArchive)
	run("backup-verify", "--edition", restoredID, "--input", secondArchive)
	local(1, "backup-repair", "--edition", restoredID, "--input", secondArchive, "--operation-id", "repair-restored")
	if repaired := local(1, "operation", "--operation-id", "repair-restored"); repaired["state"] != "committed" ||
		repaired["result"].(map[string]any)["edition_id"] != restoredID {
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
	if len(preview["references"].([]any)) != 2 || preview["busy"] != false {
		t.Fatal("reference release changed independent draft protection", preview)
	}
	removed := local(1, "edition-remove", "--edition", restoredID, "--expected-revision", preview["revision"].(string),
		"--operation-id", "remove-reviewed", "--force-unbind", "--acknowledge-external-unknown")
	if removed["removed"] != true || len(removed["affected_references"].([]any)) != 2 {
		t.Fatal("removal did not report reviewed draft impact", removed)
	}
	repeated := local(1, "edition-remove", "--edition", restoredID, "--expected-revision", preview["revision"].(string),
		"--operation-id", "remove-reviewed", "--force-unbind", "--acknowledge-external-unknown")
	if repeated["edition_id"] != removed["edition_id"] || repeated["removed"] != true {
		t.Fatal("removal response loss changed its result")
	}
	if graph := local(1, "source-graph", "--id", copy["id"].(string)); graph["revision"] != copiedGraph["revision"] {
		t.Fatal("removal changed an independent copied draft")
	}
	run("backup-verify", "--edition", restoredID, "--input", secondArchive)
}
