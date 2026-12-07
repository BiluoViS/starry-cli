package workspacehost

import (
	"context"
	"encoding/json"
	"errors"
)

type EditionReference struct {
	Kind         string `json:"kind"`
	EditionID    string `json:"edition_id,omitempty"`
	ClientKey    string `json:"client_key,omitempty"`
	ReferenceKey string `json:"reference_key"`
	Revision     int64  `json:"revision,omitempty"`
}

type RemovalPreview struct {
	EditionID         string             `json:"edition_id"`
	Revision          string             `json:"revision"`
	Installed         bool               `json:"installed"`
	Busy              bool               `json:"busy"`
	References        []EditionReference `json:"references"`
	PendingOperations []string           `json:"pending_operations"`
	External          string             `json:"external_references"`
}

type RemovalIntent struct {
	OperationID        string `json:"operation_id"`
	ExpectedRevision   string `json:"expected_revision"`
	ForceUnbind        bool   `json:"force_unbind"`
	AcknowledgeUnknown bool   `json:"acknowledge_external_unknown"`
}

type RemovalResult struct {
	EditionID  string             `json:"edition_id"`
	Removed    bool               `json:"removed"`
	References []EditionReference `json:"affected_references"`
	External   string             `json:"external_references"`
	Bytes      string             `json:"bytes"`
}

func (c *Client) EditionReference(ctx context.Context, grant, edition, client, reference string, release bool) (json.RawMessage, error) {
	if !digest.MatchString(edition) || !intentKey.MatchString(client) || !intentKey.MatchString(reference) {
		return nil, errors.New("explicit edition, client and reference keys required")
	}
	action := "references"
	if release {
		action = "reference-release"
	}
	raw, err := c.localMutation(ctx, grant, edition+"/"+action, map[string]string{
		"client_key": client, "reference_key": reference,
	})
	if err != nil {
		return nil, err
	}
	var result struct {
		EditionID string `json:"edition_id"`
		Released  bool   `json:"released"`
		Kind      string `json:"kind"`
		Client    string `json:"client_key"`
		Reference string `json:"reference_key"`
	}
	if json.Unmarshal(raw, &result) != nil || result.EditionID != edition ||
		(release && !result.Released) ||
		(!release && (result.Kind != "external" || result.Client != client || result.Reference != reference)) {
		return nil, errors.New("Host did not confirm the exact edition reference")
	}
	return json.RawMessage(raw), nil
}

func (c *Client) RemovalPreview(ctx context.Context, grant, edition string) (RemovalPreview, error) {
	var result RemovalPreview
	if !digest.MatchString(edition) {
		return result, errors.New("explicit edition required")
	}
	raw, err := c.authorized(ctx, grant, "library/editions/"+edition+"/removal-preview", "application/json", maxJSON)
	if err != nil {
		return result, err
	}
	if json.Unmarshal(raw, &result) != nil || result.EditionID != edition || !digest.MatchString(result.Revision) ||
		result.References == nil || result.PendingOperations == nil || result.External != "unconfirmed" {
		return RemovalPreview{}, errors.New("invalid edition removal preview")
	}
	return result, nil
}

func (c *Client) RemoveEdition(ctx context.Context, grant, edition string, intent RemovalIntent) (RemovalResult, error) {
	var result RemovalResult
	if !digest.MatchString(edition) || !digest.MatchString(intent.ExpectedRevision) || !intentKey.MatchString(intent.OperationID) {
		return result, errors.New("removal requires the exact preview and stable operation ID")
	}
	raw, err := c.localMutation(ctx, grant, edition+"/remove", intent)
	if err != nil {
		return result, err
	}
	if json.Unmarshal(raw, &result) != nil || result.EditionID != edition || !result.Removed ||
		result.References == nil || result.External != "unconfirmed" || result.Bytes != "retained_until_gc" {
		return RemovalResult{}, errors.New("Host did not confirm edition removal; preserve the original intent")
	}
	return result, nil
}
