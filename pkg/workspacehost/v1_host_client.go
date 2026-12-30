package workspacehost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// V1LocalConnectionTicket mirrors `<root>/runtime/local-connection.json` (`0600`)
// written by `starry-host-desktop --v1-http-host`.
type V1LocalConnectionTicket struct {
	SchemaVersion   uint32 `json:"schema_version"`
	Origin          string `json:"origin"`
	WsOrigin        string `json:"ws_origin"`
	WorkspaceID     string `json:"workspace_id"`
	AuthorityID     string `json:"authority_id"`
	InstanceID      string `json:"instance_id"`
	InstanceEpoch   uint64 `json:"instance_epoch"`
	NodeID          string `json:"node_id"`
	PrincipalID     string `json:"principal_id"`
	DeviceID        string `json:"device_id"`
	BearerToken     string `json:"bearer_token"`
	ProtocolVersion uint32 `json:"protocol_version"`
	ContractDigest  string `json:"contract_digest"`
	PromptEstimator string `json:"prompt_estimator"`
	PID             uint32 `json:"pid"`
	StartedAtMs     uint64 `json:"started_at_ms"`
}

// V1LocalServiceDiscovery mirrors `<root>/runtime/local-service.json` (no bearer token).
type V1LocalServiceDiscovery struct {
	SchemaVersion   uint32 `json:"schema_version"`
	Origin          string `json:"origin"`
	WsOrigin        string `json:"ws_origin"`
	WorkspaceID     string `json:"workspace_id"`
	AuthorityID     string `json:"authority_id"`
	InstanceID      string `json:"instance_id"`
	InstanceEpoch   uint64 `json:"instance_epoch"`
	NodeID          string `json:"node_id"`
	ProtocolVersion uint32 `json:"protocol_version"`
	ContractDigest  string `json:"contract_digest"`
	PromptEstimator string `json:"prompt_estimator"`
	PID             uint32 `json:"pid"`
	StartedAtMs     uint64 `json:"started_at_ms"`
}

// V1HandshakeResponse matches EngineProtocolHandshakeResponse (E15 two-party handshake).
type V1HandshakeResponse struct {
	ProtocolVersion       uint32   `json:"protocol_version"`
	ContractDigest        string   `json:"contract_digest"`
	AvailableCapabilities []string `json:"available_capabilities"`
	PromptEstimator       string   `json:"prompt_estimator"`
}

// V1ReconcileResult matches ReconcileResultFrame (`ReDispatched` MUST always be false).
type V1ReconcileResult struct {
	ReDispatched               bool   `json:"re_dispatched"`
	LinkedNewOperationRequired bool   `json:"linked_new_operation_required"`
	ConflictUnlocked           bool   `json:"conflict_unlocked"`
	NewStateRevision           uint64 `json:"new_state_revision"`
	AuditID                    string `json:"audit_id"`
}

// UnmarshalJSON requires a positive acknowledgement that neither kind of
// settlement dispatched work. A missing or null field is not an acknowledgement.
func (r *V1ReconcileResult) UnmarshalJSON(data []byte) error {
	type receipt V1ReconcileResult
	var wire struct {
		receipt
		ReDispatched *bool `json:"re_dispatched"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.ReDispatched == nil || *wire.ReDispatched {
		return errors.New("reconcile redline violated: re_dispatched must be false")
	}
	*r = V1ReconcileResult(wire.receipt)
	return nil
}

// V1HostError represents a desensitized ErrorEnvelope returned by the Rust V1 Host.
type V1HostError struct {
	StatusCode          int    `json:"-"`
	Code                string `json:"code"`
	Message             string `json:"message"`
	Retryable           bool   `json:"retryable"`
	SideEffectUncertain bool   `json:"side_effect_uncertain"`
	RequestID           string `json:"request_id"`
}

func (e *V1HostError) Error() string {
	return fmt.Sprintf("v1 host error (%d %s): %s", e.StatusCode, e.Code, e.Message)
}

const maxV1DiscoveryFileBytes int64 = 64 << 10

// DiscoverV1LocalHost reads and validates `<root>/runtime/local-connection.json` (`0600`)
// and `<root>/runtime/local-service.json` written by `starry-host-desktop --v1-http-host`.
func DiscoverV1LocalHost(workspaceRoot string) (V1LocalConnectionTicket, error) {
	var ticket V1LocalConnectionTicket
	runtimeDir := filepath.Join(workspaceRoot, "runtime")
	rtInfo, err := os.Lstat(runtimeDir)
	if err != nil {
		return ticket, err
	}
	if rtInfo.Mode()&os.ModeSymlink != 0 || !rtInfo.IsDir() {
		return ticket, errors.New("runtime directory must be a real directory without symlinks")
	}
	connPath := filepath.Join(runtimeDir, "local-connection.json")
	svcPath := filepath.Join(runtimeDir, "local-service.json")

	connInfo, err := os.Lstat(connPath)
	if err != nil {
		return ticket, err
	}
	if connInfo.Mode()&os.ModeSymlink != 0 || !connInfo.Mode().IsRegular() {
		return ticket, errors.New("local-connection.json must be a regular file without symlinks")
	}
	if connInfo.Size() > maxV1DiscoveryFileBytes {
		return ticket, errors.New("local-connection.json exceeds size limit")
	}
	svcInfo, err := os.Lstat(svcPath)
	if err != nil {
		return ticket, err
	}
	if svcInfo.Mode()&os.ModeSymlink != 0 || !svcInfo.Mode().IsRegular() {
		return ticket, errors.New("local-service.json must be a regular file without symlinks")
	}
	if svcInfo.Size() > maxV1DiscoveryFileBytes {
		return ticket, errors.New("local-service.json exceeds size limit")
	}

	file, err := os.Open(connPath)
	if err != nil {
		return ticket, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(connInfo, opened) || !privateV1Ticket(file, opened) {
		return ticket, errors.New("local-connection.json requires owner-only permissions (0600 or protected DACL)")
	}
	connBytes, err := io.ReadAll(io.LimitReader(file, maxV1DiscoveryFileBytes+1))
	if int64(len(connBytes)) > maxV1DiscoveryFileBytes {
		return ticket, errors.New("local-connection.json exceeds size limit")
	}
	if err != nil {
		return ticket, err
	}
	if err := json.Unmarshal(connBytes, &ticket); err != nil {
		return ticket, err
	}
	if ticket.SchemaVersion != 1 ||
		ticket.BearerToken == "" ||
		ticket.Origin == "" ||
		ticket.WorkspaceID == "" ||
		ticket.InstanceID == "" ||
		ticket.PID == 0 ||
		ticket.ProtocolVersion != AgentEngineProtocolVersion ||
		ticket.ContractDigest != AgentCatalogDigest ||
		ticket.PromptEstimator != AgentPromptEstimatorID {
		return ticket, errors.New("invalid or incompatible local-connection.json ticket")
	}
	svcBytes, err := os.ReadFile(svcPath)
	if err != nil {
		return ticket, err
	}
	if bytes.Contains(svcBytes, []byte(ticket.BearerToken)) {
		return ticket, errors.New("local-service.json leaked bearer_token")
	}
	var disc V1LocalServiceDiscovery
	if err := json.Unmarshal(svcBytes, &disc); err != nil {
		return ticket, err
	}
	if disc.SchemaVersion != ticket.SchemaVersion ||
		disc.Origin != ticket.Origin ||
		disc.WorkspaceID != ticket.WorkspaceID ||
		disc.InstanceID != ticket.InstanceID ||
		disc.PID != ticket.PID ||
		disc.ProtocolVersion != ticket.ProtocolVersion ||
		disc.ContractDigest != ticket.ContractDigest ||
		disc.PromptEstimator != ticket.PromptEstimator {
		return ticket, errors.New("local-service.json does not match local-connection.json")
	}
	return ticket, nil
}

// V1HostClient is the minimal S1-Cutover Go client for the single local Rust Desktop Host.
type V1HostClient struct {
	Origin      string
	BearerToken string
	HTTP        *http.Client
}

func forbidV1HostRedirect(_ *http.Request, _ []*http.Request) error {
	return errors.New("S1-Cutover local host client forbids HTTP redirects")
}

func newV1LoopbackHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: forbidV1HostRedirect,
	}
}

// NewV1HostClient constructs a loopback-only V1 Host client from a verified discovery ticket.
func NewV1HostClient(ticket V1LocalConnectionTicket) (*V1HostClient, error) {
	u, err := url.Parse(ticket.Origin)
	if err != nil {
		return nil, err
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return nil, errors.New("S1-Cutover local host origin must be loopback")
	}
	return &V1HostClient{
		Origin:      strings.TrimRight(ticket.Origin, "/"),
		BearerToken: ticket.BearerToken,
		HTTP:        newV1LoopbackHTTPClient(10 * time.Second),
	}, nil
}

func (c *V1HostClient) doJSON(ctx context.Context, method, path string, auth bool, body any, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Origin+path, reader)
	if err != nil {
		return err
	}
	if auth {
		req.Header.Set("Authorization", "Bearer "+c.BearerToken)
		req.Header.Set("X-Starry-Protocol-Version", strconv.FormatUint(uint64(AgentEngineProtocolVersion), 10))
		req.Header.Set("X-Starry-Contract-Digest", AgentCatalogDigest)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = newV1LoopbackHTTPClient(10 * time.Second)
	} else if httpClient.CheckRedirect == nil {
		cloned := *httpClient
		cloned.CheckRedirect = forbidV1HostRedirect
		httpClient = &cloned
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return errors.New("S1-Cutover local host client forbids HTTP redirects")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		hostErr := &V1HostError{StatusCode: resp.StatusCode}
		if json.Unmarshal(raw, hostErr) != nil || hostErr.Code == "" {
			hostErr.Code = fmt.Sprintf("http_%d", resp.StatusCode)
			hostErr.Message = string(raw)
		}
		return hostErr
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// GatewayHealth verifies the managed Gateway through the authenticated Host
// proxy. A valid signed-out response also proves the listener is available.
func (c *V1HostClient) GatewayHealth(ctx context.Context) error {
	var result struct {
		Status     string `json:"status"`
		APIVersion string `json:"apiVersion"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/workspace/v1/gateway/v1/health", true, nil, &result); err != nil {
		return err
	}
	if (result.APIVersion != "" && result.APIVersion != "1") || (result.Status != "ready" && result.Status != "not-signed-in") {
		return errors.New("unexpected Gateway health response")
	}
	return nil
}

// V1IdentityResponse matches GET /api/workspace/v1/identity (unauthenticated allowlist).
type V1IdentityResponse struct {
	NodeID                string   `json:"node_id"`
	WorkspaceID           string   `json:"workspace_id"`
	AuthorityID           string   `json:"authority_id"`
	InstanceID            string   `json:"instance_id"`
	InstanceEpoch         uint64   `json:"instance_epoch"`
	ProtocolVersion       uint32   `json:"protocol_version"`
	ContractDigest        string   `json:"contract_digest"`
	PromptEstimator       string   `json:"prompt_estimator"`
	AvailableCapabilities []string `json:"available_capabilities"`
}

// VerifyV1HostIdentity probes GET /api/workspace/v1/identity on a loopback
// Rust V1 Host without sending any Authorization header or credential, and
// verifies E15 two-party protocol/contract/estimator and workspace/instance pins.
func VerifyV1HostIdentity(ctx context.Context, origin, workspaceID, instanceID, contractDigest string) (V1IdentityResponse, error) {
	var resp V1IdentityResponse
	u, err := url.Parse(origin)
	if err != nil {
		return resp, err
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return resp, errors.New("S1-Cutover local host origin must be loopback")
	}
	client := &V1HostClient{
		Origin: strings.TrimRight(origin, "/"),
		HTTP:   newV1LoopbackHTTPClient(4 * time.Second),
	}
	if err := client.doJSON(ctx, http.MethodGet, "/api/workspace/v1/identity", false, nil, &resp); err != nil {
		return resp, err
	}
	if resp.ProtocolVersion != AgentEngineProtocolVersion ||
		resp.ContractDigest != AgentCatalogDigest ||
		resp.PromptEstimator != AgentPromptEstimatorID {
		return resp, errors.New("E15 identity contract mismatch")
	}
	if strings.TrimSpace(resp.WorkspaceID) == "" || strings.TrimSpace(resp.InstanceID) == "" {
		return resp, errors.New("incomplete Host identity response")
	}
	if contractDigest != "" && resp.ContractDigest != contractDigest {
		return resp, errors.New("Host contract digest mismatch")
	}
	if workspaceID != "" && resp.WorkspaceID != workspaceID {
		return resp, errors.New("Host workspace identity mismatch")
	}
	if instanceID != "" && resp.InstanceID != instanceID {
		return resp, errors.New("Host instance identity mismatch")
	}
	return resp, nil
}

// Handshake enforces E15 two-party protocol, contract digest, estimator & capability verification against generated constants.
func (c *V1HostClient) Handshake(ctx context.Context, requiredCapabilities []string) (V1HandshakeResponse, error) {
	var resp V1HandshakeResponse
	if requiredCapabilities == nil {
		requiredCapabilities = []string{"engine.protocol.v1", "resource_guard.seven_dim"}
	}
	err := c.doJSON(ctx, http.MethodPost, "/api/workspace/v1/handshake", true, map[string]any{
		"protocol_version":      AgentEngineProtocolVersion,
		"contract_digest":       AgentCatalogDigest,
		"required_capabilities": requiredCapabilities,
	}, &resp)
	if err != nil {
		return resp, err
	}
	if resp.ProtocolVersion != AgentEngineProtocolVersion {
		return resp, errors.New("E15 handshake response mismatch: protocol_version_mismatch")
	}
	if err := VerifyTwoPartyHandshake(
		TwoPartyHandshake{
			ProtocolVersion: AgentEngineProtocolVersion,
			ContractDigest:  AgentCatalogDigest,
			Capabilities:    requiredCapabilities,
			PromptEstimator: AgentPromptEstimatorID,
		},
		TwoPartyHandshake{
			ProtocolVersion: int(resp.ProtocolVersion),
			ContractDigest:  resp.ContractDigest,
			Capabilities:    resp.AvailableCapabilities,
			PromptEstimator: resp.PromptEstimator,
		},
		AgentCatalogDigest,
	); err != nil {
		return resp, fmt.Errorf("E15 handshake response mismatch: %w", err)
	}
	return resp, nil
}

// Diagnostics fetches live ResourceGuard & schema diagnostics (P0 control).
func (c *V1HostClient) Diagnostics(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	err := c.doJSON(ctx, http.MethodGet, "/api/workspace/v1/agent/diagnostics", true, nil, &out)
	return out, err
}

var validV1ReconcileActions = map[string]struct{}{
	"record_fact":          {},
	"attach_evidence":      {},
	"mark_risk":            {},
	"unlock_conflict_lock": {},
}

var validV1ReconcileOutcomeClasses = map[string]struct{}{
	"confirmed_succeeded":             {},
	"confirmed_failed_no_effect":      {},
	"confirmed_not_dispatched":        {},
	"dispatched_unknown_outcome":      {},
	"effect_applied_output_corrupted": {},
	"prior_writer_uncertain":          {},
}

// ReconcileRun performs authoritative run reconciliation (strictly zero auto re-dispatch).
func (c *V1HostClient) ReconcileRun(ctx context.Context, workspaceID, runID string, expectedRev uint64, targetStatus, factSummary, auditID string) (V1ReconcileResult, error) {
	var out V1ReconcileResult
	payload := map[string]any{
		"expected_state_revision": expectedRev,
		"target_status":           targetStatus,
		"fact_summary":            factSummary,
	}
	if workspaceID != "" {
		payload["workspace_id"] = workspaceID
	}
	if auditID != "" {
		payload["audit_id"] = auditID
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/workspace/v1/runs/"+url.PathEscape(runID)+"/reconcile", true, payload, &out); err != nil {
		return out, err
	}
	return out, nil
}

// ReconcileOperation performs authoritative operation reconciliation (strictly zero auto re-dispatch).
func (c *V1HostClient) ReconcileOperation(
	ctx context.Context,
	workspaceID, authorityID, runID, callID, stepKey string,
	expectedRev uint64,
	action, recordedOutcomeClass, factSummary string,
	unlockConflictLock bool,
	auditID string,
) (V1ReconcileResult, error) {
	var out V1ReconcileResult
	if _, ok := validV1ReconcileActions[action]; !ok {
		return out, fmt.Errorf("invalid reconcile action %q", action)
	}
	if _, ok := validV1ReconcileOutcomeClasses[recordedOutcomeClass]; !ok {
		return out, fmt.Errorf("invalid reconcile outcome class %q", recordedOutcomeClass)
	}
	payload := map[string]any{
		"expected_state_revision": expectedRev,
		"action":                  action,
		"recorded_outcome_class":  recordedOutcomeClass,
		"fact_summary":            factSummary,
		"unlock_conflict_lock":    unlockConflictLock,
	}
	if workspaceID != "" {
		payload["workspace_id"] = workspaceID
	}
	if auditID != "" {
		payload["audit_id"] = auditID
	}
	path := fmt.Sprintf(
		"/api/workspace/v1/operations/%s/%s/%s/%s/reconcile",
		url.PathEscape(authorityID),
		url.PathEscape(runID),
		url.PathEscape(callID),
		url.PathEscape(stepKey),
	)
	if err := c.doJSON(ctx, http.MethodPost, path, true, payload, &out); err != nil {
		return out, err
	}
	return out, nil
}

// Stop triggers two-phase bounded drain & WAL checkpoint shutdown on the Rust V1 Host.
func (c *V1HostClient) Stop(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodPost, "/api/workspace/v1/service/stop", true, map[string]any{}, nil)
}

// V1AdmissionReceipt deliberately excludes model output and other result data.
type V1AdmissionReceipt struct {
	SideEffectUncertain bool   `json:"side_effect_uncertain,omitempty"`
	OperationKind       string `json:"operation_kind,omitempty"`
	WorkspaceID         string `json:"workspace_id"`
	OperationID         string `json:"operation_id"`
	RunID               string `json:"run_id,omitempty"`
	State               string `json:"state"`
	Disposition         string `json:"disposition"`
	ReDispatched        bool   `json:"re_dispatched"`
}

// RecoverAdmission checks the original receipt under the current principal.
// It never issues a chat request, even when the receipt cannot be recovered.
func (c *V1HostClient) RecoverAdmission(ctx context.Context, workspaceID, operationID, runID string) (V1AdmissionReceipt, error) {
	return c.recoverAdmission(ctx, workspaceID, operationID, runID, false)
}

// RecoverCompaction reads a runless admission without requesting another summary.
func (c *V1HostClient) RecoverCompaction(ctx context.Context, workspaceID, operationID string) (V1AdmissionReceipt, error) {
	return c.recoverAdmission(ctx, workspaceID, operationID, "", true)
}

func (c *V1HostClient) recoverAdmission(ctx context.Context, workspaceID, operationID, runID string, compact bool) (V1AdmissionReceipt, error) {
	var zero V1AdmissionReceipt
	if workspaceID == "" || (operationID == "" && runID == "") {
		return zero, errors.New("missing original admission identifiers")
	}
	body := map[string]string{}
	for key, id := range map[string]string{"workspace_id": workspaceID, "operation_id": operationID, "run_id": runID} {
		if strings.TrimSpace(id) != id {
			return zero, errors.New("invalid original admission identifiers")
		}
		if id != "" {
			body[key] = id
		}
	}
	if compact {
		body["operation_kind"] = "chat.compact"
	}
	var wire struct {
		V1AdmissionReceipt
		Confirmed             *bool  `json:"re_dispatched"`
		RestoredDraftRevision *int64 `json:"restored_draft_revision"`
		Draft                 *struct {
			ID   string `json:"send_operation_id"`
			Turn string `json:"turn_id"`
		} `json:"draft"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/workspace/v1/chat/admissions/recover", true, body, &wire); err != nil {
		return zero, err
	}
	valid := wire.Disposition == "in_progress" && wire.State == "processing" ||
		wire.Disposition == "replay" && (wire.State == "succeeded" || wire.State == "failed_final" || wire.State == "unknown_outcome" || wire.State == "retryable")
	operationMatched := operationID == "" || wire.OperationID == operationID
	if compact {
		valid = valid && wire.OperationKind == "chat.compact" && wire.RunID == "" && wire.Draft == nil &&
			(!wire.SideEffectUncertain || wire.State == "unknown_outcome")
	} else {
		draftMatched := wire.Draft != nil && wire.Draft.ID == operationID && strings.TrimSpace(wire.Draft.Turn) != ""
		draftOnly := wire.RunID == "" && wire.Disposition == "draft_only" && wire.State == "draft_consumed" && draftMatched
		draftRestored := wire.RunID == "" && wire.Disposition == "restored" && wire.State == "draft_restored" && draftMatched &&
			wire.RestoredDraftRevision != nil && *wire.RestoredDraftRevision > 0
		hasRun := valid && strings.TrimSpace(wire.RunID) != ""
		if !operationMatched && hasRun && draftMatched {
			operationMatched = true
		}
		valid = (wire.OperationKind == "" || wire.OperationKind == "chat.send") &&
			(!wire.SideEffectUncertain || wire.State == "unknown_outcome") &&
			(hasRun || draftOnly || draftRestored)
	}
	wire.SideEffectUncertain = wire.State == "unknown_outcome"
	if !valid || wire.WorkspaceID != workspaceID || strings.TrimSpace(wire.OperationID) == "" ||
		strings.TrimSpace(wire.OperationID) != wire.OperationID ||
		!operationMatched || (runID != "" && wire.RunID != runID) || wire.Confirmed == nil || *wire.Confirmed {
		return zero, errors.New("invalid original admission receipt")
	}
	return wire.V1AdmissionReceipt, nil
}

// ReviewCompaction appends an audit fact to the original unknown admission.
// Return only the public disposition. Neither summary nor review text is printed.
func (c *V1HostClient) ReviewCompaction(ctx context.Context, workspace, operation, audit, reason, principal string) (V1AdmissionReceipt, error) {
	var zero V1AdmissionReceipt
	for _, id := range []string{workspace, operation, audit, principal} {
		if id == "" || strings.TrimSpace(id) != id {
			return zero, errors.New("invalid compaction review identity")
		}
	}
	if strings.TrimSpace(reason) == "" || len(reason) > 4096 || len(audit) > 128 {
		return zero, errors.New("invalid compaction audit")
	}
	body := map[string]string{"workspace_id": workspace, "operation_kind": "chat.compact", "operation_id": operation, "audit_id": audit, "reason": reason}
	var wire struct {
		V1AdmissionReceipt
		Dispatched *bool `json:"re_dispatched"`
		Result     struct {
			Review struct {
				ID         string `json:"audit_id"`
				Actor      string `json:"actor"`
				Reason     string `json:"reason"`
				Dispatched *bool  `json:"re_dispatched"`
			} `json:"manual_review"`
		} `json:"result"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/workspace/v1/chat/admissions/reconcile", true, body, &wire); err != nil {
		return zero, err
	}
	review := wire.Result.Review
	if wire.WorkspaceID != workspace || wire.OperationKind != "chat.compact" || wire.OperationID != operation || wire.RunID != "" ||
		wire.State != "unknown_outcome" || !wire.SideEffectUncertain || wire.Dispatched == nil || *wire.Dispatched ||
		review.ID != audit || review.Actor != principal || review.Reason != reason || review.Dispatched == nil || *review.Dispatched {
		return zero, errors.New("unconfirmed compaction review")
	}
	wire.Disposition = "reviewed"
	return wire.V1AdmissionReceipt, nil
}
