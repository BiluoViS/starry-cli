package workspacehost

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// TestE18Vectors uses the real Go canonicalizer and all publication/lookup IDs.
// Run with a JSON file written by the independent tools/e18/gate.py consumer.
func TestE18Vectors(t *testing.T) {
	p := os.Getenv("STARRY_E18_VECTORS")
	if p == "" {
		t.Skip("dedicated gate: first generate STARRY_E18_VECTORS")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var rows []any
	if err = d.Decode(&rows); err != nil {
		t.Fatal(err)
	}
	canonical, err := CanonicalExecution(rows)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(canonical, b) {
		t.Fatal("Go does not reproduce the independent corpus bytes")
	}
	seen := map[string]int{}
	for _, raw := range rows {
		r := raw.(map[string]any)
		id := r["operation"].(string)
		if _, _, ok := Operation(id).Describe(); !ok {
			t.Fatalf("unknown generated operation %s", id)
		}
		seen[id]++
	}
	if _, _, ok := Operation("e18.synthetic.unknown").Describe(); ok {
		t.Fatal("unknown ID resolved")
	}
	t.Logf("%d vectors, %d compiled operation bindings", len(rows), len(seen))
}
