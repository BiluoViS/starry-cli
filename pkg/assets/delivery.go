package assets

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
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
