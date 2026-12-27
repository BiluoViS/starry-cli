package cli

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

func TestPublishedMediaSlotsUseLogicalPathAndDeliveryRoleTogether(t *testing.T) {
	hash := strings.Repeat("a", 64)
	for slot, delivery := range map[string]string{
		"avatar": "preview", "cover": "cover", "illustration": "file", "background": "file",
	} {
		file := map[string]any{"logical_path": slot + "/" + hash, "reference_role": delivery, "sha256": hash}
		actual, err := publishedMediaSlot(file)
		if err != nil || actual != slot {
			t.Fatal(slot, actual, err)
		}
		file["reference_role"] = "archive"
		if _, err := publishedMediaSlot(file); err == nil {
			t.Fatal("mismatched delivery role accepted")
		}
		file["reference_role"], file["logical_path"] = delivery, slot+"/"+strings.Repeat("b", 64)
		if _, err := publishedMediaSlot(file); err == nil {
			t.Fatal("mismatched logical content address accepted")
		}
	}
	if slot, err := publishedMediaSlot(map[string]any{
		"logical_path": "cover_asset_id", "reference_role": "cover", "sha256": hash,
	}); err != nil || slot != "cover" {
		t.Fatal("existing pre-preset cover contract", slot, err)
	}
}

func TestFullUnicodeFieldCollectionRequiresValidOffsetsAndTermination(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			offset, value, more, cursor := 0, "龙", true, "next"
			if r.URL.Query().Get("cursor") == "next" {
				offset, value, more, cursor = 1, "🌟", false, ""
				if invalid {
					offset = 2
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"success": true, "data": map[string]any{
				"readingVersion": "pinned", "fields": []any{map[string]any{"path": "content", "encoding": "text", "length": 2}},
				"items": []any{map[string]any{"path": "content", "encoding": "text", "length": 2, "offset": offset, "text": value}},
				"page":  map[string]any{"hasMore": more, "nextCursor": cursor, "endReason": map[bool]string{true: "limit", false: "complete"}[more]}}})
		}))
		client, _ := transport.NewClient(transport.Config{BackendURL: server.URL})
		_, fields, err := readContent(context.Background(), client, "token", "/api/v1/content", nil)
		if invalid && err == nil || !invalid && (err != nil || fields["content"] != "龙🌟") {
			t.Fatal(fields, err)
		}
		server.Close()
	}
}

func TestExportReadersRejectInvalidPagesAndVersionChanges(t *testing.T) {
	const complete = `{"hasMore":false,"nextCursor":"","endReason":"complete"}`
	const first = `{"hasMore":true,"nextCursor":"one","endReason":"limit"}`
	const second = `{"hasMore":true,"nextCursor":"two","endReason":"limit"}`
	for _, tt := range []struct {
		name, secondVersion string
		pages               []string
		want                string
	}{
		{"explicit completion", "7", []string{first, complete}, ""},
		{"wrong continuation reason", "7", []string{`{"hasMore":true,"nextCursor":"one","endReason":"complete"}`}, "invalid_page"},
		{"omitted terminal hasMore", "7", []string{`{"nextCursor":"","endReason":"complete"}`}, "invalid_page"},
		{"nonadjacent loop", "7", []string{first, second, first}, "continuation"},
		{"version drift", "8", []string{first, complete}, "changed"},
	} {
		for _, content := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/content=%v", tt.name, content), func(t *testing.T) {
				var calls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					i := int(calls.Add(1)) - 1
					if i >= len(tt.pages) || r.URL.Query().Get("cursor") != []string{"", "one", "two"}[i] {
						t.Error("unexpected request", i, r.URL)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					version := "7"
					if i > 0 {
						version = tt.secondVersion
					}
					fmt.Fprintf(w, `{"success":true,"data":{"readingVersion":%q,"fields":[],"items":[],"page":%s}}`, version, tt.pages[i])
				}))
				defer server.Close()
				client, _ := transport.NewClient(transport.Config{BackendURL: server.URL})
				var err error
				if content {
					_, _, err = readContent(t.Context(), client, "token", "/api/v1/content", nil)
				} else {
					_, err = readCollection(t.Context(), client, "token", "/api/v1/items", nil, "7")
				}
				if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
					t.Fatalf("expected %q, got %v", tt.want, err)
				}
				if int(calls.Load()) != len(tt.pages) {
					t.Fatalf("expected %d calls, got %d", len(tt.pages), calls.Load())
				}
			})
		}
	}
}

func TestExportContentComparesExactEntityVersion(t *testing.T) {
	const id = "12345678-1234-4234-8234-123456789abc"
	const firstVersion int64 = 9007199254740992
	for _, secondVersion := range []int64{firstVersion, firstVersion + 1} {
		t.Run(fmt.Sprint(secondVersion), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch calls.Add(1) {
				case 1:
					if r.URL.Query().Get("cursor") != "" {
						t.Error("unexpected first cursor")
					}
					fmt.Fprintf(w, `{"success":true,"data":{"id":%q,"version":%d,"readingVersion":"7","fields":[],"items":[],"page":{"hasMore":true,"nextCursor":"one","endReason":"limit"}}}`, id, firstVersion)
				case 2:
					if r.URL.Query().Get("cursor") != "one" {
						t.Error("unexpected continuation")
					}
					fmt.Fprintf(w, `{"success":true,"data":{"id":%q,"version":%d,"readingVersion":"7","fields":[],"items":[],"page":{"hasMore":false,"nextCursor":"","endReason":"complete"}}}`, id, secondVersion)
				default:
					t.Error("unexpected extra page")
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			client, err := transport.NewClient(transport.Config{BackendURL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = readContent(t.Context(), client, "token", "/api/v1/content", nil)
			if secondVersion == firstVersion {
				if err != nil {
					t.Fatalf("same exact int64 version rejected: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "content changed") {
				t.Fatalf("distinct int64 entity versions accepted: %v", err)
			}
			if calls.Load() != 2 {
				t.Fatalf("unexpected page count %d", calls.Load())
			}
		})
	}
}
func TestPublishedExportCannotReplaceExplicitRevision(t *testing.T) {
	const requested = "12345678-1234-4234-8234-123456789abc"
	const unexpected = "12345678-1234-4234-8234-123456789abd"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/api/v1/reading/assets/character/1000/dragon/content" || r.URL.Query().Get("revision") != requested {
			t.Error("wrong request", r.URL)
		}
		fmt.Fprintf(w, `{"success":true,"data":{"revision":{"revision_id":%q},"fields":[],"items":[],"page":{"hasMore":false,"nextCursor":"","endReason":"complete"}}}`, unexpected)
	}))
	defer server.Close()
	client, _ := transport.NewClient(transport.Config{BackendURL: server.URL})
	output := filepath.Join(t.TempDir(), "draft.json")
	_, err := exportFile(t.Context(), client, "token", "character", fileInput{
		Source: "published", Owner: "1000", Slug: "dragon", Revision: requested, Output: output,
	})
	if err == nil || err.Error() != "export requires fixed revision" || calls.Load() != 1 {
		t.Fatalf("unexpected revision was not rejected: %v, %d requests", err, calls.Load())
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatal("failed export produced output", err)
	}
}

func TestWorkspaceExportRejectsChangedOriginalMediaBeforeFormat(t *testing.T) {
	const id = "12345678-1234-4234-8234-123456789abc"
	const asset = "12345678-1234-4234-8234-123456789abd"
	const base = "/api/v1/reading/catalog/worldbooks/" + id
	const page = `{"hasMore":false,"nextCursor":"","endReason":"complete"}`
	declared := strings.Repeat("a", 64)
	data := []byte("different synthetic original media")
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	var contentCalls, entryCalls, deliveryCalls, byteCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("workspace export attempted a write")
		}
		switch r.URL.Path {
		case base:
			contentCalls.Add(1)
			media := fmt.Sprintf(`[{"role":"cover","hash":%q}]`, declared)
			fmt.Fprintf(w, `{"success":true,"data":{"id":%q,"version":1,"readingVersion":"7","fields":[{"path":"exportIssues","encoding":"json","length":2},{"path":"media","encoding":"json","length":%d}],"items":[{"path":"exportIssues","encoding":"json","length":2,"offset":0,"text":"[]"},{"path":"media","encoding":"json","length":%d,"offset":0,"text":%q}],"page":%s}}`, id, len(media), len(media), media, page)
		case base + "/entries":
			entryCalls.Add(1)
			fmt.Fprintf(w, `{"success":true,"data":{"readingVersion":"7","items":[],"page":%s}}`, page)
		case base + "/media/cover":
			deliveryCalls.Add(1)
			fmt.Fprintf(w, `{"success":true,"data":{"role":"cover","hash":%q,"assetId":%q,"href":%q}}`, digest, asset, "http://"+r.Host+"/bytes")
		case "/bytes":
			byteCalls.Add(1)
			w.Write(data)
		default:
			t.Error("unexpected request", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client, err := transport.NewClient(transport.Config{BackendURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	output := filepath.Join(dir, "draft.json")
	_, err = exportFile(t.Context(), client, "token", "worldbook", fileInput{
		Source: "workspace", ID: id, Output: output,
	})
	if err == nil || err.Error() != "original media changed during export" {
		t.Fatalf("declared original changed without correct rejection: %v", err)
	}
	if contentCalls.Load() != 1 || entryCalls.Load() != 1 || deliveryCalls.Load() != 1 || byteCalls.Load() != 1 {
		t.Fatalf("unexpected requests content=%d entries=%d delivery=%d bytes=%d", contentCalls.Load(), entryCalls.Load(), deliveryCalls.Load(), byteCalls.Load())
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("failed export left output or staging: %v, %v", entries, readErr)
	}
}
func TestImportResumeQueriesOriginalCommittedIntentAndNeverRetriesUnknown(t *testing.T) {
	ctx := context.Background()
	writes, reads := 0, 0
	confirmed := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			writes++
			w.WriteHeader(503)
			w.Write([]byte(`{"success":false,"error":{"code":"upstream_unavailable"}}`))
			return
		}
		reads++
		if r.URL.Query().Get("action") != "character.create" || r.URL.Query().Get("requestKey") != "original" {
			t.Error("changed recovery selector")
		}
		if !confirmed {
			w.WriteHeader(404)
			w.Write([]byte(`{"success":false,"error":{"code":"not_found"}}`))
		} else {
			w.Write([]byte(`{"success":true,"data":{"operationId":"same-operation","result":{"id":"same-id"}}}`))
		}
	}))
	defer server.Close()
	client, _ := transport.NewClient(transport.Config{BackendURL: server.URL})
	path := filepath.Join(t.TempDir(), "progress.json")
	p := importProgress{Version: 1, Binding: "same-connection", Type: "character", Key: "file-intent",
		Media: map[string]string{}, Graph: fileGraph{Character: map[string]any{"id": "12345678-1234-4234-8234-123456789abc"}}}
	p.Steps, _ = normalizeGraph(&fileGraph{Character: map[string]any{"id": "source", "name": "card"}}, "character", "seed")
	p.Steps[0].Input.RequestKey = "original"
	if err := saveProgress(path, p); err != nil {
		t.Fatal(err)
	}
	in := fileInput{File: "immutable-source.json", Progress: path, RequestKey: "file-intent"}
	if _, err := importFile(ctx, client, "token", "same-connection", "character", in); err == nil {
		t.Fatal("lost unknown outcome")
	}
	if _, err := importFile(ctx, client, "token", "same-connection", "character", in); err == nil {
		t.Fatal("missing treated as failed write")
	}
	if writes != 1 || reads != 1 {
		t.Fatal("unknown intent automatically retried", writes, reads)
	}
	confirmed = true
	if out, err := importFile(ctx, client, "token", "same-connection", "character", in); err != nil || out["data"] == nil {
		t.Fatal(out, err)
	}
	if writes != 1 || reads != 2 {
		t.Fatal(writes, reads)
	}
	if _, err := importFile(ctx, client, "token", "other-connection", "character", in); err == nil {
		t.Fatal("cross-connection progress reused")
	}
}

func TestImportMediaResumeOnlyQueriesAfterRegistrationStarted(t *testing.T) {
	const assetID = "12345678-1234-4234-8234-123456789abc"
	const digest = "source-digest"
	const key = "file-intent"
	png := []byte("\x89PNG\r\n\x1a\nfixture")
	hash := fmt.Sprintf("%x", sha256.Sum256(png))
	registrationKey := stableID(key + digest + hash)
	var attempts, uploads, completions, writes, queries atomic.Int32
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		uploads.Add(1)
		fmt.Fprintf(w, `{"success":true,"data":{"sha256":%q,"byte_size":%d,"receipt":"receipt"}}`, hash, len(png))
	}))
	defer edge.Close()
	dir := t.TempDir()
	in := fileInput{File: "source.json", Progress: filepath.Join(dir, "progress.json"), RequestKey: key}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		respondError := func(status int, code string) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"success":false,"error":{"code":%q}}`, code)
		}
		const assetsPath = "/api/v1/authoring/cas/assets"
		switch {
		case r.URL.Path == assetsPath && r.Method == "GET":
			if r.URL.Query().Get("requestKey") != registrationKey || r.URL.Query().Get("sha256") != hash {
				t.Error("changed media recovery selector")
			}
			if queries.Add(1) == 1 {
				respondError(404, "not_found")
			} else {
				fmt.Fprintf(w, `{"success":true,"data":{"asset_id":%q,"sha256":%q}}`, assetID, hash)
			}
		case r.URL.Path == assetsPath && r.Method == "POST":
			writes.Add(1)
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["client_mutation_id"] != registrationKey || body["sha256"] != hash {
				t.Error("changed media registration intent")
			}
			var progress importProgress
			contents, err := os.ReadFile(in.Progress)
			if err != nil || json.Unmarshal(contents, &progress) != nil || progress.Media[hash] != "outcome_unknown" {
				t.Error("registration request was not preceded by a durable marker")
			}
			respondError(503, "upstream_unavailable")
		case strings.HasSuffix(r.URL.Path, "/prepare"):
			if attempts.Add(1) == 1 {
				respondError(503, "upstream_unavailable")
				return
			}
			fmt.Fprintf(w, `{"success":true,"data":{"upload_url":%q,"method":"PUT","ticket":"ticket"}}`, edge.URL+"/uploads/ticket")
		case strings.HasSuffix(r.URL.Path, "/complete"):
			if completions.Add(1) == 1 {
				respondError(503, "upstream_unavailable")
				return
			}
			fmt.Fprintf(w, `{"success":true,"data":{"sha256":%q,"byte_size":%d}}`, hash, len(png))
		default:
			respondError(404, "cas.blob_not_found")
		}
	}))
	defer server.Close()
	client, err := transport.NewClient(transport.Config{BackendURL: server.URL, CASDirectUploadOrigin: edge.URL})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "avatar.png")
	if err := os.WriteFile(file, png, 0600); err != nil {
		t.Fatal(err)
	}
	p := importProgress{Version: 1, Binding: "connection", Type: "character", Key: key, Digest: digest,
		Media: map[string]string{}, Graph: fileGraph{Media: []map[string]any{{"file": file, "sha256": hash}}}}
	if err := saveProgress(in.Progress, p); err != nil {
		t.Fatal(err)
	}
	resume := func() error {
		_, err := importFile(context.Background(), client, "token", p.Binding, p.Type, in)
		return err
	}
	for range 2 {
		if err := resume(); err == nil {
			t.Fatal("expected a pre-registration failure")
		}
		if writes.Load() != 0 || queries.Load() != 0 {
			t.Fatal("pre-registration failure started registration or recovery")
		}
	}
	if err := resume(); err == nil || !strings.Contains(err.Error(), "outcome_unknown") {
		t.Fatal("expected uncertain registration:", err)
	}
	if err := resume(); err == nil || !strings.Contains(err.Error(), "registration not confirmed") {
		t.Fatal("expected query-only recovery:", err)
	}
	if err := resume(); err != nil {
		t.Fatal(err)
	}
	if attempts.Load() != 3 || uploads.Load() != 2 || completions.Load() != 2 || writes.Load() != 1 || queries.Load() != 2 {
		t.Fatal("unexpected calls:", attempts.Load(), uploads.Load(), completions.Load(), writes.Load(), queries.Load())
	}
}

func TestHostArchivePreflightRejectsTraversalDuplicateAndSymlink(t *testing.T) {
	for _, attack := range []string{"../escape", "/absolute", "duplicate", "symlink", "back\\slash", "a/../b"} {
		path := filepath.Join(t.TempDir(), "card.starrry")
		path = strings.TrimSuffix(path, ".starrry") + ".starry"
		f, _ := os.Create(path)
		z := zip.NewWriter(f)
		name := attack
		header := &zip.FileHeader{Name: name}
		if attack == "symlink" {
			header.SetMode(os.ModeSymlink | 0777)
		}
		w, _ := z.CreateHeader(header)
		w.Write([]byte("payload"))
		if attack == "duplicate" {
			w, _ = z.Create(attack)
			w.Write([]byte("another"))
		}
		z.Close()
		f.Close()
		if _, err := validateSource(path, "character"); err == nil {
			t.Fatal("accepted", attack)
		}
	}
}

func TestImportedGraphRemapsIdentifiersAndPreservesEntryIDsAndAllPositions(t *testing.T) {
	positions := []string{"before_char", "after_char", "before_author_note", "after_author_note", "at_depth", "before_example", "after_example", "outlet"}
	entries := []any{}
	for i, position := range positions {
		entries = append(entries, map[string]any{"id": float64(i + 5), "uid": position, "position": position, "outlet_name": "出口", "content": "龙🌟", "keys": []any{"key"}})
	}
	graph := fileGraph{Character: map[string]any{"id": "external-card", "name": "card"},
		Worldbooks: []map[string]any{{"id": "external-book", "name": "book", "entries": entries}},
		Bindings:   []map[string]any{{"worldbook_id": "external-book", "reference_type": "embedded"}}}
	steps, err := normalizeGraph(&graph, "character", "seed")
	if err != nil || len(steps) != 11 {
		t.Fatal(len(steps), err)
	}
	for i, step := range steps[2:10] {
		if step.Input.ParentID == "external-book" || step.Input.Fields["position"] != positions[i] ||
			asObject(asObject(step.Input.Fields["extensions"])["starry_file_source"])["numeric_id"] != float64(i+5) ||
			step.Input.Fields["outlet_name"] != "出口" {
			t.Fatal(step)
		}
	}
	if steps[10].Input.Fields["worldbook_id"] != graph.Worldbooks[0]["id"] {
		t.Fatal("binding not remapped")
	}
}

func TestCollectionImportRemapsSharedSkillAndDisabledBindings(t *testing.T) {
	g := fileGraph{
		Collection: map[string]any{"id": "set", "name": "Set"},
		Characters: []map[string]any{{"id": "a", "name": "A"}, {"id": "b", "name": "B"}},
		Skills:     []map[string]any{{"id": "s", "display_name": "Role", "files": []any{}}},
		SkillBindings: []map[string]any{
			{"character_id": "a", "skill_id": "s", "enabled": false, "activation": "manual", "required": true},
			{"character_id": "b", "skill_id": "s", "enabled": true, "activation": "always"},
		},
		CollectionItems: []map[string]any{
			{"target_type": "character", "target_id": "a", "sort_order": 1, "group": "Roles", "note": "First"},
			{"target_type": "character", "target_id": "b", "sort_order": 2},
		},
		AcquisitionOrigins: map[string]map[string]any{"s": {
			"owner_user_id": "owner", "resource_type": "skill", "resource_id": "12345678-1234-4234-8234-123456789abc",
		}},
	}
	steps, err := normalizeGraph(&g, "collection", "seed")
	if err != nil {
		t.Fatal(err)
	}
	creates, bindings, items := 0, 0, 0
	for _, step := range steps {
		switch step.Name {
		case "catalog_create_skill":
			creates++
			if step.Input.AcquisitionOrigin["resource_type"] != "skill" {
				t.Fatal("lost origin")
			}
		case "catalog_create_skill_binding":
			bindings++
			if step.Input.Fields["skill_id"] != g.Skills[0]["id"] {
				t.Fatal("shared target not remapped")
			}
			if step.Input.ParentID == g.Characters[0]["id"] && (step.Input.Fields["enabled"] != false || step.Input.Fields["activation"] != "manual" || step.Input.Fields["required"] != true) {
				t.Fatal("disabled binding changed", step)
			}
		case "catalog_apply_collection_items":
			items++
			if step.Input.ParentID != g.Collection["id"] || len(step.Input.Changes) != 1 {
				t.Fatal("member parent lost", step)
			}
		}
	}
	if creates != 1 || bindings != 2 || items != 2 {
		t.Fatal(creates, bindings, items)
	}
}

func TestStandaloneImportRejectsUnrelatedRootsBeforeWrites(t *testing.T) {
	for _, kind := range []string{"character", "worldbook", "skill"} {
		g := fileGraph{
			Character:  map[string]any{"id": "c", "name": "C"},
			Worldbooks: []map[string]any{{"id": "w", "name": "W"}},
			Skills:     []map[string]any{{"id": "s", "display_name": "S"}},
			Collection: map[string]any{"id": "set", "name": "Set"},
		}
		if _, err := normalizeGraph(&g, kind, "intent"); err == nil {
			t.Fatal("unrelated graph accepted", kind)
		}
	}
	if _, err := normalizeGraph(&fileGraph{}, "character", "intent"); err == nil {
		t.Fatal("missing character accepted")
	}
}

func TestCollectionMediaUsesDistinctIntentPerCharacter(t *testing.T) {
	hash := strings.Repeat("a", 64)
	g := fileGraph{
		Collection: map[string]any{"id": "set", "name": "Set"},
		Characters: []map[string]any{{"id": "a", "name": "A"}, {"id": "b", "name": "B"}},
		CollectionItems: []map[string]any{
			{"target_type": "character", "target_id": "a"},
			{"target_type": "character", "target_id": "b"},
		},
		Media: []map[string]any{{"sha256": hash}},
		Relations: []map[string]any{
			{"character_id": "a", "target_type": "asset", "target_id": hash, "role": "avatar"},
			{"character_id": "b", "target_type": "asset", "target_id": hash, "role": "avatar"},
		},
	}
	steps, err := normalizeGraph(&g, "collection", "intent")
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, step := range steps {
		if keys[step.Input.RequestKey] {
			t.Fatal("two graph writes share an intent", step.Name)
		}
		keys[step.Input.RequestKey] = true
	}
}
