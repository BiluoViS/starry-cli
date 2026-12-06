package editionbackup

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func fixture() (map[string]any, map[string][]byte) {
	a := "12345678-1234-4234-8234-123456789abc"
	b := "22345678-1234-4234-8234-123456789abc"
	skill := []byte(`{"asset_type":"skill","schema_version":"starry_formal_asset_manifest_v1","content":{"files":[{"path":"SKILL.md","content":"eA=="}]}}`)
	root := []byte(`{"asset_type":"character","schema_version":"starry_formal_asset_manifest_v1","content":{"name":"private title"}}`)
	media := []byte("private media")
	blob := map[string][]byte{sum(root): root, sum(skill): skill, sum(media): media}
	node := func(rev, kind string, p []byte) map[string]any {
		return map[string]any{"source_repository_id": a, "source_revision_id": rev, "resource_type": kind, "source_manifest_digest": "sha256:" + sum(p), "terms_version": "local-copy-v1", "terms_digest": terms, "payload_digest": sum(p), "payload_byte_size": len(p), "dependencies": []any{}, "media": []any{map[string]any{"logical_path": "cover/pic", "reference_role": "cover", "sha256": sum(media), "byte_size": len(media)}}}
	}
	r, s := node(a, "character", root), node(b, "skill", skill)
	r["dependencies"] = []any{map[string]string{"source_repository_id": a, "source_revision_id": b}}
	s["skill_files"] = []any{map[string]any{"path": "SKILL.md", "sha256": sum([]byte("x")), "byte_size": 1}}
	return map[string]any{"schema": "starry.delivery-manifest.v1", "root_repository_id": a, "root_revision_id": a, "nodes": []map[string]any{r, s}}, blob
}
func build(m map[string]any, blobs map[string][]byte) ([]byte, string, Summary, error) {
	raw, _ := json.Marshal(m)
	id := sum(raw)
	var buf bytes.Buffer
	s, e := Write(context.Background(), &buf, id, func(_ context.Context, h string) ([]byte, error) {
		if h == "" {
			return raw, nil
		}
		if b, ok := blobs[h]; ok {
			return b, nil
		}
		return nil, errors.New("missing test blob")
	})
	return buf.Bytes(), id, s, e
}
func TestBackupRoundTripAndDamage(t *testing.T) {
	m, blobs := fixture()
	raw, id, wanted, e := build(m, blobs)
	if e != nil || wanted.Blobs != 3 || wanted.Nodes != 2 {
		t.Fatal(wanted, e)
	}
	check := func(b []byte, edition string) error {
		s, e := Verify(context.Background(), bytes.NewReader(b), int64(len(b)), edition)
		if e == nil && s != wanted {
			t.Fatal(s)
		}
		return e
	}
	if e = check(raw, id); e != nil {
		t.Fatal(e)
	}
	if e = check(raw, sum([]byte("untrusted label"))); e == nil {
		t.Fatal("wrong edition accepted")
	}
	changed := bytes.Clone(raw)
	index := bytes.Index(changed, []byte("private media"))
	changed[index] ^= 1
	for _, bad := range [][]byte{changed, append(bytes.Clone(raw), 0), raw[:len(raw)-1], append([]byte("hidden"), raw...)} {
		if check(bad, id) == nil {
			t.Fatal("damaged or extended archive accepted")
		}
	}
	z, e := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if e != nil || len(z.File) != 4 {
		t.Fatal(e)
	}
	for i, f := range z.File {
		if f.Method != zip.Store || (i == 0 && f.Name != "manifest.json") {
			t.Fatal(f.Name)
		}
	}
	for _, name := range []string{"../escape", "blobs/not-a-digest", "manifest.json"} {
		var v bytes.Buffer
		zw := zip.NewWriter(&v)
		for _, f := range z.File {
			if e = zw.Copy(f); e != nil {
				t.Fatal(e)
			}
		}
		w, _ := zw.Create(name)
		fmt.Fprint(w, "unexpected")
		zw.Close()
		if check(v.Bytes(), id) == nil {
			t.Fatal("accepted extra file", name)
		}
	}
}
func TestRejectBrokenClosureAndUnverifiedEmbeddedSkill(t *testing.T) {
	for _, scenario := range []string{"unreachable", "missing", "skill-hash", "terms", "logical-path", "bad-size", "missing-blob", "wrong-bytes", "unsupported"} {
		t.Run(scenario, func(t *testing.T) {
			m, b := fixture()
			nodes := m["nodes"].([]map[string]any)
			switch scenario {
			case "unreachable":
				nodes[0]["dependencies"] = []any{}
			case "missing":
				m["nodes"] = nodes[:1]
			case "skill-hash":
				nodes[1]["skill_files"].([]any)[0].(map[string]any)["sha256"] = sum(nil)
			case "terms":
				nodes[0]["terms_version"] = "other"
			case "logical-path":
				nodes[0]["media"].([]any)[0].(map[string]any)["logical_path"] = "../file"
			case "bad-size":
				nodes[0]["payload_byte_size"] = 128 << 20
			case "missing-blob":
				delete(b, nodes[0]["payload_digest"].(string))
			case "wrong-bytes":
				b[nodes[0]["payload_digest"].(string)] = []byte("bad")
			case "unsupported":
				m["external_url"] = "never fetched"
			}
			if _, _, _, e := build(m, b); e == nil {
				t.Fatal("invalid graph accepted")
			}
		})
	}
}
