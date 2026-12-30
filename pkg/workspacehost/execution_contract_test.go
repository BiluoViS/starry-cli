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

func TestS1a0EngineProtocolContracts(t *testing.T) {
	if AgentEngineProtocolVersion != 1 {
		t.Fatalf("unexpected protocol version %d", AgentEngineProtocolVersion)
	}
	if AgentPromptEstimatorID != "starry_hybrid_anchor_v2" || AgentDefaultBoundedImageTokens != 765 {
		t.Fatalf("unexpected estimator %q / tokens %d", AgentPromptEstimatorID, AgentDefaultBoundedImageTokens)
	}
	if !IsSupportedPromptEstimator(AgentPromptEstimatorID) {
		t.Fatal("hybrid estimator rejected")
	}
	if IsSupportedPromptEstimator("starry_ascii4_unicode1_image16384_v1") {
		t.Fatal("legacy image16384 estimator accepted")
	}
	for _, op := range []Operation{OpOperationReconcile, OpRunReconcile} {
		if _, _, ok := op.Describe(); !ok {
			t.Fatalf("missing generated reconcile operation %q", op)
		}
	}
	if !AdmissionStateProcessing.GCProtected() || !AdmissionStateUnknownOutcome.GCProtected() {
		t.Fatal("processing and unknown_outcome must be GC-protected")
	}
	if AdmissionStateSucceeded.GCProtected() || AdmissionStateFailedFinal.GCProtected() || AdmissionStateRetryable.GCProtected() {
		t.Fatal("settled/retryable states should not be marked GC-protected")
	}
	floor := ComputeResumeFloor(101)
	if floor != 100 || RequiresResync(100, floor) || !RequiresResync(99, floor) {
		t.Fatalf("unexpected resume_floor boundary: floor=%d", floor)
	}
	client := TwoPartyHandshake{
		ProtocolVersion: AgentEngineProtocolVersion,
		ContractDigest:  AgentCatalogDigest,
		Capabilities:    []string{"reconcile", "dual_seq_resume"},
	}
	engine := TwoPartyHandshake{
		ProtocolVersion: AgentEngineProtocolVersion,
		ContractDigest:  AgentCatalogDigest,
		Capabilities:    []string{"reconcile", "dual_seq_resume", "five_state_admissions"},
		PromptEstimator: AgentPromptEstimatorID,
	}
	if err := VerifyTwoPartyHandshake(client, engine, AgentCatalogDigest); err != nil {
		t.Fatalf("valid handshake rejected: %v", err)
	}
	badEstimator := engine
	badEstimator.PromptEstimator = "starry_ascii4_unicode1_image16384_v1"
	if err := VerifyTwoPartyHandshake(client, badEstimator, AgentCatalogDigest); err == nil {
		t.Fatal("legacy image16384 handshake accepted")
	}
	badDigest := engine
	badDigest.ContractDigest = "stale"
	if err := VerifyTwoPartyHandshake(client, badDigest, AgentCatalogDigest); err == nil {
		t.Fatal("mismatched contract digest accepted")
	}
}
