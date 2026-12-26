package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/allenvissong-source/starry-cli/pkg/community"
)

type Config struct {
	BackendURL     string
	ExchangeSecret string
	AllowedOrigins []string
	HTTPClient     *http.Client
	PublicWebURL   string
	FilesBase      string
	MediaBase      string
	Environment    string
	DeploymentID   string
	DataRealmID    string
	EntranceID     string
	OAuthIssuer    string
	ResourceURL    string
}

type backend struct {
	*community.Client
	secret   string
	issuer   string
	resource string
}

func newBackend(cfg Config) (*backend, error) {
	if len(cfg.ExchangeSecret) < 32 {
		return nil, errors.New("exchange secret must contain at least 32 characters")
	}
	client, err := community.NewClient(community.Config{BackendURL: cfg.BackendURL, HTTPClient: cfg.HTTPClient,
		PublicWebURL: cfg.PublicWebURL, FilesBase: cfg.FilesBase, MediaBase: cfg.MediaBase, Environment: cfg.Environment, DeploymentID: cfg.DeploymentID, DataRealmID: cfg.DataRealmID, EntranceID: cfg.EntranceID})
	if err != nil {
		return nil, err
	}
	if (cfg.OAuthIssuer != "" || cfg.ResourceURL != "") &&
		(cfg.OAuthIssuer != client.BackendURL() || !community.ValidResourceURL(cfg.ResourceURL)) {
		return nil, errors.New("OAuth requires backend issuer and exact public resource URL")
	}
	return &backend{Client: client, secret: cfg.ExchangeSecret, issuer: cfg.OAuthIssuer, resource: cfg.ResourceURL}, nil
}

func (b *backend) authenticate(ctx context.Context, credential string) (community.ExchangeResult, error) {
	if strings.HasPrefix(credential, "stai_") && len(credential) <= 128 {
		return b.exchange(ctx, credential)
	}
	if b.issuer == "" {
		return community.ExchangeResult{}, &community.APIError{Status: 401, Code: "integration.unauthorized"}
	}
	return b.VerifyAccess(ctx, credential, b.issuer, b.resource)
}

func (b *backend) exchange(ctx context.Context, key string) (community.ExchangeResult, error) {
	return b.ExchangeForGateway(ctx, key, b.secret)
}
