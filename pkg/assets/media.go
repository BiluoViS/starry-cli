package assets

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/allenvissong-source/starry-cli/pkg/transport"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
)

// File size is charged by the authoritative plan; no legacy 128-MiB cap.
var MediaHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

type MediaInput struct {
	SHA256     string              `json:"sha256" jsonschema:"Bare lowercase SHA256, never a local path"`
	MediaType  string              `json:"mediaType"`
	ByteSize   int64               `json:"byteSize"`
	RequestKey string              `json:"requestKey" jsonschema:"Stable task and registration mutation intent"`
	TaskID     string              `json:"taskId,omitempty" jsonschema:"Opaque Files upload task ID"`
	Receipt    string              `json:"receipt,omitempty" jsonschema:"Signed receipt from Files object or seal response"`
	Purpose    string              `json:"purpose,omitempty" jsonschema:"put-object, put-part, seal"`
	Part       *transport.FilePart `json:"part,omitempty"`
}

func validMedia(in MediaInput) bool {
	return MediaHash.MatchString(in.SHA256) && in.ByteSize > 0 && in.ByteSize <= 9007199254740991 && slices.Contains([]string{"image/png", "image/jpeg", "image/gif", "image/webp"}, in.MediaType) && publicationIntent.MatchString(in.RequestKey)
}
func mediaFile(in MediaInput) transport.FileDescriptor {
	return transport.FileDescriptor{ResourceID: in.SHA256, Revision: in.SHA256, SHA256: in.SHA256, Bytes: in.ByteSize, MediaType: in.MediaType}
}
func mediaBinding(in MediaInput) transport.FileBinding {
	return transport.FileBinding{Kind: "attachment", TargetID: in.SHA256, Revision: in.SHA256}
}
func Media(ctx context.Context, client *transport.Client, token, name string, raw json.RawMessage) (map[string]any, error) {
	return media(ctx, client, token, name, raw, nil)
}
func media(ctx context.Context, client *transport.Client, token, name string, raw json.RawMessage, beforeRegistration func(string) error) (map[string]any, error) {
	var in MediaInput
	if transport.DecodeInput(raw, &in) != nil || !validMedia(in) {
		return nil, errors.New("invalid media handle")
	}
	file := mediaFile(in)
	if name == "assets_get_upload" {
		return transport.ReadingObjectResult(client.Request(ctx, "GET", "/api/v1/authoring/cas/assets?"+url.Values{"requestKey": {in.RequestKey}, "sha256": {in.SHA256}}.Encode(), token, nil))
	}
	if name == "assets_prepare_upload" {
		if in.TaskID != "" || in.Part != nil || in.Receipt != "" || in.Purpose != "" {
			return nil, errors.New("prepare requires immutable media intent only")
		}
		plan, e := client.CreateFileTask(ctx, token, in.RequestKey, file, mediaBinding(in))
		if e != nil {
			return nil, e
		}
		return map[string]any{"data": plan}, nil
	}
	if in.TaskID == "" {
		return nil, errors.New("upload taskId required")
	}
	if _, err := client.VerifyFilesIdentity(ctx, token); err != nil {
		return nil, err
	}
	status, e := client.FileTaskStatus(ctx, token, in.TaskID)
	if e != nil {
		return nil, e
	}
	if status.File != file {
		return nil, errors.New("upload task does not match media")
	}
	switch name {
	case "assets_upload_status":
		return map[string]any{"data": status}, nil
	case "assets_cancel_upload":
		if e := client.CancelFileTask(ctx, token, in.TaskID); e != nil {
			return nil, e
		}
		return map[string]any{"data": map[string]any{"state": "cancelled", "taskId": in.TaskID}}, nil
	case "assets_upload_grant":
		method := "PUT"
		if in.Purpose == "seal" {
			method = "POST"
		}
		grant, e := client.TaskGrant(ctx, token, in.TaskID, in.Purpose, method, in.Part)
		if e != nil {
			return nil, e
		}
		return map[string]any{"data": map[string]any{"grant": grant.Grant, "target": grant.Target, "filesBase": client.FilesBase(), "method": method}}, nil
	case "assets_finalize_upload":
		if in.Receipt != "" && status.State != "available" {
			status, e = client.ConfirmFileTask(ctx, token, in.TaskID, in.Receipt)
			if e != nil {
				return nil, e
			}
		}
		if status.File != file {
			return nil, errors.New("confirmed media does not match")
		}
		if status.State != "available" {
			return map[string]any{"data": status}, nil
		}
		return registerMedia(ctx, client, token, in, beforeRegistration)
	default:
		return nil, errors.New("unknown media operation")
	}
}
func registerMedia(ctx context.Context, client *transport.Client, token string, in MediaInput, beforeRegistration func(string) error) (map[string]any, error) {
	if beforeRegistration != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := beforeRegistration(in.SHA256); err != nil {
			return nil, err
		}
	}
	result, err := transport.WriteResult(client.Do(ctx, "POST", "/api/v1/authoring/cas/assets", token, in.RequestKey, map[string]any{"sha256": in.SHA256, "media_type": in.MediaType, "byte_size": in.ByteSize, "client_mutation_id": in.RequestKey}))
	if err != nil {
		return nil, err
	}
	data, ok := result["data"].(map[string]any)
	id, _ := data["asset_id"].(string)
	if !ok || !UUID.MatchString(id) || data["sha256"] != in.SHA256 {
		return nil, transport.NewAPIError(503, "outcome_unknown")
	}
	return result, nil
}

type DownloadInput struct {
	Source    string `json:"source"`
	Type      string `json:"type"`
	ID        string `json:"id,omitempty"`
	MediaRole string `json:"mediaRole,omitempty"`
	Owner     string `json:"owner,omitempty"`
	Slug      string `json:"slug,omitempty"`
	Revision  string `json:"revision,omitempty"`
	FileRefID string `json:"fileRefId,omitempty"`
	Output    string `json:"output"`
}

func Download(ctx context.Context, client *transport.Client, token string, in DownloadInput) (map[string]any, error) {
	if (in.Type != "character" && in.Type != "worldbook") || in.Output == "" {
		return nil, errors.New("invalid media download")
	}
	var ref transport.FileReference
	if in.Source == "workspace" {
		if !UUID.MatchString(in.ID) || !slices.Contains([]string{"avatar", "cover", "illustration", "background"}, in.MediaRole) || in.Owner != "" || in.Slug != "" || in.Revision != "" || in.FileRefID != "" {
			return nil, errors.New("workspace download needs id and role")
		}
		raw, e := client.Request(ctx, "GET", "/api/v1/reading/catalog/"+in.Type+"s/"+in.ID+"/media/"+in.MediaRole, token, nil)
		if e != nil {
			return nil, e
		}
		var target struct {
			Role      string                  `json:"role"`
			AssetID   string                  `json:"assetId"`
			Reference transport.FileReference `json:"reference"`
		}
		if json.Unmarshal(raw, &target) != nil || target.Role != in.MediaRole || !UUID.MatchString(target.AssetID) {
			return nil, errors.New("invalid media reference")
		}
		ref = target.Reference
	} else if in.Source == "published" {
		if in.ID != "" || in.MediaRole != "" || !UUID.MatchString(in.FileRefID) || !UUID.MatchString(in.Revision) || !transport.ValidUserID(in.Owner) || !slugID.MatchString(in.Slug) {
			return nil, errors.New("published download needs fixed revision and fileRefId")
		}
		base := "/api/v1/reading/assets/" + in.Type + "/" + url.PathEscape(in.Owner) + "/" + url.PathEscape(in.Slug) + "/media/" + in.FileRefID
		raw, e := client.Request(ctx, "GET", base+"?revision="+in.Revision, token, nil)
		if e != nil {
			return nil, e
		}
		var target struct {
			FileRefID    string                  `json:"fileRefId"`
			MediaAssetID string                  `json:"mediaAssetId"`
			Reference    transport.FileReference `json:"reference"`
		}
		if json.Unmarshal(raw, &target) != nil || target.FileRefID != in.FileRefID || !UUID.MatchString(target.MediaAssetID) {
			return nil, errors.New("invalid fixed media reference")
		}
		ref = target.Reference
	} else {
		return nil, errors.New("invalid download source")
	}
	if err := client.DownloadReference(ctx, token, ref, in.Output); err != nil {
		return nil, err
	}
	return map[string]any{"data": map[string]any{"output": in.Output, "sha256": ref.File.SHA256, "state": "downloaded"}}, nil
}
func UploadFile(ctx context.Context, client *transport.Client, token, path, key string) (map[string]any, error) {
	return UploadFileWithRegistration(ctx, client, token, path, key, nil)
}
func UploadFileWithRegistration(ctx context.Context, client *transport.Client, token, path, key string, beforeRegistration func(string) error) (map[string]any, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, errors.New("cannot open media file")
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() < 1 {
		return nil, errors.New("media must be regular file")
	}
	header := make([]byte, 512)
	n, _ := io.ReadFull(f, header)
	hash := sha256.New()
	size, e := io.Copy(hash, io.NewSectionReader(f, 0, info.Size()))
	if e != nil || size != info.Size() {
		return nil, errors.New("media file changed")
	}
	in := MediaInput{SHA256: hex.EncodeToString(hash.Sum(nil)), MediaType: http.DetectContentType(header[:n]), ByteSize: size, RequestKey: key}
	if !validMedia(in) {
		return nil, errors.New("unsupported media type or intent key")
	}
	status, e := client.UploadFileV1(ctx, token, key, mediaFile(in), mediaBinding(in), f)
	if e != nil {
		return nil, e
	}
	if status.State != "available" || status.File != mediaFile(in) {
		return nil, errors.New("media not available")
	}
	return registerMedia(ctx, client, token, in, beforeRegistration)
}
