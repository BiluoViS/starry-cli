package assets

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

const LocalCopyTermsVersion = "local-copy-v1"

// After DecodeInput succeeds, distinguish an omitted field from an explicit null.
func inputHasField(raw json.RawMessage, name string) bool {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for k := range fields {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

// DeliveryFactInput addresses one historical commit in the authenticated account.
type DeliveryFactInput struct {
	Type       string `json:"type" jsonschema:"character, worldbook, skill or collection; requires catalog.<type>.read"`
	RequestKey string `json:"requestKey" jsonschema:"Exact original durable acquisition request key"`
}

// DeliveryFact confirms a past account-library commit, not an installed version,
// a downloadable package, current possession or a grant to redownload.
type DeliveryFact struct {
	RequestKey        string    `json:"request_key"`
	ResourceType      string    `json:"resource_type"`
	AccountResourceID string    `json:"account_resource_id"`
	SourceRevisionID  string    `json:"source_revision_id"`
	ManifestDigest    string    `json:"delivery_manifest_digest"`
	CommittedAt       time.Time `json:"committed_at"`
}

func GetDeliveryFact(ctx context.Context, client *transport.Client, token string, in DeliveryFactInput) (DeliveryFact, error) {
	if !IsResourceType(in.Type) || !publicationIntent.MatchString(in.RequestKey) {
		return DeliveryFact{}, errors.New("invalid delivery fact address")
	}
	raw, err := client.Request(ctx, http.MethodGet, "/api/v1/reading/deliveries/"+in.Type+"/"+in.RequestKey, token, nil)
	if err != nil {
		return DeliveryFact{}, err
	}
	var fact DeliveryFact
	if json.Unmarshal(raw, &fact) != nil || fact.RequestKey != in.RequestKey || fact.ResourceType != in.Type || !UUID.MatchString(fact.AccountResourceID) || !UUID.MatchString(fact.SourceRevisionID) || !MediaHash.MatchString(fact.ManifestDigest) || fact.CommittedAt.IsZero() {
		return DeliveryFact{}, transport.NewAPIError(503, "invalid_delivery_fact")
	}
	return fact, nil
}

// HeldFileInput names an immutable member of a recipient's durable delivery.
// The local output path is never sent to any remote service or MCP tool.
type HeldFileInput struct {
	Type           string `json:"type"`
	RequestKey     string `json:"requestKey"`
	Kind           string `json:"kind"`
	Repository     string `json:"repository,omitempty"`
	Revision       string `json:"revision,omitempty"`
	AccountAssetID string `json:"accountAssetId,omitempty"`
	Digest         string `json:"digest,omitempty"`
	Output         string `json:"output"`
}

func DownloadHeldFile(ctx context.Context, client *transport.Client, token string, in HeldFileInput) (map[string]any, error) {
	if !IsResourceType(in.Type) || !publicationIntent.MatchString(in.RequestKey) || in.Output == "" {
		return nil, errors.New("invalid held file selector")
	}
	path := "/api/v1/reading/deliveries/" + in.Type + "/" + url.PathEscape(in.RequestKey)
	switch in.Kind {
	case "payload":
		if !publicationIntent.MatchString(in.Repository) || !publicationIntent.MatchString(in.Revision) || in.AccountAssetID != "" || in.Digest != "" {
			return nil, errors.New("held payload needs repository and revision")
		}
		path += "/payload/" + url.PathEscape(in.Repository) + "/" + url.PathEscape(in.Revision)
	case "media":
		if !UUID.MatchString(in.AccountAssetID) || in.Repository != "" || in.Revision != "" || in.Digest != "" {
			return nil, errors.New("held media needs accountAssetId")
		}
		path += "/media/" + in.AccountAssetID
	case "skill-member":
		if !MediaHash.MatchString(in.Digest) || in.AccountAssetID != "" || in.Repository != "" || in.Revision != "" {
			return nil, errors.New("held Skill member needs digest")
		}
		path += "/skill-files/" + in.Digest
	default:
		return nil, errors.New("invalid held file kind")
	}
	raw, err := client.Request(ctx, http.MethodGet, path, token, nil)
	if err != nil {
		return nil, err
	}
	ref, err := transport.DecodeFileReference(raw)
	if err != nil || ref.Visibility != "private" {
		return nil, errors.New("invalid held private reference")
	}
	if in.Kind == "skill-member" && (ref.File.SHA256 != in.Digest || ref.Binding.Kind != "skill-member" || ref.Binding.TargetID != in.RequestKey || ref.Binding.Revision != in.Digest) {
		return nil, errors.New("held Skill member selector mismatch")
	}
	if err = client.DownloadReference(ctx, token, ref, in.Output); err != nil {
		return nil, err
	}
	return map[string]any{"data": map[string]any{"state": "downloaded", "output": in.Output, "sha256": ref.File.SHA256}}, nil
}
