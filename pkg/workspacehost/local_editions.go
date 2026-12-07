package workspacehost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

type FreezeIntent struct {
	OperationID string `json:"operation_id"`
	ID          string `json:"id"`
	Revision    string `json:"expected_revision"`
}

type LocalEdition struct {
	Edition
	Origin string `json:"origin"`
}

type DraftCopy struct {
	ID            string            `json:"id"`
	Mapping       map[string]string `json:"id_mapping"`
	SourceEdition string            `json:"source_edition_id"`
	Scope         string            `json:"scope"`
	Uploaded      bool              `json:"uploaded_to_official"`
}

type FixedOperation struct {
	State       string          `json:"state"`
	RequestHash string          `json:"request_hash"`
	EditionID   string          `json:"edition_id"`
	Result      json.RawMessage `json:"result,omitempty"`
	Stage       string          `json:"stage,omitempty"`
	Completed   int64           `json:"completed_bytes,omitempty"`
	Total       int64           `json:"total_bytes,omitempty"`
}

func (c *Client) localMutation(ctx context.Context, grant, action string, input any) ([]byte, error) {
	if !validSecret(grant) {
		return nil, errors.New("explicit local writer authorization required")
	}
	if err := c.Identify(ctx); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	return c.request(ctx, http.MethodPost, "library/editions/"+action, grant, strings.NewReader(string(raw)), "application/json", maxJSON)
}

func (c *Client) Freeze(ctx context.Context, grant string, input FreezeIntent) (LocalEdition, error) {
	if !intentKey.MatchString(input.OperationID) || !intentKey.MatchString(input.ID) || !digest.MatchString(input.Revision) {
		return LocalEdition{}, errors.New("freezing requires a stable operation and the exact source graph revision")
	}
	raw, err := c.localMutation(ctx, grant, "freeze", input)
	if err != nil {
		return LocalEdition{}, err
	}
	var result LocalEdition
	if json.Unmarshal(raw, &result) != nil || !digest.MatchString(result.ID) || result.Status != "ready" || result.Origin != "local" {
		return LocalEdition{}, errors.New("Host did not confirm a local fixed edition; preserve the original operation")
	}
	return result, nil
}

func (c *Client) CopyToDraft(ctx context.Context, grant, edition, operation string) (DraftCopy, error) {
	if !digest.MatchString(edition) || !intentKey.MatchString(operation) {
		return DraftCopy{}, errors.New("copying requires a fixed edition and stable operation")
	}
	raw, err := c.localMutation(ctx, grant, "copy-to-draft", map[string]string{
		"edition_id": edition, "operation_id": operation,
	})
	if err != nil {
		return DraftCopy{}, err
	}
	var result DraftCopy
	if json.Unmarshal(raw, &result) != nil || result.ID == "" || len(result.Mapping) == 0 ||
		result.SourceEdition != edition || result.Scope != "device_only" || result.Uploaded {
		return DraftCopy{}, errors.New("Host did not confirm the independent device draft")
	}
	return result, nil
}

func (c *Client) FixedOperation(ctx context.Context, grant, operation string) (FixedOperation, error) {
	if !intentKey.MatchString(operation) {
		return FixedOperation{}, errors.New("invalid fixed operation")
	}
	raw, err := c.authorized(ctx, grant, "library/editions/operations/"+url.PathEscape(operation), "application/json", maxJSON)
	if err != nil {
		return FixedOperation{}, err
	}
	var result FixedOperation
	if json.Unmarshal(raw, &result) != nil {
		return FixedOperation{}, errors.New("invalid fixed operation result")
	}
	switch result.State {
	case "not_found", "receiving", "pending", "prepared", "committed", "cancelled":
	default:
		return FixedOperation{}, errors.New("unknown fixed operation state")
	}
	return result, nil
}

func (c *Client) CancelFixedOperation(ctx context.Context, grant, operation string) (FixedOperation, error) {
	if !intentKey.MatchString(operation) || !validSecret(grant) {
		return FixedOperation{}, errors.New("explicit operation and local writer authorization required")
	}
	if err := c.Identify(ctx); err != nil {
		return FixedOperation{}, err
	}
	raw, err := c.request(ctx, http.MethodPost, "library/editions/operations/"+url.PathEscape(operation)+"/cancel",
		grant, nil, "application/json", maxJSON)
	if err != nil {
		return FixedOperation{}, err
	}
	var result FixedOperation
	if json.Unmarshal(raw, &result) != nil || (result.State != "committed" && result.State != "cancelled" && result.State != "not_found") {
		return FixedOperation{}, errors.New("Host did not confirm cancellation or the committed result")
	}
	return result, nil
}

func (c *Client) SourceGraph(ctx context.Context, grant, id string) (json.RawMessage, error) {
	if !validSecret(grant) || !intentKey.MatchString(id) {
		return nil, errors.New("explicit source graph and read authorization required")
	}
	if err := c.Identify(ctx); err != nil {
		return nil, err
	}
	body, _ := json.Marshal(map[string]string{"id": id})
	raw, err := c.request(ctx, http.MethodPost, "library/source-graph", grant,
		strings.NewReader(string(body)), "application/json", 64<<20)
	if err != nil {
		return nil, err
	}
	var header struct {
		Revision string `json:"revision"`
		Scope    string `json:"scope"`
	}
	if json.Unmarshal(raw, &header) != nil || !digest.MatchString(header.Revision) || header.Scope != "device_only" {
		return nil, errors.New("invalid local source graph revision")
	}
	return json.RawMessage(raw), nil
}
