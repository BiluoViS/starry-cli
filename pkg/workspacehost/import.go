package workspacehost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
)

// ImportDraftLimit is the Workspace Host's staging limit, not a cloud upload limit.
const ImportDraftLimit = 64 << 20

type DraftIntent struct {
	Type, Format, OperationID string
	ImportEmbeddedWorldbooks  bool
}

func (in DraftIntent) valid() bool {
	if !intentKey.MatchString(in.OperationID) || (in.ImportEmbeddedWorldbooks && in.Type != "character") {
		return false
	}
	switch in.Type {
	case "character":
		return slices.Contains([]string{"json", "png", "charx", "starry"}, in.Format)
	case "worldbook":
		return in.Format == "json"
	case "skill":
		return slices.Contains([]string{"md", "zip", "starry"}, in.Format)
	case "collection":
		return in.Format == "starry"
	}
	return false
}

type DraftReceipt struct {
	ID       string `json:"id"`
	Type     string `json:"resource_type"`
	Uploaded bool   `json:"uploaded_to_official"`
}

// ImportDraft uses only the selected device's staged attachment and local authoring
// routes. The Host's format codec is authoritative for the actual package contents.
func (c *Client) ImportDraft(ctx context.Context, grant string, in DraftIntent, source io.Reader, size int64) (DraftReceipt, error) {
	if !validSecret(grant) || !in.valid() || source == nil || size < 1 || size > ImportDraftLimit {
		return DraftReceipt{}, errors.New("invalid local draft type, format, operation key, input size or grant")
	}
	if err := ctx.Err(); err != nil {
		return DraftReceipt{}, err
	}
	// An immutable copy binds both the upload and receipt to exactly the selected bytes.
	b := make([]byte, int(size))
	r := checkedSource{ctx, io.LimitReader(source, size+1)}
	if _, err := io.ReadFull(r, b); err != nil {
		return DraftReceipt{}, errors.New("cannot read complete draft input")
	}
	if n, err := io.Copy(io.Discard, r); n != 0 || err != nil {
		return DraftReceipt{}, errors.New("draft input changed size")
	}
	hash := sha256.Sum256(b)
	attachment := hex.EncodeToString(hash[:])
	raw, err := c.authorized(ctx, grant, "session", "application/json", 16<<10)
	if err != nil {
		return DraftReceipt{}, err
	}
	var session struct {
		Scopes []string `json:"scopes"`
	}
	if json.Unmarshal(raw, &session) != nil || !slices.Contains(session.Scopes, "write") {
		return DraftReceipt{}, errors.New("local draft import requires workspace write permission")
	}
	raw, err = c.requestBody(ctx, "POST", "attachments", grant, bytes.NewReader(b), "application/octet-stream", size, "application/json", 16<<10)
	if err != nil {
		return DraftReceipt{}, err
	}
	var stored struct {
		ID       string `json:"id"`
		Size     int64  `json:"size"`
		Scope    string `json:"scope"`
		Uploaded *bool  `json:"uploaded_to_official"`
	}
	if json.Unmarshal(raw, &stored) != nil || stored.ID != attachment || stored.Size != size || stored.Scope != "device_only" || stored.Uploaded == nil || *stored.Uploaded {
		return DraftReceipt{}, errors.New("Host did not confirm the selected device-only attachment")
	}
	intent := struct {
		Type       string `json:"resource_type"`
		Format     string `json:"format"`
		Attachment string `json:"attachment_id"`
		Embedded   bool   `json:"import_embedded_worldbooks"`
		Operation  string `json:"operation_id"`
	}{in.Type, in.Format, attachment, in.ImportEmbeddedWorldbooks, in.OperationID}
	body, err := json.Marshal(intent)
	if err != nil {
		return DraftReceipt{}, errors.New("cannot encode local draft intent")
	}
	raw, err = c.request(ctx, "POST", "library/import", grant, bytes.NewReader(body), "application/json", 128<<10)
	if err != nil {
		return DraftReceipt{}, err
	}
	var result struct {
		ID       string `json:"id"`
		Type     string `json:"resource_type"`
		Uploaded *bool  `json:"uploaded_to_official"`
	}
	if json.Unmarshal(raw, &result) != nil || !intentKey.MatchString(result.ID) || result.Type != in.Type || result.Uploaded == nil || *result.Uploaded {
		return DraftReceipt{}, errors.New("Host did not confirm a matching local draft; retain original operation ID and input")
	}
	return DraftReceipt{result.ID, in.Type, false}, nil
}
