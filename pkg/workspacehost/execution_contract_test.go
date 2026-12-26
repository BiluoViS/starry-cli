package workspacehost

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestExecutionContract(t *testing.T) {
	raw, err := os.ReadFile("testdata/agent-execution-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&fixture); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{
		"semantic": AgentCatalogDigest, "transitions": AgentTransitionsDigest,
	} {
		got, err := ExecutionDigest(fixture[field])
		if err != nil || got != want {
			t.Fatalf("%s digest %q, want %q (%v)", field, got, want, err)
		}
	}
	for _, item := range fixture["vectors"].([]any) {
		vec := item.(map[string]any)
		wire, err := CanonicalExecution(vec["value"])
		if err != nil || string(wire) != vec["wire"] {
			t.Fatalf("wire mismatch %s (%v)", wire, err)
		}
		got, err := ExecutionDigest(vec["value"])
		if err != nil || got != vec["sha256"] {
			t.Fatalf("vector %q %v", got, err)
		}
	}
	for _, item := range fixture["operations"].([]any) {
		spec := item.(map[string]any)
		name, doc, ok := Operation(spec["id"].(string)).Describe()
		if !ok || spec["name"] != name || spec["description"] != doc {
			t.Fatalf("unbound operation %q", spec["id"])
		}
	}
	var admitted int
	for _, item := range fixture["read_vectors"].([]any) {
		r := item.(map[string]any)
		d := r["decision"].(map[string]any)
		op := d["operations"].(map[string]any)[string(OpFsRead)].(map[string]any)
		name, _, ok := OpFsRead.Describe()
		if !ok || name != "read_file" || name != r["model_name"] ||
			op["advertised"] != (r["name"] == "authorized") || d["catalog_digest"] != AgentCatalogDigest {
			t.Fatalf("wrong read projection %s", r["name"])
		}
		if op["advertised"] == true {
			admitted++
		}
	}
	if admitted != 1 {
		t.Fatalf("expected exactly one admitted projection, got %d", admitted)
	}
	if _, _, ok := Operation("device_work").Describe(); ok {
		t.Fatal("routing wrapper became an operation")
	}
}

func TestExecutionRejectsAmbiguousValues(t *testing.T) {
	for _, v := range []any{float64(1), int64(1 << 53), int64(-1 << 53), json.Number("1.0"), json.Number("01"), "\xff", []any{map[string]any{"x": 1.5}}} {
		if _, err := CanonicalExecution(v); err == nil {
			t.Fatalf("accepted %T", v)
		}
	}
}
