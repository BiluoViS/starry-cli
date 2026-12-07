package assets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

func TestSkillUpdateSourceRemainsSeparateFromDurableAcquisition(t *testing.T) {
	id := "12345678-1234-4234-8234-123456789abc"
	update := `{"sourceSkillId":"` + id + `","expectedVersion":4,"bindings":[{"id":"` + id + `","expectedVersion":3}]}`
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if calls == 1 {
			if r.URL.Path != "/api/v1/authoring/assets/skill/update-source" || body["id"] != id {
				t.Fatal("source lookup lost owned ID", body)
			}
		} else {
			t.Error("embedded update reached backend")
		}
		w.Write([]byte(`{"success":true,"data":{"id":"skill","plan_hash":"hash"}}`))
	}))
	defer server.Close()
	client, _ := transport.NewClient(transport.Config{BackendURL: server.URL})
	if _, err := Collaboration(context.Background(), client, "delegate", "assets_get_skill_update_source", json.RawMessage(`{"id":"`+id+`"}`)); err != nil {
		t.Fatal(err)
	}
	plan := `{"type":"skill","owner":"1000","slug":"role","revision":"` + id + `","mode":"durable"}`
	commit := strings.TrimSuffix(strings.Replace(plan, `"revision":`, `"expectedRevision":`, 1), "}") + `,"requestKey":"update-role","planHash":"` + strings.Repeat("a", 64) + `"}`
	for name, input := range map[string]string{"assets_plan_acquisition": plan, "assets_acquire": commit} {
		for _, extra := range []string{`"skillUpdate":` + update, `"skillUpdate":null`, `"selection":[]`, `"selection":null`, `"selection":["skill/1000/role/` + id + `"]`} {
			bad := strings.TrimSuffix(input, "}") + "," + extra + "}"
			if _, err := Collaboration(context.Background(), client, "delegate", name, json.RawMessage(bad)); err == nil {
				t.Fatalf("%s accepted %s", name, extra)
			}
		}
		for _, mode := range []string{"", `"mode":null`, `"mode":""`, `"mode":"editable"`, `"mode":"read_only"`} {
			bad := strings.Replace(input, `,"mode":"durable"`, "", 1)
			if mode != "" {
				bad = strings.TrimSuffix(bad, "}") + "," + mode + "}"
			}
			if _, err := Collaboration(context.Background(), client, "delegate", name, json.RawMessage(bad)); err == nil {
				t.Fatalf("%s accepted retired or missing mode %s", name, mode)
			}
		}
	}
	if calls != 1 {
		t.Fatalf("expected update-source read only, got %d calls", calls)
	}
}
