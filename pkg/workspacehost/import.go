package workspacehost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

// ImportDraftLimit is the local Host's per-file maximum, not a cloud limit.
const ImportDraftLimit = 64 << 20
const ingressVersion = 1

// DraftTarget is the exact device library revision shown before confirmation.
// It is not a session, and a refreshed capability cannot silently replace it.
type DraftTarget struct {
	Version     int    `json:"file_ingress"`
	WorkspaceID string `json:"workspace_id"`
	DeviceID    string `json:"device_id"`
	Generation  int64  `json:"generation"`
	LibraryKey  string `json:"library_key"`
	Revision    int64  `json:"target_revision"`
}

type DraftIntent struct {
	Target                              DraftTarget
	Type, Format, OperationID, SHA256   string
	Size                                int64
	Confirmed, ImportEmbeddedWorldbooks bool
}

func (in DraftIntent) purpose() string {
	if in.ImportEmbeddedWorldbooks && in.Type != "character" {
		return ""
	}
	switch in.Type {
	case "character":
		if slices.Contains([]string{"json", "png", "charx", "starry"}, in.Format) {
			return "characterImport"
		}
	case "worldbook":
		if in.Format == "json" {
			return "worldbookImport"
		}
	case "skill":
		if slices.Contains([]string{"md", "zip", "starry"}, in.Format) {
			return "skillImport"
		}
	case "collection":
		if in.Format == "starry" {
			return "collectionImport"
		}
	}
	return ""
}

func (c *Client) validDraft(grant string, in DraftIntent) bool {
	t := in.Target
	return validSecret(grant) && t.Version == ingressVersion && t.LibraryKey == "local" &&
		t.DeviceID == c.cfg.InstanceID && t.WorkspaceID == c.cfg.WorkspaceID && t.Generation > 0 && t.Revision >= 0 &&
		intentKey.MatchString(in.OperationID) && digest.MatchString(in.SHA256) &&
		in.Size > 0 && in.Size <= ImportDraftLimit && in.purpose() != ""
}

type DraftReceipt struct {
	ID       string `json:"id"`
	Type     string `json:"resource_type"`
	Uploaded bool   `json:"uploaded_to_official"`
}

type DraftReadback struct {
	State       string        `json:"state"`
	OperationID string        `json:"operation_id"`
	Result      *DraftReceipt `json:"result,omitempty"`
}

type DraftCapabilities struct {
	DraftTarget
	MaxItemBytes int64    `json:"max_item_bytes"`
	Purposes     []string `json:"purposes"`
}

func fileIngressVersionRequired() error {
	return &transport.APIError{
		Status:  http.StatusPreconditionFailed,
		Code:    "file_ingress_v1_required",
		Message: "Upgrade or select a matching Workspace Host with File Ingress V1 before importing. No file was transferred.",
	}
}

func (c *Client) DraftImportTarget(ctx context.Context, grant string) (DraftCapabilities, error) {
	if !validSecret(grant) {
		return DraftCapabilities{}, errors.New("device library requires a valid local writer grant")
	}
	raw, e := c.authorized(ctx, grant, "file-ingress/capabilities", "application/json", 16<<10)
	if e != nil {
		// Only this missing route on the selected Host is a version hint.
		// Auth, identity and transport errors must retain their original meaning.
		var api *transport.APIError
		if errors.As(e, &api) && api.Status == http.StatusNotFound && api.Code == "not_found" {
			return DraftCapabilities{}, fileIngressVersionRequired()
		}
		return DraftCapabilities{}, e
	}
	var wire struct {
		DraftTarget
		Revision *int64   `json:"library_revision"`
		Max      int64    `json:"max_item_bytes"`
		Purposes []string `json:"purposes"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return DraftCapabilities{}, errors.New("invalid file-ingress capability response")
	}
	if wire.Version != ingressVersion {
		return DraftCapabilities{}, fileIngressVersionRequired()
	}
	if wire.DeviceID != c.cfg.InstanceID ||
		wire.WorkspaceID != c.cfg.WorkspaceID || wire.Generation <= 0 || wire.LibraryKey != "local" ||
		wire.Revision == nil || *wire.Revision < 0 || wire.Max < 1 || wire.Max > ImportDraftLimit {
		return DraftCapabilities{}, errors.New("matching file-ingress v1 local library capability not available")
	}
	supported := []string{}
	for _, purpose := range []string{"characterImport", "worldbookImport", "skillImport", "collectionImport"} {
		if slices.Contains(wire.Purposes, purpose) {
			supported = append(supported, purpose)
		}
	}
	if len(supported) == 0 {
		return DraftCapabilities{}, errors.New("device grant does not authorize library import")
	}
	t := wire.DraftTarget
	t.Revision = *wire.Revision
	return DraftCapabilities{t, wire.Max, supported}, nil
}

type draftOperation struct {
	DraftTarget
	OperationID string `json:"operation_id"`
}

type draftStage struct {
	draftOperation
	Item    string `json:"item_id"`
	Digest  string `json:"digest"`
	Size    int64  `json:"size"`
	Purpose string `json:"purpose"`
}

type draftWireSelection struct {
	Type     string `json:"resource_type"`
	Format   string `json:"format"`
	Embedded *bool  `json:"import_embedded_worldbooks"`
	Digest   string `json:"digest"`
	Size     int64  `json:"size"`
}

func (c *Client) fileIngressJSON(ctx context.Context, grant, action string, input any) ([]byte, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return nil, errors.New("cannot encode file ingress request")
	}
	return c.request(ctx, http.MethodPost, "file-ingress/"+action, grant, bytes.NewReader(body), "application/json", 32<<10)
}

func (c *Client) validateDraftReadback(raw []byte, in DraftIntent) (DraftReadback, error) {
	var v struct {
		draftOperation
		Revision  *int64              `json:"target_revision"`
		Scope     string              `json:"scope"`
		State     string              `json:"state"`
		Uploaded  *bool               `json:"uploaded_to_official"`
		Selection *draftWireSelection `json:"selection"`
		Result    *struct {
			ID       string `json:"id"`
			Type     string `json:"resource_type"`
			Uploaded *bool  `json:"uploaded_to_official"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &v) != nil || v.Scope != "device_library_draft" || v.Uploaded == nil || *v.Uploaded ||
		v.Revision == nil || v.OperationID != in.OperationID {
		return DraftReadback{}, errors.New("untrusted or incomplete draft operation receipt")
	}
	t := v.DraftTarget
	t.Revision = *v.Revision
	if t != in.Target {
		return DraftReadback{}, errors.New("receipt does not belong to the selected device and original library revision")
	}
	view := DraftReadback{State: v.State, OperationID: in.OperationID}
	if v.State == "not_recorded" && v.Selection == nil && v.Result == nil {
		return view, nil
	}
	s := v.Selection
	if s == nil || s.Embedded == nil || *s.Embedded != in.ImportEmbeddedWorldbooks || s.Type != in.Type ||
		s.Format != in.Format || s.Digest != in.SHA256 || s.Size != in.Size {
		return DraftReadback{}, errors.New("receipt does not match the original file digest, type or options")
	}
	switch v.State {
	case "claimed":
		r := v.Result
		if r != nil && r.Uploaded != nil && !*r.Uploaded && r.Type == in.Type && intentKey.MatchString(r.ID) {
			view.Result = &DraftReceipt{r.ID, r.Type, false}
			return view, nil
		}
	case "unknown", "rejected_before_start", "cancelled_before_start":
		if v.Result == nil {
			return view, nil
		}
	}
	return DraftReadback{}, errors.New("invalid device library operation state")
}

// ImportDraftStatus reads the original operation only. In particular it does
// not replace the old library revision with capabilities from a newer draft.
func (c *Client) ImportDraftStatus(ctx context.Context, grant string, in DraftIntent) (DraftReadback, error) {
	if !c.validDraft(grant, in) {
		return DraftReadback{}, errors.New("invalid original device import selection")
	}
	if err := c.Identify(ctx); err != nil {
		return DraftReadback{}, err
	}
	return c.importDraftStatus(ctx, grant, in)
}
func (c *Client) importDraftStatus(ctx context.Context, grant string, in DraftIntent) (DraftReadback, error) {
	raw, e := c.fileIngressJSON(ctx, grant, "import-status", draftOperation{in.Target, in.OperationID})
	if e != nil {
		return DraftReadback{}, e
	}
	return c.validateDraftReadback(raw, in)
}

func spoolImport(ctx context.Context, in DraftIntent, source io.Reader) (*os.File, error) {
	// The OS-private, non-persistent spool keeps even a 64 MiB selection out of
	// the Go heap. The confirmed digest is authoritative, not a path or filename.
	f, err := createPrivateDeviceSnapshot(".starry-device-import-")
	if err != nil {
		return nil, errors.New("cannot create private import spool")
	}
	good := false
	defer func() {
		if !good {
			f.Close()
		}
	}()
	hash := sha256.New()
	r := checkedSource{ctx, source}
	n, err := io.CopyBuffer(io.MultiWriter(f, hash), io.LimitReader(r, in.Size), make([]byte, 32<<10))
	if err != nil || n != in.Size {
		return nil, errors.New("cannot read the confirmed file size")
	}
	extra, err := io.Copy(io.Discard, io.LimitReader(r, 1))
	if err != nil || extra != 0 || hex.EncodeToString(hash.Sum(nil)) != in.SHA256 {
		return nil, errors.New("file bytes changed after preview; review before sending")
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return nil, errors.New("cannot open verified spool for upload")
	}
	good = true
	return f, nil
}

func (c *Client) stageRequest(ctx context.Context, grant string, f *os.File, size int64, meta string) ([]byte, error) {
	// Pass a reader rather than the *os.File Closer so this scope owns cleanup.
	r, e := c.openRequestBodySelected(ctx, http.MethodPut, "file-ingress/stage", grant, io.LimitReader(f, size),
		"application/octet-stream", size, "application/json", 16<<10, meta)
	if e != nil {
		return nil, e
	}
	defer r.Close()
	raw, e := io.ReadAll(io.LimitReader(r, (16<<10)+1))
	if e != nil || len(raw) > 16<<10 {
		return nil, errIncompleteHostResponse
	}
	return raw, nil
}

func stageLookup(raw []byte) (string, error) {
	var v struct {
		Staged *bool  `json:"staged"`
		Lease  string `json:"lease_id"`
	}
	if json.Unmarshal(raw, &v) != nil || v.Staged == nil || (*v.Staged && !intentKey.MatchString(v.Lease)) ||
		(!*v.Staged && v.Lease != "") {
		return "", errors.New("invalid staging status; retain the original operation")
	}
	return v.Lease, nil
}
func (c *Client) stageStatus(ctx context.Context, grant string, s draftStage) (string, error) {
	raw, e := c.fileIngressJSON(ctx, grant, "staging-status", s)
	if e != nil {
		return "", e
	}
	return stageLookup(raw)
}

func stageLease(raw []byte, in DraftIntent) (string, error) {
	var v struct {
		Lease      string `json:"lease_id"`
		Digest     string `json:"digest"`
		Size       int64  `json:"size"`
		Device     string `json:"device_id"`
		Generation *int64 `json:"generation"`
		Uploaded   *bool  `json:"uploaded_to_official"`
	}
	if json.Unmarshal(raw, &v) != nil || !intentKey.MatchString(v.Lease) || v.Digest != in.SHA256 ||
		v.Size != in.Size || v.Device != in.Target.DeviceID || v.Generation == nil ||
		*v.Generation != in.Target.Generation || v.Uploaded == nil || *v.Uploaded {
		return "", errors.New("untrusted staging receipt")
	}
	return v.Lease, nil
}

// Only ambiguous response loss can trigger automatic same-operation readback.
// A returned authorization/protocol/component error is not normalized away.
func recoverableIngressReply(err error) bool {
	if errors.Is(err, errIncompleteHostResponse) {
		return true
	}
	var api *transport.APIError
	return errors.As(err, &api) && api.Status >= 500
}
func (c *Client) releaseUnclaimedStage(ctx context.Context, grant string, s draftStage, lease string) {
	if ctx.Err() != nil {
		return
	}
	input := struct {
		draftStage
		Lease string `json:"lease_id"`
	}{s, lease}
	_, _ = c.fileIngressJSON(ctx, grant, "release", input)
}

func draftIncomplete(state string) error {
	switch state {
	case "rejected_before_start":
		return errors.New("original device import was rejected; correct the cause and explicitly review a new operation")
	case "cancelled_before_start":
		return errors.New("original device import was cancelled before it started; do not resend this operation; explicitly review a new operation")
	default:
		return errors.New("device import outcome unknown; run device import-status with the exact original selection before retrying")
	}
}

// ImportDraft never sends bytes before local confirmation and exact Host
// authorization. It commits no account or official media. Claim is attempted
// once; response loss uses only a readback on the same original operation.
func (c *Client) ImportDraft(ctx context.Context, grant string, in DraftIntent, source io.Reader, size int64) (DraftReceipt, error) {
	if !in.Confirmed || !c.validDraft(grant, in) || source == nil || size != in.Size {
		return DraftReceipt{}, errors.New("explicit confirmation and the exact original device, library, type, options, size and SHA-256 are required")
	}
	if err := ctx.Err(); err != nil {
		return DraftReceipt{}, err
	}
	cap, e := c.DraftImportTarget(ctx, grant)
	if e != nil {
		return DraftReceipt{}, e
	}
	// A restarted Host may return the original receipt via import-status,
	// but a write command must never accept an obsolete confirmation.
	if cap.Generation != in.Target.Generation || cap.LibraryKey != in.Target.LibraryKey {
		return DraftReceipt{}, errors.New("device generation or library changed; use import-status to inspect the original receipt")
	}
	previous, e := c.ImportDraftStatus(ctx, grant, in)
	if e != nil {
		return DraftReceipt{}, e
	}
	if previous.Result != nil {
		return *previous.Result, nil
	}
	if previous.State != "not_recorded" {
		return DraftReceipt{}, draftIncomplete(previous.State)
	}
	if cap.DraftTarget != in.Target || in.Size > cap.MaxItemBytes || !slices.Contains(cap.Purposes, in.purpose()) {
		return DraftReceipt{}, errors.New("the selected device library or its revision changed; review and confirm again")
	}
	s := draftStage{draftOperation{in.Target, in.OperationID}, "file", in.SHA256, in.Size, in.purpose()}
	lease, e := c.stageStatus(ctx, grant, s)
	if e != nil {
		return DraftReceipt{}, e
	}
	if lease == "" {
		spool, e := spoolImport(ctx, in, source)
		if e != nil {
			return DraftReceipt{}, e
		}
		defer spool.Close()
		meta, e := json.Marshal(s)
		if e != nil {
			return DraftReceipt{}, e
		}
		r, e := c.stageRequest(ctx, grant, spool, in.Size, base64.RawURLEncoding.EncodeToString(meta))
		if e == nil {
			lease, e = stageLease(r, in)
			if e != nil {
				return DraftReceipt{}, e
			}
		} else {
			if !recoverableIngressReply(e) {
				return DraftReceipt{}, e
			}
			// It may already be stored. Ask using the exact same stage selection;
			// do not automatically retransmit the stream.
			lease, e = c.stageStatus(ctx, grant, s)
			if e != nil || lease == "" {
				return DraftReceipt{}, draftIncomplete("unknown")
			}
		}
	}
	claim := struct {
		draftStage
		Lease     string `json:"lease_id"`
		Type      string `json:"resource_type"`
		Format    string `json:"format"`
		Embedded  bool   `json:"import_embedded_worldbooks"`
		Confirmed bool   `json:"confirmed"`
	}{s, lease, in.Type, in.Format, in.ImportEmbeddedWorldbooks, true}
	raw, e := c.fileIngressJSON(ctx, grant, "claim-import", claim)
	if e == nil {
		v, e := c.validateDraftReadback(raw, in)
		if e != nil {
			return DraftReceipt{}, e
		}
		if v.Result != nil {
			return *v.Result, nil
		}
		if v.State == "rejected_before_start" {
			c.releaseUnclaimedStage(ctx, grant, s, lease)
			return DraftReceipt{}, draftIncomplete(v.State)
		}
		if v.State == "cancelled_before_start" {
			return DraftReceipt{}, draftIncomplete(v.State)
		}
	}
	if e != nil && !recoverableIngressReply(e) {
		return DraftReceipt{}, e
	}
	v, statusErr := c.importDraftStatus(ctx, grant, in)
	if statusErr == nil && v.Result != nil {
		return *v.Result, nil
	}
	if statusErr == nil && v.State == "rejected_before_start" {
		c.releaseUnclaimedStage(ctx, grant, s, lease)
		return DraftReceipt{}, draftIncomplete(v.State)
	}
	if statusErr == nil && v.State == "cancelled_before_start" {
		return DraftReceipt{}, draftIncomplete(v.State)
	}
	return DraftReceipt{}, draftIncomplete("unknown")
}
