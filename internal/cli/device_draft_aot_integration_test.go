package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

// Explicitly opt into the release-built standalone Host, compiled with isolated
// loopback-only official API bases. Never uses any existing workspace or grant.
func TestDeviceCLIImportsDraftIntoStandaloneHost(t *testing.T) {
	skipUnlessUnix(t)
	host, runtime := os.Getenv("STARRY_ISOLATED_DRAFT_HOST"), os.Getenv("STARRY_ISOLATED_DRAFT_RUNTIME")
	if host == "" && runtime == "" && os.Getenv("STARRY_ISOLATED_DRAFT_AOT") == "" {
		t.Skip("run with an explicitly compiled isolated standalone Host and runtime")
	}
	if err := deviceTestIsolation(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("STARRY_ISOLATED_DRAFT_AOT") != "no-cloud-fixture-v1" || !filepath.IsAbs(host) || !filepath.IsAbs(runtime) {
		t.Fatal("missing mock AOT marker or explicit Host and runtime")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "workspace")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	start := func(port string) (workspacehost.Config, func()) {
		ticket := filepath.Join(work, "runtime", "pairing-ticket")
		cmd, err := isolatedDeviceCommand(ctx, root, host, "--workspace", work, "--runtime", runtime, "--bind", "127.0.0.1", "--port", port, "--local-service", "1", "--pairing-file", ticket, "--injection-port", "0", "--injection-discovery", filepath.Join(work, "runtime", "test-injection.json"))
		if err != nil {
			t.Fatal(err)
		}
		stderr := &bytes.Buffer{}
		cmd.Stderr = stderr
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		ready := make(chan []byte, 1)
		go func() {
			r := bufio.NewReader(out)
			line, _ := r.ReadBytes('\n')
			ready <- line
			_, _ = io.Copy(io.Discard, r)
			done <- cmd.Wait()
		}()
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			stopped = true
			_ = cmd.Process.Signal(os.Interrupt)
			select {
			case <-done:
			case <-time.After(8 * time.Second):
				_ = cmd.Process.Kill()
				<-done
				t.Error("standalone Host did not stop normally")
			}
		}
		t.Cleanup(stop)
		var raw []byte
		select {
		case raw = <-ready:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		var id struct {
			Origin     string
			Workspace  string `json:"workspace_id"`
			Instance   string `json:"instance_id"`
			Components map[string]any
		}
		if json.Unmarshal(raw, &id) != nil {
			stop()
			t.Fatalf("standalone Host did not report startup identity: %s", stderr.String())
		}
		components, _ := json.Marshal(id.Components)
		return workspacehost.Config{Origin: id.Origin, WorkspaceID: id.Workspace, InstanceID: id.Instance, ComponentsDigest: fmt.Sprintf("%x", sha256.Sum256(components))}, stop
	}
	cfg, stop := start("0")
	client, err := workspacehost.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := os.ReadFile(filepath.Join(work, "runtime", "pairing-ticket"))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := client.Pair(ctx, string(ticket))
	if err != nil {
		t.Fatal(err)
	}
	grantFile := filepath.Join(root, "fixture.grant")
	if err = os.WriteFile(grantFile, []byte(grant), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARRY_DEVICE_OFFICIAL_CONTEXT", "")
	t.Setenv("STARRY_DEVICE_GRANT", "")
	source := filepath.Join(root, "fixture.json")
	card := []byte(`{"spec":"chara_card_v2","spec_version":"2.0","data":{"name":"离线灯塔值守员","description":"夜间灯塔","personality":"quiet","scenario":"coast","first_mes":"Hello","mes_example":"","creator_notes":"","system_prompt":"","post_history_instructions":"","alternate_greetings":[],"tags":[],"creator":"Example file author","character_version":"1","extensions":{},"character_book":{"name":"岛上日志","extensions":{},"entries":[{"keys":["灯塔"],"content":"星海天气晴朗。","enabled":true,"insertion_order":100,"extensions":{}}]}}}`)
	if err = os.WriteFile(source, card, 0600); err != nil {
		t.Fatal(err)
	}
	cap, err := client.DraftImportTarget(ctx, grant)
	if err != nil {
		t.Fatal(err)
	}
	pinned := []string{"--origin", cfg.Origin, "--workspace", cfg.WorkspaceID, "--instance", cfg.InstanceID, "--components", cfg.ComponentsDigest, "--grant-file", grantFile}
	confirmed := []string{"--library-key", cap.LibraryKey, "--generation", strconv.FormatInt(cap.Generation, 10), "--target-revision", strconv.FormatInt(cap.Revision, 10),
		"--sha256", fmt.Sprintf("%x", sha256.Sum256(card)), "--size", strconv.Itoa(len(card)), "--type", "character", "--format", "json",
		"--operation-id", "isolated-terminal-card", "--include-embedded-worldbooks"}
	args := append(append(append([]string{"import-draft"}, pinned...), confirmed...), "--input", source, "--confirm-device-import")
	invoke := func() (int, string, string) {
		var out, logs bytes.Buffer
		code := runDevice(ctx, args, &out, &logs)
		return code, out.String(), logs.String()
	}
	code, raw, logs := invoke()
	if code != 0 {
		t.Fatalf("import failed: %s", logs)
	}
	var receipt struct {
		ID       string `json:"id"`
		Type     string `json:"resource_type"`
		Uploaded *bool  `json:"uploaded_to_official"`
	}
	if json.Unmarshal([]byte(raw), &receipt) != nil || receipt.ID == "" || receipt.Type != "character" || receipt.Uploaded == nil || *receipt.Uploaded {
		t.Fatalf("unexpected import receipt: %s", raw)
	}
	hc := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request := func(method, route string, body io.Reader) *http.Response {
		t.Helper()
		req, e := http.NewRequestWithContext(ctx, method, cfg.Origin+"/api/workspace/v1/"+route, body)
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Authorization", "Bearer "+grant)
		req.Header.Set("X-Starry-Workspace-Components", cfg.ComponentsDigest)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		result, e := hc.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		return result
	}
	fetch := func(route string, dst any) {
		t.Helper()
		result := request(http.MethodGet, route, nil)
		defer result.Body.Close()
		if result.StatusCode != 200 || json.NewDecoder(io.LimitReader(result.Body, 2<<20)).Decode(dst) != nil {
			t.Fatalf("invalid response for %s: %d", route, result.StatusCode)
		}
	}
	check := func() {
		t.Helper()
		var r struct {
			Resources []struct {
				ID    string          `json:"id"`
				Type  string          `json:"resource_type"`
				Title string          `json:"title"`
				Scope string          `json:"scope"`
				Data  json.RawMessage `json:"data"`
			} `json:"resources"`
		}
		fetch("library/export-snapshot", &r)
		var roles, books, entries, links int
		var bookID string
		for _, v := range r.Resources {
			if v.Type == "character" && v.ID == receipt.ID && v.Title == "离线灯塔值守员" && v.Scope == "device_only" {
				roles++
			}
			if v.Type == "worldbook" && v.Title == "岛上日志" && v.Scope == "device_only" {
				books++
				bookID = v.ID
			}
		}
		for _, v := range r.Resources {
			var member struct {
				Book      string `json:"worldbook_id"`
				Role      string `json:"character_id"`
				Content   string `json:"content"`
				Reference string `json:"reference_type"`
			}
			if v.Scope != "device_only" || json.Unmarshal(v.Data, &member) != nil || member.Book != bookID {
				continue
			}
			if v.Type == "worldbook_entry" && member.Content == "星海天气晴朗。" {
				entries++
			}
			if v.Type == "character_worldbook_binding" && member.Role == receipt.ID && member.Reference == "embedded" {
				links++
			}
		}
		if roles != 1 || books != 1 || entries != 1 || links != 1 {
			t.Fatalf("incomplete or duplicated local graph: roles=%d books=%d entries=%d links=%d", roles, books, entries, links)
		}
		var d struct {
			Items []any `json:"items"`
		}
		fetch("library/editions", &d)
		if d.Items == nil || len(d.Items) != 0 {
			t.Fatal("file import must not create a held edition")
		}
	}
	check()
	// Read the existing operation after its import changed the library revision.
	var checked, checkLog bytes.Buffer
	status := append(append([]string{"import-status"}, pinned...), confirmed...)
	if runDevice(ctx, status, &checked, &checkLog) != 0 {
		t.Fatalf("original import status: %s", &checkLog)
	}
	var original workspacehost.DraftReadback
	if json.Unmarshal(checked.Bytes(), &original) != nil || original.Result == nil || original.Result.ID != receipt.ID {
		t.Fatal("status did not read the single original operation")
	}
	resp := request(http.MethodPost, "library/import", bytes.NewBufferString("{}"))
	_ = resp.Body.Close()
	if resp.StatusCode != 404 && resp.StatusCode != 410 {
		t.Fatalf("legacy import route must be retired, status %d", resp.StatusCode)
	}
	check()
	stop()
	parsed, err := url.Parse(cfg.Origin)
	if err != nil {
		t.Fatal(err)
	}
	restarted, _ := start(parsed.Port())
	if cfg != restarted {
		t.Fatalf("host identity changed across restart: %v vs %v", cfg, restarted)
	}
	code, replay, logs := invoke()
	if code == 0 || replay != "" {
		t.Fatalf("old Host generation was unexpectedly replayed: %s", logs)
	}
	checked.Reset()
	checkLog.Reset()
	if runDevice(ctx, status, &checked, &checkLog) != 0 {
		t.Fatalf("original receipt after restart: %s", &checkLog)
	}
	var recovered workspacehost.DraftReadback
	if json.Unmarshal(checked.Bytes(), &recovered) != nil || recovered.Result == nil || recovered.Result.ID != receipt.ID {
		t.Fatal("restart did not preserve the original read-only receipt")
	}
	check()
}
