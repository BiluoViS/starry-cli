package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const ProductionBackendURL = "https://api.dustarry.com/api/"
const ProductionPublicWebURL = "https://dustarry.com/"
const ProductionFilesBase = "https://files.dustarry.com/"
const ProductionMediaBase = "https://media.dustarry.com/"

type Config struct {
	BackendURL   string
	HTTPClient   *http.Client
	PublicWebURL string
	FilesBase    string
	MediaBase    string
	Environment  string
	DeploymentID string
	DataRealmID  string
	EntranceID   string
}
type Client struct {
	base                                     string
	client                                   *http.Client
	publicWeb                                string
	apiBase, filesBase, mediaBase            string
	environment, deployment, realm, entrance string
}

func (b *Client) BackendURL() string       { return b.base }
func (b *Client) HTTPClient() *http.Client { return b.client }
func (b *Client) PublicWebURL() string     { return b.publicWeb }
func (b *Client) FilesBase() string        { return b.filesBase }
func (b *Client) APIBase() string          { return b.apiBase }

type Response struct {
	Data   json.RawMessage
	Status int
	Header http.Header
}
type APIError struct {
	Status            int    `json:"-"`
	Code              string `json:"code"`
	Message           string `json:"message"`
	Retryable         bool   `json:"retryable"`
	RetryAfterSeconds *int   `json:"retryAfterSeconds"`
}

func (e *APIError) Error() string { return e.Code }

func NewAPIError(status int, code string) *APIError {
	return &APIError{Status: status, Code: code, Message: code, Retryable: retryableStatus(status)}
}

func retryableStatus(status int) bool {
	return status == 429 || status >= 500
}

type loopbackGuard struct{ next http.RoundTripper }

func (g loopbackGuard) RoundTrip(req *http.Request) (*http.Response, error) {
	h := req.URL.Hostname()
	if h != "127.0.0.1" && h != "localhost" && h != "::1" {
		return nil, errors.New("test transport refused non-loopback request")
	}
	return g.next.RoundTrip(req)
}
func parseBase(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("service Base required")
	}
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || strings.ContainsAny(raw, "\\\r\n\t ") || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))) {
		return "", errors.New("invalid service Base")
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if segment == "." || segment == ".." {
			return "", errors.New("invalid Base path")
		}
	}
	if strings.Contains(strings.Trim(u.Path, "/"), "//") {
		return "", errors.New("invalid Base path")
	}
	return strings.TrimRight(raw, "/") + "/", nil
}
func NewClient(cfg Config) (*Client, error) {
	if cfg.BackendURL == "" {
		return nil, errors.New("backend Base required")
	}
	api, e := parseBase(cfg.BackendURL)
	if e != nil {
		return nil, e
	}
	if !strings.HasSuffix(api, "/api/") { // old SDK callers supply origin only; API routes remain prefixed.
		u, _ := url.Parse(api)
		if u.Path != "/" {
			return nil, errors.New("API Base must end /api/")
		}
		api += "api/"
	}
	root := strings.TrimSuffix(api, "/api/")
	officialDomain := ""
	switch api {
	case "https://api.dustarry.com/api/":
		officialDomain = "dustarry.com"
	case "https://api.dustarry.cn/api/":
		officialDomain = "dustarry.cn"
	}
	if officialDomain == "" {
		u, _ := url.Parse(api)
		h := strings.ToLower(u.Hostname())
		if h == "dustarry.com" || h == "dustarry.cn" || strings.HasSuffix(h, ".dustarry.com") || strings.HasSuffix(h, ".dustarry.cn") {
			return nil, errors.New("official API configuration must use exact official API Base")
		}
	}
	if officialDomain != "" {
		region := "global"
		if officialDomain == "dustarry.cn" {
			region = "cn"
		}
		expectedFiles := "https://files." + officialDomain + "/"
		expectedMedia := "https://media." + officialDomain + "/"
		expectedWeb := "https://" + officialDomain + "/"
		if (cfg.FilesBase != "" && strings.TrimRight(cfg.FilesBase, "/")+"/" != expectedFiles) || (cfg.MediaBase != "" && strings.TrimRight(cfg.MediaBase, "/")+"/" != expectedMedia) || (cfg.PublicWebURL != "" && strings.TrimRight(cfg.PublicWebURL, "/")+"/" != expectedWeb) || (cfg.Environment != "" && cfg.Environment != "production") || (cfg.DeploymentID != "" && cfg.DeploymentID != "production:official") || (cfg.DataRealmID != "" && cfg.DataRealmID != "shared") || (cfg.EntranceID != "" && cfg.EntranceID != region) {
			return nil, errors.New("official service configuration mismatch")
		}
		cfg.FilesBase, cfg.MediaBase, cfg.PublicWebURL = expectedFiles, expectedMedia, expectedWeb
		cfg.Environment, cfg.DeploymentID, cfg.DataRealmID, cfg.EntranceID = "production", "production:official", "shared", region
	} else if cfg.FilesBase != "" {
		if cfg.Environment == "" || cfg.Environment == "production" && cfg.DeploymentID == "production:official" || !strings.HasPrefix(cfg.DeploymentID, cfg.Environment+":") || !fileID.MatchString(cfg.DeploymentID) || !fileID.MatchString(cfg.DataRealmID) || cfg.EntranceID != "custom" || cfg.MediaBase == "" || cfg.PublicWebURL == "" {
			return nil, errors.New("explicit custom deployment and all four service bases are required")
		}
		if cfg.Environment != "production" && cfg.Environment != "development" && cfg.Environment != "test" {
			return nil, errors.New("invalid deployment environment")
		}
	}
	for _, f := range []*string{&cfg.FilesBase, &cfg.MediaBase, &cfg.PublicWebURL} {
		if *f != "" {
			base, err := parseBase(*f)
			if err != nil {
				return nil, err
			}
			if officialDomain == "" {
				u, _ := url.Parse(base)
				h := strings.ToLower(u.Hostname())
				if h == "dustarry.com" || h == "dustarry.cn" || strings.HasSuffix(h, ".dustarry.com") || strings.HasSuffix(h, ".dustarry.cn") {
					return nil, errors.New("non-official deployment cannot use official service")
				}
			}
			*f = base
		}
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	copyClient := *client
	if os.Getenv("STARRY_CLI_TEST_LOOPBACK_ONLY") == "1" {
		rt := copyClient.Transport
		if rt == nil {
			rt = http.DefaultTransport
		}
		copyClient.Transport = loopbackGuard{rt}
	}
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: root, apiBase: api, client: &copyClient, publicWeb: strings.TrimRight(cfg.PublicWebURL, "/"), filesBase: cfg.FilesBase, mediaBase: cfg.MediaBase, environment: cfg.Environment, deployment: cfg.DeploymentID, realm: cfg.DataRealmID, entrance: cfg.EntranceID}, nil
}
func (b *Client) Request(ctx context.Context, method, path, token string, body any) (json.RawMessage, error) {
	return b.RequestWithKey(ctx, method, path, token, "", body)
}

func (b *Client) RequestRaw(ctx context.Context, method, path, token string, body any) (json.RawMessage, error) {
	result, err := b.DoRaw(ctx, method, path, token, "", body)
	return result.Data, err
}

func (b *Client) RequestWithKey(ctx context.Context, method, path, token, requestKey string, body any) (json.RawMessage, error) {
	result, err := b.Do(ctx, method, path, token, requestKey, body)
	return result.Data, err
}

// Do preserves status and headers while enforcing the common JSON boundary.
func (b *Client) Do(ctx context.Context, method, path, token, requestKey string, body any) (Response, error) {
	req, err := b.buildRequest(ctx, method, path, token, requestKey, body)
	if err != nil {
		return Response{}, err
	}
	return b.send(req)
}

// DoRaw executes a request against endpoints (such as deliveryv2 /api/v1/inbox*)
// that return a raw JSON payload directly without the {success, data} envelope.
func (b *Client) DoRaw(ctx context.Context, method, path, token, requestKey string, body any) (Response, error) {
	req, err := b.buildRequest(ctx, method, path, token, requestKey, body)
	if err != nil {
		return Response{}, err
	}
	return b.sendRaw(req)
}

func (b *Client) buildRequest(ctx context.Context, method, path, token, requestKey string, body any) (*http.Request, error) {
	parsed, parseErr := url.Parse(path)
	if !strings.HasPrefix(path, "/api/v1/") && path != "/internal/v1/integration-token/exchange" {
		return nil, errors.New("invalid API path")
	}
	if parseErr != nil || parsed.IsAbs() || parsed.Host != "" || parsed.Fragment != "" ||
		strings.ContainsAny(path, "\r\n\\") {
		return nil, errors.New("invalid API path")
	}
	for _, segment := range strings.Split(parsed.Path, "/") {
		if segment == "." || segment == ".." {
			return nil, errors.New("invalid API path")
		}
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		if len(data) > RequestBodyLimit(method, path) {
			return nil, NewAPIError(400, "request_too_large")
		}
		reader = bytes.NewReader(data)
	}
	target := b.base + path
	if strings.HasPrefix(path, "/api/v1/") {
		target = b.apiBase + strings.TrimPrefix(path, "/api/")
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	// net/http otherwise replays bodies carrying Idempotency-Key on a broken
	// reused connection. An uncertain write must be queried by its caller.
	if method != http.MethodGet && method != http.MethodHead {
		req.GetBody = nil
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if method == http.MethodGet {
		switch parsed.Path {
		case "/api/v1/reading/assets", "/api/v1/community/posts", "/api/v1/community/search":
			req.Header.Set("X-Starry-Read-Protocol", "1")
		}
	}
	if requestKey != "" {
		req.Header.Set("Idempotency-Key", requestKey)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func RequestBodyLimit(method, path string) int {
	if method == http.MethodPost {
		switch path {
		case "/api/v1/authoring/catalog/skill.create", "/api/v1/authoring/catalog/skill.update",
			"/api/v1/authoring/catalog/skill_binding.create", "/api/v1/authoring/catalog/skill_binding.update",
			"/api/v1/authoring/catalog/skill_binding.apply":
			return 4 << 20
		}
	}
	return 64 << 10
}

func (b *Client) send(req *http.Request) (Response, error) {
	resp, err := b.client.Do(req)
	if err != nil {
		if contextErr := req.Context().Err(); contextErr != nil {
			return Response{}, contextErr
		}
		return Response{}, NewAPIError(503, "upstream_unavailable")
	}
	defer resp.Body.Close()
	result := Response{Status: resp.StatusCode, Header: resp.Header.Clone()}
	if resp.StatusCode == http.StatusNoContent && req.Method != http.MethodGet {
		return result, nil
	}
	var envelope struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
		Error   *struct {
			Code              string `json:"code"`
			Message           string `json:"message"`
			Retryable         *bool  `json:"retryable"`
			RetryAfterSeconds *int   `json:"retryAfterSeconds"`
		} `json:"error"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20+1))
	if err != nil {
		if contextErr := req.Context().Err(); contextErr != nil {
			return Response{}, contextErr
		}
	}
	if len(data) > 4<<20 {
		return Response{}, NewAPIError(resp.StatusCode, "response_too_large")
	}
	if err != nil || json.Unmarshal(data, &envelope) != nil {
		return Response{}, NewAPIError(503, "upstream_unavailable")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !envelope.Success {
		code := "upstream_unavailable"
		message := code
		retryable := retryableStatus(resp.StatusCode)
		var retryAfter *int
		if envelope.Error != nil {
			if envelope.Error.Code != "" {
				code = envelope.Error.Code
			}
			if envelope.Error.Message != "" {
				message = envelope.Error.Message
			}
			if envelope.Error.Retryable != nil {
				retryable = *envelope.Error.Retryable
			}
			retryAfter = envelope.Error.RetryAfterSeconds
		}
		return result, &APIError{Status: resp.StatusCode, Code: code, Message: message, Retryable: retryable, RetryAfterSeconds: retryAfter}
	}
	result.Data = envelope.Data
	return result, nil
}

func (b *Client) sendRaw(req *http.Request) (Response, error) {
	resp, err := b.client.Do(req)
	if err != nil {
		if contextErr := req.Context().Err(); contextErr != nil {
			return Response{}, contextErr
		}
		return Response{}, NewAPIError(503, "upstream_unavailable")
	}
	defer resp.Body.Close()
	result := Response{Status: resp.StatusCode, Header: resp.Header.Clone()}
	if resp.StatusCode == http.StatusNoContent && req.Method != http.MethodGet {
		return result, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20+1))
	if err != nil {
		if contextErr := req.Context().Err(); contextErr != nil {
			return Response{}, contextErr
		}
		return Response{}, NewAPIError(503, "upstream_unavailable")
	}
	if len(data) > 4<<20 {
		return Response{}, NewAPIError(resp.StatusCode, "response_too_large")
	}
	trimmed := bytes.TrimSpace(data)
	if !json.Valid(trimmed) {
		return Response{}, NewAPIError(503, "upstream_unavailable")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		code := "upstream_unavailable"
		message := code
		retryable := retryableStatus(resp.StatusCode)
		var retryAfter *int
		var errEnvelope struct {
			Error json.RawMessage `json:"error"`
			Code  string          `json:"code"`
		}
		if json.Unmarshal(trimmed, &errEnvelope) == nil {
			if errEnvelope.Code != "" {
				code = errEnvelope.Code
				message = errEnvelope.Code
			}
			if len(errEnvelope.Error) > 0 {
				var errStr string
				var errObj struct {
					Code              string `json:"code"`
					Message           string `json:"message"`
					Retryable         *bool  `json:"retryable"`
					RetryAfterSeconds *int   `json:"retryAfterSeconds"`
				}
				if json.Unmarshal(errEnvelope.Error, &errStr) == nil && errStr != "" {
					code = errStr
					message = errStr
				} else if json.Unmarshal(errEnvelope.Error, &errObj) == nil {
					if errObj.Code != "" {
						code = errObj.Code
					}
					if errObj.Message != "" {
						message = errObj.Message
					}
					if errObj.Retryable != nil {
						retryable = *errObj.Retryable
					}
					retryAfter = errObj.RetryAfterSeconds
				}
			}
		}
		return result, &APIError{Status: resp.StatusCode, Code: code, Message: message, Retryable: retryable, RetryAfterSeconds: retryAfter}
	}
	result.Data = json.RawMessage(trimmed)
	return result, nil
}
