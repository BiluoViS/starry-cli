package workspacehost

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDiscoverV1LocalHostAndHandshake(t *testing.T) {
	tmp := t.TempDir()
	runtimeDir := filepath.Join(tmp, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	const bearer = "synthetic-go-test-bearer-token-001"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+bearer {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"unauthorized","message":"bad bearer"}`))
			return
		}
		switch r.URL.Path {
		case "/api/workspace/v1/handshake":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(V1HandshakeResponse{
				ProtocolVersion:       AgentEngineProtocolVersion,
				ContractDigest:        AgentCatalogDigest,
				AvailableCapabilities: []string{"engine.protocol.v1", "resource_guard.seven_dim"},
				PromptEstimator:       AgentPromptEstimatorID,
			})
		case "/api/workspace/v1/runs/run-unk-1/reconcile":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(V1ReconcileResult{
				ReDispatched:               false,
				LinkedNewOperationRequired: true,
				ConflictUnlocked:           true,
				NewStateRevision:           3,
				AuditID:                    "audit-1",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ticket := V1LocalConnectionTicket{
		SchemaVersion:   1,
		Origin:          srv.URL,
		WsOrigin:        "ws://127.0.0.1:0",
		WorkspaceID:     "ws-go-1",
		AuthorityID:     "auth-1",
		InstanceID:      "inst-1",
		InstanceEpoch:   1,
		NodeID:          "node-1",
		PrincipalID:     "local-owner",
		DeviceID:        "local-desktop",
		BearerToken:     bearer,
		ProtocolVersion: AgentEngineProtocolVersion,
		ContractDigest:  AgentCatalogDigest,
		PromptEstimator: AgentPromptEstimatorID,
		PID:             1234,
		StartedAtMs:     1,
	}
	connBytes, _ := json.Marshal(ticket)
	if err := os.WriteFile(filepath.Join(runtimeDir, "local-connection.json"), connBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	disc := V1LocalServiceDiscovery{
		SchemaVersion:   1,
		Origin:          srv.URL,
		WsOrigin:        "ws://127.0.0.1:0",
		WorkspaceID:     "ws-go-1",
		AuthorityID:     "auth-1",
		InstanceID:      "inst-1",
		InstanceEpoch:   1,
		NodeID:          "node-1",
		ProtocolVersion: AgentEngineProtocolVersion,
		ContractDigest:  AgentCatalogDigest,
		PromptEstimator: AgentPromptEstimatorID,
		PID:             1234,
		StartedAtMs:     1,
	}
	svcBytes, _ := json.Marshal(disc)
	if err := os.WriteFile(filepath.Join(runtimeDir, "local-service.json"), svcBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := DiscoverV1LocalHost(tmp)
	if err != nil {
		t.Fatalf("DiscoverV1LocalHost failed: %v", err)
	}
	client, err := NewV1HostClient(got)
	if err != nil {
		t.Fatalf("NewV1HostClient failed: %v", err)
	}
	hs, err := client.Handshake(context.Background(), nil)
	if err != nil || hs.ContractDigest != AgentCatalogDigest {
		t.Fatalf("Handshake failed: %v %+v", err, hs)
	}
	rec, err := client.ReconcileRun(context.Background(), "ws-go-1", "run-unk-1", 2, "interrupted", "verified", "audit-go-1")
	if err != nil || rec.ReDispatched {
		t.Fatalf("ReconcileRun failed: %v %+v", err, rec)
	}
}

func TestVerifyV1HostIdentity(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/v1/identity" || r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(V1IdentityResponse{
			NodeID:          "node-1",
			WorkspaceID:     "ws-id-1",
			AuthorityID:     "auth-1",
			InstanceID:      "inst-id-1",
			InstanceEpoch:   1,
			ProtocolVersion: AgentEngineProtocolVersion,
			ContractDigest:  AgentCatalogDigest,
			PromptEstimator: AgentPromptEstimatorID,
		})
	}))
	defer srv.Close()

	id, err := VerifyV1HostIdentity(context.Background(), srv.URL, "ws-id-1", "inst-id-1", AgentCatalogDigest)
	if err != nil || id.WorkspaceID != "ws-id-1" {
		t.Fatalf("VerifyV1HostIdentity failed: %v %+v", err, id)
	}
	if _, err := VerifyV1HostIdentity(context.Background(), srv.URL, "wrong-ws", "inst-id-1", AgentCatalogDigest); err == nil {
		t.Fatal("VerifyV1HostIdentity accepted mismatched workspace_id")
	}
	if _, err := VerifyV1HostIdentity(context.Background(), "http://example.com:8080", "ws-id-1", "inst-id-1", AgentCatalogDigest); err == nil {
		t.Fatal("VerifyV1HostIdentity accepted non-loopback origin")
	}

	incompleteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(V1IdentityResponse{
			NodeID:          "node-1",
			WorkspaceID:     "",
			AuthorityID:     "auth-1",
			InstanceID:      "inst-id-1",
			ProtocolVersion: AgentEngineProtocolVersion,
			ContractDigest:  AgentCatalogDigest,
			PromptEstimator: AgentPromptEstimatorID,
		})
	}))
	defer incompleteSrv.Close()
	if _, err := VerifyV1HostIdentity(context.Background(), incompleteSrv.URL, "", "", AgentCatalogDigest); err == nil {
		t.Fatal("VerifyV1HostIdentity accepted empty workspace_id")
	}
}

func TestReconcileReceiptRequiresExplicitNoRedispatch(t *testing.T) {
	for _, raw := range []string{`{}`, `null`, `{"re_dispatched":null}`, `{"re_dispatched":true}`, `{"re_dispatched":"false"}`} {
		var result V1ReconcileResult
		if err := json.Unmarshal([]byte(raw), &result); err == nil {
			t.Errorf("accepted an unconfirmed settlement: %s", raw)
		}
	}
	var result V1ReconcileResult
	if err := json.Unmarshal([]byte(`{"re_dispatched":false,"audit_id":"audit-1","new_state_revision":18,"conflict_unlocked":true}`), &result); err != nil ||
		result.ReDispatched || result.AuditID != "audit-1" || result.NewStateRevision != 18 || !result.ConflictUnlocked {
		t.Fatalf("lost settlement receipt: %+v, %v", result, err)
	}
}

func TestRecoverOriginalAdmission(t *testing.T) {
	for _, tc := range []struct {
		state, disposition, run, flag string
		valid                         bool
	}{
		{"processing", "in_progress", "r", "false", true}, {"succeeded", "replay", "r", "false", true},
		{"unknown_outcome", "replay", "r", "false", true}, {"failed_final", "replay", "r", "false", true},
		{"succeeded", "replay", "different", "false", false}, {"processing", "replay", "r", "false", false},
		{"succeeded", "replay", "r", "true", false}, {"succeeded", "replay", "r", "", false},
	} {
		t.Run(tc.state+tc.run+tc.flag, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var ids map[string]string
				if r.Method != "POST" || r.URL.Path != "/api/workspace/v1/chat/admissions/recover" || r.Header.Get("Authorization") != "Bearer fixture" || json.NewDecoder(r.Body).Decode(&ids) != nil || len(ids) != 3 || ids["operation_id"] != "op" || ids["run_id"] != "r" || ids["workspace_id"] != "ws" {
					t.Error("unexpected request")
					w.WriteHeader(400)
					return
				}
				if tc.state == "processing" {
					w.WriteHeader(202)
				}
				result := map[string]any{"operation_id": "op", "run_id": tc.run, "workspace_id": "ws", "state": tc.state, "disposition": tc.disposition, "result": "not displayed"}
				if tc.flag != "" {
					result["re_dispatched"] = tc.flag == "true"
				}
				_ = json.NewEncoder(w).Encode(result)
			}))
			defer server.Close()
			c := &V1HostClient{Origin: server.URL, HTTP: server.Client(), BearerToken: "fixture"}
			got, err := c.RecoverAdmission(context.Background(), "ws", "op", "r")
			if (err == nil) != tc.valid || tc.valid && (got.State != tc.state || got.ReDispatched) {
				t.Fatalf("unexpected receipt %+v, %v", got, err)
			}
		})
	}
}

func TestOriginalAdmissionSingleID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]string
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req) != 2 {
			t.Error("expected exactly one lookup key")
		}
		receipt := map[string]any{"workspace_id": "ws", "operation_id": "op", "run_id": nil, "disposition": "draft_only", "state": "draft_consumed", "re_dispatched": false, "draft": map[string]string{"turn_id": "u", "send_operation_id": "op"}}
		if req["run_id"] == "r" {
			receipt["run_id"] = "r"
			receipt["disposition"] = "replay"
			receipt["state"] = "failed_final"
		}
		_ = json.NewEncoder(w).Encode(receipt)
	}))
	defer srv.Close()
	client := V1HostClient{HTTP: srv.Client(), Origin: srv.URL, BearerToken: "mock"}
	for _, ids := range [][2]string{{"op", ""}, {"", "r"}} {
		got, err := client.RecoverAdmission(context.Background(), "ws", ids[0], ids[1])
		if err != nil || got.OperationID != "op" || got.RunID != ids[1] {
			t.Fatalf("invalid original receipt %+v %v", got, err)
		}
	}
	if _, err := client.RecoverAdmission(context.Background(), "ws", "", ""); err == nil {
		t.Fatal("accepted missing lookup")
	}
}

func TestV1HandshakeValidatesRequiredCapabilities(t *testing.T) {
	var advertised []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspace/v1/handshake" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(V1HandshakeResponse{
			ProtocolVersion:       AgentEngineProtocolVersion,
			ContractDigest:        AgentCatalogDigest,
			AvailableCapabilities: advertised,
			PromptEstimator:       AgentPromptEstimatorID,
		})
	}))
	defer srv.Close()

	client, err := NewV1HostClient(V1LocalConnectionTicket{
		Origin:      srv.URL,
		BearerToken: "synthetic-cap-token",
	})
	if err != nil {
		t.Fatalf("NewV1HostClient failed: %v", err)
	}

	// Default required capabilities require both engine.protocol.v1 and resource_guard.seven_dim.
	advertised = []string{"engine.protocol.v1"}
	if _, err := client.Handshake(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "missing_capability") {
		t.Fatalf("expected missing_capability error when resource_guard.seven_dim absent, got %v", err)
	}

	advertised = nil
	if _, err := client.Handshake(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "missing_capability") {
		t.Fatalf("expected missing_capability error when available_capabilities empty, got %v", err)
	}

	// Explicit custom required capabilities must also be present in server response.
	advertised = []string{"engine.protocol.v1", "resource_guard.seven_dim"}
	if _, err := client.Handshake(context.Background(), []string{"engine.protocol.v1", "custom.required.cap"}); err == nil || !strings.Contains(err.Error(), "missing_capability") {
		t.Fatalf("expected missing_capability error for custom required capability, got %v", err)
	}

	advertised = []string{"engine.protocol.v1", "resource_guard.seven_dim", "custom.required.cap"}
	if _, err := client.Handshake(context.Background(), []string{"engine.protocol.v1", "custom.required.cap"}); err != nil {
		t.Fatalf("expected Handshake to succeed when all required capabilities are advertised, got %v", err)
	}
}

func TestV1HostClientAndVerifyIdentityForbidRedirects(t *testing.T) {
	var redirectHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/workspace/v1/identity":
			_ = json.NewEncoder(w).Encode(V1IdentityResponse{
				NodeID:          "node-redirected",
				WorkspaceID:     "ws-redir",
				AuthorityID:     "auth-1",
				InstanceID:      "inst-redir",
				InstanceEpoch:   1,
				ProtocolVersion: AgentEngineProtocolVersion,
				ContractDigest:  AgentCatalogDigest,
				PromptEstimator: AgentPromptEstimatorID,
			})
		case "/api/workspace/v1/handshake":
			_ = json.NewEncoder(w).Encode(V1HandshakeResponse{
				ProtocolVersion:       AgentEngineProtocolVersion,
				ContractDigest:        AgentCatalogDigest,
				AvailableCapabilities: []string{"engine.protocol.v1", "resource_guard.seven_dim"},
				PromptEstimator:       AgentPromptEstimatorID,
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"engine_resource_guard_active": true})
		}
	}))
	defer targetSrv.Close()

	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bare-3xx" {
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		http.Redirect(w, r, targetSrv.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer redirectSrv.Close()

	if _, err := VerifyV1HostIdentity(context.Background(), redirectSrv.URL, "ws-redir", "inst-redir", AgentCatalogDigest); err == nil || !strings.Contains(err.Error(), "forbids HTTP redirects") {
		t.Fatalf("VerifyV1HostIdentity followed or accepted HTTP redirect: %v", err)
	}
	if redirectHits.Load() != 0 {
		t.Fatalf("VerifyV1HostIdentity followed redirect %d time(s)", redirectHits.Load())
	}

	client, err := NewV1HostClient(V1LocalConnectionTicket{
		Origin:      redirectSrv.URL,
		BearerToken: "synthetic-secret-must-not-redirect",
	})
	if err != nil {
		t.Fatalf("NewV1HostClient failed: %v", err)
	}
	if _, err := client.Handshake(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "forbids HTTP redirects") {
		t.Fatalf("Handshake followed or accepted HTTP redirect: %v", err)
	}
	if _, err := client.Diagnostics(context.Background()); err == nil || !strings.Contains(err.Error(), "forbids HTTP redirects") {
		t.Fatalf("Diagnostics followed or accepted HTTP redirect: %v", err)
	}
	if redirectHits.Load() != 0 {
		t.Fatalf("V1HostClient followed redirect %d time(s)", redirectHits.Load())
	}

	// Even a directly constructed V1HostClient with a default http.Client (nil CheckRedirect)
	// must forbid redirects and bare 3xx statuses without leaking credentials.
	direct := &V1HostClient{
		Origin:      redirectSrv.URL,
		BearerToken: "synthetic-direct-client-token",
		HTTP:        redirectSrv.Client(),
	}
	if _, err := direct.Diagnostics(context.Background()); err == nil || !strings.Contains(err.Error(), "forbids HTTP redirects") {
		t.Fatalf("direct V1HostClient followed or accepted HTTP redirect: %v", err)
	}
	if err := direct.doJSON(context.Background(), http.MethodGet, "/bare-3xx", true, nil, nil); err == nil || !strings.Contains(err.Error(), "forbids HTTP redirects") {
		t.Fatalf("direct V1HostClient accepted bare 3xx response: %v", err)
	}
	if redirectHits.Load() != 0 {
		t.Fatalf("direct V1HostClient followed redirect %d time(s)", redirectHits.Load())
	}
}

func TestCompactionRecoveryRefusesAmbiguousReceipt(t *testing.T) {
	for _, change := range []map[string]any{
		{"operation_kind": "chat.send"}, {"run_id": "r"}, {"operation_id": "other"},
		{"re_dispatched": true}, {"re_dispatched": nil}, {"disposition": "draft_only"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != "/api/workspace/v1/chat/admissions/recover" {
				t.Error("unexpected dispatch")
			}
			receipt := map[string]any{"workspace_id": "ws", "operation_id": "op", "operation_kind": "chat.compact",
				"state": "succeeded", "disposition": "replay", "re_dispatched": false}
			for k, v := range change {
				receipt[k] = v
			}
			_ = json.NewEncoder(w).Encode(receipt)
		}))
		c := V1HostClient{Origin: server.URL, HTTP: server.Client(), BearerToken: "fixture"}
		_, err := c.RecoverCompaction(context.Background(), "ws", "op")
		server.Close()
		if err == nil {
			t.Fatalf("accepted ambiguous receipt %v", change)
		}
	}
}

func TestCompactionReviewRejectsUnboundEvidence(t *testing.T) {
	for _, change := range []map[string]any{{"actor": "other"}, {"audit_id": "other"}, {"re_dispatched": nil}, {"re_dispatched": true}, {"reason": "other"}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "POST" || r.URL.Path != "/api/workspace/v1/chat/admissions/reconcile" {
				t.Error("unexpected dispatch")
			}
			review := map[string]any{"actor": "owner", "audit_id": "audit", "reason": "test", "re_dispatched": false}
			for k, v := range change {
				review[k] = v
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"workspace_id": "ws", "operation_kind": "chat.compact", "operation_id": "op",
				"state": "unknown_outcome", "side_effect_uncertain": true, "re_dispatched": false, "result": map[string]any{"manual_review": review}})
		}))
		c := V1HostClient{Origin: server.URL, HTTP: server.Client(), BearerToken: "fixture"}
		_, err := c.ReviewCompaction(context.Background(), "ws", "op", "audit", "test", "owner")
		server.Close()
		if err == nil {
			t.Fatalf("accepted invalid audit %v", change)
		}
	}
}

func TestRecoverAdmissionAcceptsDraftRestoredRetryableAndUnknownUncertain(t *testing.T) {
	t.Run("accepts draft_restored receipt from restore-unadmitted", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/workspace/v1/chat/admissions/recover" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workspace_id":            "ws",
				"operation_id":            "op-draft",
				"state":                   "draft_restored",
				"disposition":             "restored",
				"run_id":                  nil,
				"restored_draft_revision": 4,
				"draft": map[string]any{
					"send_operation_id": "op-draft",
					"turn_id":           "turn-1",
				},
				"re_dispatched": false,
			})
		}))
		defer server.Close()
		c := V1HostClient{Origin: server.URL, HTTP: server.Client(), BearerToken: "fixture"}
		receipt, err := c.RecoverAdmission(context.Background(), "ws", "op-draft", "")
		if err != nil {
			t.Fatalf("expected draft_restored receipt to be accepted, got %v", err)
		}
		if receipt.State != "draft_restored" || receipt.Disposition != "restored" || receipt.RunID != "" {
			t.Fatalf("unexpected receipt %+v", receipt)
		}
		if receipt.SideEffectUncertain {
			t.Fatalf("expected SideEffectUncertain=false for draft_restored, got true")
		}
	})

	t.Run("accepts retryable replay receipt", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workspace_id":  "ws",
				"operation_id":  "op-retry",
				"run_id":        "run-1",
				"state":         "retryable",
				"disposition":   "replay",
				"re_dispatched": false,
			})
		}))
		defer server.Close()
		c := V1HostClient{Origin: server.URL, HTTP: server.Client(), BearerToken: "fixture"}
		receipt, err := c.RecoverAdmission(context.Background(), "ws", "op-retry", "run-1")
		if err != nil {
			t.Fatalf("expected retryable receipt to be accepted, got %v", err)
		}
		if receipt.State != "retryable" || receipt.Disposition != "replay" || receipt.RunID != "run-1" {
			t.Fatalf("unexpected receipt %+v", receipt)
		}
		if receipt.SideEffectUncertain {
			t.Fatalf("expected SideEffectUncertain=false for retryable, got true")
		}
	})

	t.Run("preserves side_effect_uncertain on non-compact unknown_outcome", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Rust recover_chat_receipt historically omitted top-level side_effect_uncertain.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workspace_id":  "ws",
				"operation_id":  "op-unk",
				"run_id":        "run-unk",
				"state":         "unknown_outcome",
				"disposition":   "replay",
				"re_dispatched": false,
			})
		}))
		defer server.Close()
		c := V1HostClient{Origin: server.URL, HTTP: server.Client(), BearerToken: "fixture"}
		receipt, err := c.RecoverAdmission(context.Background(), "ws", "op-unk", "run-unk")
		if err != nil {
			t.Fatalf("expected unknown_outcome receipt to be accepted, got %v", err)
		}
		if !receipt.SideEffectUncertain {
			t.Fatalf("expected SideEffectUncertain=true for chat.send unknown_outcome, got false")
		}
	})

	t.Run("rejects malformed draft_restored without valid revision or draft match", func(t *testing.T) {
		for _, bad := range []map[string]any{
			{"restored_draft_revision": 0},
			{"restored_draft_revision": nil},
			{"run_id": "run-unexpected"},
			{"draft": map[string]any{"send_operation_id": "other", "turn_id": "turn-1"}},
		} {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				receipt := map[string]any{
					"workspace_id":            "ws",
					"operation_id":            "op-draft",
					"state":                   "draft_restored",
					"disposition":             "restored",
					"run_id":                  nil,
					"restored_draft_revision": 4,
					"draft": map[string]any{
						"send_operation_id": "op-draft",
						"turn_id":           "turn-1",
					},
					"re_dispatched": false,
				}
				for k, v := range bad {
					receipt[k] = v
				}
				_ = json.NewEncoder(w).Encode(receipt)
			}))
			c := V1HostClient{Origin: server.URL, HTTP: server.Client(), BearerToken: "fixture"}
			_, err := c.RecoverAdmission(context.Background(), "ws", "op-draft", "")
			server.Close()
			if err == nil {
				t.Fatalf("expected malformed draft_restored %v to be rejected", bad)
			}
		}
	})
}

func TestRecoverAdmissionAcceptsTurnBoundDistinctOperationID(t *testing.T) {
	t.Run("accepts chat.turn.binding receipt with distinct send_operation_id and chat operation_id", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			reqRunID        string
			status          int
			state           string
			disposition     string
			expectUncertain bool
		}{
			{"single operation_id replay succeeded", "", http.StatusOK, "succeeded", "replay", false},
			{"operation_id and run_id processing", "run-1", http.StatusAccepted, "processing", "in_progress", false},
			{"single operation_id replay unknown_outcome", "", http.StatusOK, "unknown_outcome", "replay", true},
			{"single operation_id replay failed_final", "", http.StatusOK, "failed_final", "replay", false},
			{"single operation_id replay retryable", "", http.StatusOK, "retryable", "replay", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var req map[string]string
					if r.Method != http.MethodPost || r.URL.Path != "/api/workspace/v1/chat/admissions/recover" || json.NewDecoder(r.Body).Decode(&req) != nil {
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if req["workspace_id"] != "ws" || req["operation_id"] != "send-op-1" || req["run_id"] != tc.reqRunID {
						t.Errorf("unexpected recover payload %+v", req)
					}
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"workspace_id":  "ws",
						"operation_id":  "chat-op-2",
						"run_id":        "run-1",
						"state":         tc.state,
						"disposition":   tc.disposition,
						"re_dispatched": false,
						"draft": map[string]any{
							"send_operation_id": "send-op-1",
							"turn_id":           "turn-1",
						},
					})
				}))
				defer server.Close()
				c := V1HostClient{Origin: server.URL, HTTP: server.Client(), BearerToken: "fixture"}
				got, err := c.RecoverAdmission(context.Background(), "ws", "send-op-1", tc.reqRunID)
				if err != nil {
					t.Fatalf("expected valid chat.turn.binding receipt to be accepted, got %v", err)
				}
				if got.OperationID != "chat-op-2" || got.RunID != "run-1" || got.State != tc.state ||
					got.Disposition != tc.disposition || got.ReDispatched || got.SideEffectUncertain != tc.expectUncertain {
					t.Fatalf("unexpected receipt %+v", got)
				}
			})
		}
	})

	t.Run("rejects distinct operation_id without valid chat.turn.binding proof", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			reqRunID string
			payload  map[string]any
		}{
			{
				name: "missing draft",
				payload: map[string]any{
					"workspace_id": "ws", "operation_id": "chat-op-2", "run_id": "run-1",
					"state": "succeeded", "disposition": "replay", "re_dispatched": false,
				},
			},
			{
				name: "mismatched draft send_operation_id",
				payload: map[string]any{
					"workspace_id": "ws", "operation_id": "chat-op-2", "run_id": "run-1",
					"state": "succeeded", "disposition": "replay", "re_dispatched": false,
					"draft": map[string]any{"send_operation_id": "other-send", "turn_id": "turn-1"},
				},
			},
			{
				name: "blank draft turn_id",
				payload: map[string]any{
					"workspace_id": "ws", "operation_id": "chat-op-2", "run_id": "run-1",
					"state": "succeeded", "disposition": "replay", "re_dispatched": false,
					"draft": map[string]any{"send_operation_id": "send-op-1", "turn_id": "   "},
				},
			},
			{
				name: "draft_only must not rewrite operation_id",
				payload: map[string]any{
					"workspace_id": "ws", "operation_id": "chat-op-2", "run_id": nil,
					"state": "draft_consumed", "disposition": "draft_only", "re_dispatched": false,
					"draft": map[string]any{"send_operation_id": "send-op-1", "turn_id": "turn-1"},
				},
			},
			{
				name: "draft_restored must not rewrite operation_id",
				payload: map[string]any{
					"workspace_id": "ws", "operation_id": "chat-op-2", "run_id": nil,
					"state": "draft_restored", "disposition": "restored", "restored_draft_revision": 4, "re_dispatched": false,
					"draft": map[string]any{"send_operation_id": "send-op-1", "turn_id": "turn-1"},
				},
			},
			{
				name:     "mismatched run_id",
				reqRunID: "run-expected",
				payload: map[string]any{
					"workspace_id": "ws", "operation_id": "chat-op-2", "run_id": "run-other",
					"state": "succeeded", "disposition": "replay", "re_dispatched": false,
					"draft": map[string]any{"send_operation_id": "send-op-1", "turn_id": "turn-1"},
				},
			},
			{
				name: "re_dispatched true",
				payload: map[string]any{
					"workspace_id": "ws", "operation_id": "chat-op-2", "run_id": "run-1",
					"state": "succeeded", "disposition": "replay", "re_dispatched": true,
					"draft": map[string]any{"send_operation_id": "send-op-1", "turn_id": "turn-1"},
				},
			},
			{
				name: "whitespace around operation_id",
				payload: map[string]any{
					"workspace_id": "ws", "operation_id": " chat-op-2 ", "run_id": "run-1",
					"state": "succeeded", "disposition": "replay", "re_dispatched": false,
					"draft": map[string]any{"send_operation_id": "send-op-1", "turn_id": "turn-1"},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_ = json.NewEncoder(w).Encode(tc.payload)
				}))
				defer server.Close()
				c := V1HostClient{Origin: server.URL, HTTP: server.Client(), BearerToken: "fixture"}
				if _, err := c.RecoverAdmission(context.Background(), "ws", "send-op-1", tc.reqRunID); err == nil {
					t.Fatalf("expected invalid distinct operation_id receipt %q to be rejected", tc.name)
				}
			})
		}
	})

	t.Run("RecoverCompaction still rejects distinct operation_id even with draft", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workspace_id":   "ws",
				"operation_kind": "chat.compact",
				"operation_id":   "compact-other",
				"state":          "succeeded",
				"disposition":    "replay",
				"re_dispatched":  false,
				"draft": map[string]any{
					"send_operation_id": "compact-1",
					"turn_id":           "turn-1",
				},
			})
		}))
		defer server.Close()
		c := V1HostClient{Origin: server.URL, HTTP: server.Client(), BearerToken: "fixture"}
		if _, err := c.RecoverCompaction(context.Background(), "ws", "compact-1"); err == nil {
			t.Fatal("expected RecoverCompaction to reject distinct operation_id")
		}
	})
}
