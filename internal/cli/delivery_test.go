package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDurableAccountDeliveryCLI(t *testing.T) {
	const id = "12345678-1234-4234-8234-123456789abc"
	const key = "intent:acquire-1"
	hash := strings.Repeat("a", 64)
	plan := `{"type":"character","owner":"1000","slug":"card","revision":"` + id + `","mode":"durable"}`
	commit := `{"type":"character","owner":"1000","slug":"card","expectedRevision":"` + id + `","mode":"durable","requestKey":"` + key + `","planHash":"` + hash + `"}`
	preview := `{"type":"character","draftId":"` + id + `","slug":"card","publishAs":"owner","requestKey":"publish-key"}`
	add := func(input, fields string) string { return strings.TrimSuffix(input, "}") + "," + fields + "}" }
	publish := add(preview, `"previewId":"`+id+`","snapshot":"`+hash+`"`)
	fact := `{"type":"character","requestKey":"` + key + `"}`
	for _, tc := range []struct {
		name, cmd, in, path string
		fail                bool
	}{
		{"plan", "acquire-plan", plan, "acquisition-plan", false}, {"commit", "acquire", commit, "collaboration/acquire", false},
		{"plan-none", "acquire-plan", add(plan, `"selection":[]`), "", true}, {"plan-null", "acquire-plan", add(plan, `"selection":null`), "", true},
		{"commit-selected", "acquire", add(commit, `"selection":["skill/1000/skill/`+id+`"]`), "", true}, {"commit-updates", "acquire", add(commit, `"skillUpdate":{}`), "", true},
		{"publish-terms", "publish", add(publish, `"deliveryTermsVersion":"local-copy-v1"`), "publish", false}, {"publish-default", "publish", publish, "publish", false},
		{"preview", "preview", preview, "preview", false}, {"preview-with-terms", "preview", add(preview, `"deliveryTermsVersion":"local-copy-v1"`), "", true},
		{"publish-unknown", "publish", add(publish, `"deliveryTermsVersion":"v2"`), "", true}, {"publish-null", "publish", add(publish, `"deliveryTermsVersion":null`), "", true},
		{"fact", "delivery-fact", fact, "fact", false}, {"missing", "delivery-fact", fact, "fact", true}, {"forbidden", "delivery-fact", fact, "fact", true}, {"wrong-key", "delivery-fact", fact, "fact", true},
		{"bad-address", "delivery-fact", strings.Replace(fact, key, "../secret", 1), "", true}, {"bad-kind", "delivery-fact", strings.Replace(fact, "character", "media", 1), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/integration-token" {
					fmt.Fprint(w, `{"success":true,"data":{"token":"delegate","principal":{"ownerUserId":"1000"}}}`)
					return
				}
				calls++
				if r.Header.Get("Authorization") != "Bearer delegate" {
					t.Error("wrong authorization")
				}
				if tc.path == "fact" {
					if r.Method != "GET" || r.URL.RequestURI() != "/api/v1/reading/deliveries/character/"+key {
						t.Error(r.Method, r.URL)
					}
					if tc.name == "missing" || tc.name == "forbidden" {
						status := 404
						if tc.name == "forbidden" {
							status = 403
						}
						w.WriteHeader(status)
						fmt.Fprint(w, `{"success":false,"code":"not_available"}`)
						return
					}
					responseKey := key
					if tc.name == "wrong-key" {
						responseKey = "other"
					}
					fmt.Fprintf(w, `{"success":true,"data":{"request_key":%q,"resource_type":"character","account_resource_id":%q,"source_revision_id":%q,"delivery_manifest_digest":%q,"committed_at":"2026-12-01T00:00:00Z","url":"secret-url","dependencies":["secret-dependency"]}}`, responseKey, id, id, hash)
					return
				}
				if r.Method != "POST" || r.URL.Path != "/api/v1/authoring/assets/character/"+tc.path {
					t.Error(r.Method, r.URL)
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if tc.cmd == "acquire" || tc.cmd == "acquire-plan" {
					if body["mode"] != "durable" || body["expectedRevision"] != id || body["selection"] != nil {
						t.Error(body)
					}
					if tc.cmd == "acquire" && (body["planHash"] != hash || r.Header.Get("Idempotency-Key") != key) {
						t.Error("unbound commit")
					}
				}
				terms, has := body["deliveryTermsVersion"]
				if (tc.name == "publish-terms") != has || has && terms != "local-copy-v1" {
					t.Error("unexpected delivery terms", body)
				}
				fmt.Fprint(w, `{"success":true,"data":{"state":"account_committed"}}`)
			}))
			defer server.Close()
			t.Setenv("STARRY_BACKEND_URL", server.URL)
			t.Setenv("STARRY_API_KEY", "stai_test")
			t.Setenv("STARRY_CLI_CONFIG", "")
			var stdout, stderr bytes.Buffer
			code := Run(context.Background(), []string{"asset", tc.cmd, "--input", "-"}, strings.NewReader(tc.in), &stdout, &stderr)
			wantCalls := 1
			if tc.path == "" {
				wantCalls = 0
			}
			if (code != 0) != tc.fail || calls != wantCalls {
				t.Fatalf("code=%d calls=%d stderr=%s stdout=%s", code, calls, stderr.String(), stdout.String())
			}
			if tc.name == "fact" {
				var out struct {
					Data map[string]any `json:"data"`
				}
				if json.Unmarshal(stdout.Bytes(), &out) != nil || len(out.Data) != 6 || out.Data["request_key"] != key || out.Data["delivery_manifest_digest"] != hash {
					t.Fatal(stdout.String())
				}
			}
		})
	}
}
