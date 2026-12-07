package editionbackup

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func localFixture() (map[string]any, map[string][]byte) {
	body := []byte(`{"resource_type":"skill","schema_version":1,"data":{"id":"local-skill","files":[{"path":"SKILL.md","content":"eA=="}]}}`)
	original := []byte(`{"schema":"original-declaration"}`)
	older := []byte(`{"schema":"older-declaration"}`)
	address := map[string]string{"resource_id": "local-skill", "revision": sum(body)}
	manifest := map[string]any{
		"schema": "starry.local-manifest.v1", "root": address,
		"nodes": []map[string]any{{
			"address": address, "resource_type": "skill", "format": "durable",
			"payload":      map[string]any{"sha256": sum(body), "size": len(body)},
			"dependencies": []any{}, "media": []any{},
			"skill_files": []any{map[string]any{"path": "SKILL.md", "sha256": sum([]byte("x")), "size": 1}},
		}},
		"provenance": map[string]any{
			"kind": "personal_backup", "source_edition_id": sum(original),
			"source_manifest":    map[string]any{"sha256": sum(original), "size": len(original)},
			"retained_manifests": []any{map[string]any{"sha256": sum(older), "size": len(older)}},
			"declarations":       map[string]string{"verification": "unverified"},
		},
	}
	return manifest, map[string][]byte{sum(body): body, sum(original): original, sum(older): older}
}

func TestLocalBackupPreservesProvenanceBytesAndDurableSkill(t *testing.T) {
	m, blobs := localFixture()
	archive, id, expected, err := build(m, blobs)
	if err != nil || expected.Blobs != 3 || expected.Nodes != 1 {
		t.Fatalf("local archive failed: %+v %v", expected, err)
	}
	actual, err := Verify(context.Background(), bytes.NewReader(archive), int64(len(archive)), id)
	if err != nil || actual != expected {
		t.Fatalf("local archive verification failed: %+v %v", actual, err)
	}
	for _, scenario := range []string{"fake-terms", "missing-origin", "duplicate-origin", "skill-hash", "wrong-identity", "wrong-schema", "unknown-root", "mixed-format", "missing-size"} {
		t.Run(scenario, func(t *testing.T) {
			m, blobs := localFixture()
			node := m["nodes"].([]map[string]any)[0]
			provenance := m["provenance"].(map[string]any)
			switch scenario {
			case "fake-terms":
				node["terms_version"] = "local-copy-v1"
			case "missing-origin":
				delete(blobs, provenance["source_edition_id"].(string))
			case "duplicate-origin":
				provenance["retained_manifests"] = []any{provenance["source_manifest"]}
			case "skill-hash":
				node["skill_files"].([]any)[0].(map[string]any)["sha256"] = sum(nil)
			case "wrong-identity", "wrong-schema":
				hash := node["payload"].(map[string]any)["sha256"].(string)
				var document map[string]any
				if err := json.Unmarshal(blobs[hash], &document); err != nil {
					t.Fatal(err)
				}
				if scenario == "wrong-schema" {
					document["schema_version"] = 999
				} else {
					document["data"].(map[string]any)["id"] = "other"
				}
				raw, _ := json.Marshal(document)
				node["payload"] = map[string]any{"sha256": sum(raw), "size": len(raw)}
				delete(blobs, hash)
				blobs[sum(raw)] = raw
			case "unknown-root":
				m["root"] = map[string]string{"resource_id": "missing", "revision": "missing"}
			case "mixed-format":
				node["format"] = "unexpected"
			case "missing-size":
				delete(node["payload"].(map[string]any), "size")
			}
			if _, _, _, err := build(m, blobs); err == nil {
				t.Fatal("invalid local content accepted")
			}
		})
	}
}
