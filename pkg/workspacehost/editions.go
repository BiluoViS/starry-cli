// Package workspacehost uses explicit device pairing, never a cloud profile.
package workspacehost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

const basePath = "/api/workspace/v1/"
const componentHeader = "X-Starry-Workspace-Components"
const maxJSON = 2 << 20
const maxBlob = 128 << 20

var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)
var intentKey = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,127}$`)
var accountID = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

type Config struct{ Origin, WorkspaceID, InstanceID, ComponentsDigest string }
type Client struct {
	origin string
	cfg    Config
	http   *http.Client
}

func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.Origin)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Opaque != "" || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery || u.RawPath != "" || (u.Path != "" && u.Path != "/") || u.Port() == "" {
		return nil, errors.New("provide an explicit HTTP loopback Host origin with port")
	}
	if u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" {
		return nil, errors.New("device Host must use a literal loopback address")
	}
	n, err := strconv.Atoi(u.Port())
	if err != nil || n < 1 || n > 65535 {
		return nil, errors.New("invalid device Host port")
	}
	if cfg.WorkspaceID == "" || cfg.InstanceID == "" || !digest.MatchString(cfg.ComponentsDigest) {
		return nil, errors.New("expected workspace, instance and components digest are required")
	}
	transport := &http.Transport{DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext, DisableCompression: true, DisableKeepAlives: true}
	return &Client{origin: strings.TrimRight(u.String(), "/"), cfg: cfg, http: &http.Client{Transport: transport, Timeout: 90 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

type identity struct {
	Protocol    string         `json:"protocol"`
	Version     int            `json:"version"`
	WorkspaceID string         `json:"workspace_id"`
	InstanceID  string         `json:"instance_id"`
	Components  map[string]any `json:"components"`
	Grant       string         `json:"grant"`
	Scopes      []string       `json:"scopes"`
}

func (c *Client) verify(raw []byte) (identity, error) {
	var id identity
	if json.Unmarshal(raw, &id) != nil || id.Protocol != "starry-workspace" || id.Version != 1 || id.WorkspaceID != c.cfg.WorkspaceID || id.InstanceID != c.cfg.InstanceID || id.Components == nil {
		return id, errors.New("device Host identity does not match")
	}
	v, err := json.Marshal(id.Components)
	sum := sha256.Sum256(v)
	if err != nil || hex.EncodeToString(sum[:]) != c.cfg.ComponentsDigest {
		return id, errors.New("device Host components do not match")
	}
	return id, nil
}

func (c *Client) Identify(ctx context.Context) error {
	raw, err := c.request(ctx, "GET", "identity", "", nil, "application/json", maxJSON)
	if err != nil {
		return err
	}
	_, err = c.verify(raw)
	return err
}

func (c *Client) Pair(ctx context.Context, ticket string) (string, error) {
	return c.pair(ctx, ticket, false)
}

// PairEditionReader consumes only an edition invitation and rejects broader grants.
func (c *Client) PairEditionReader(ctx context.Context, ticket string) (string, error) {
	return c.pair(ctx, ticket, true)
}

func (c *Client) pair(ctx context.Context, ticket string, editionOnly bool) (string, error) {
	if !validSecret(ticket) {
		return "", errors.New("invalid pairing ticket")
	}
	if err := c.Identify(ctx); err != nil {
		return "", err
	}
	input := map[string]string{"ticket": ticket, "workspace_id": c.cfg.WorkspaceID}
	if editionOnly {
		input["scope"] = "editionRead"
	}
	req, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	raw, err := c.request(ctx, "POST", "pair", "", strings.NewReader(string(req)), "application/json", maxJSON)
	if err != nil {
		return "", err
	}
	id, err := c.verify(raw)
	if err != nil {
		return "", err
	}
	if editionOnly && (len(id.Scopes) != 1 || id.Scopes[0] != "editionRead") {
		return "", errors.New("device Host did not issue an edition-only grant")
	}
	if !validSecret(id.Grant) {
		return "", errors.New("device Host did not issue a grant")
	}
	return id.Grant, nil
}

func validSecret(s string) bool {
	return s != "" && len(s) <= 256 && strings.IndexFunc(s, func(r rune) bool { return r <= 32 || r >= 127 }) < 0
}

type Edition struct {
	ID     string `json:"edition_id"`
	Status string `json:"status"`
}
type Page struct {
	Items []EditionIndex `json:"items"`
	Next  string         `json:"next_cursor"`
}

// EditionIndex describes a committed version and its last check, not a new
// integrity scan or a promise of consumer compatibility.
type EditionIndex struct {
	ID              string `json:"edition_id"`
	Committed       bool   `json:"committed"`
	LastCheck       string `json:"last_check"`
	CheckedAt       *int64 `json:"checked_at,omitempty"`
	ResourceType    string `json:"resource_type,omitempty"`
	Title           string `json:"title,omitempty"`
	Origin          string `json:"origin,omitempty"`
	PayloadFormat   string `json:"payload_format,omitempty"`
	PayloadByteSize *int64 `json:"payload_byte_size,omitempty"`
	ByteSize        *int64 `json:"byte_size,omitempty"`
}

func (c *Client) authorized(ctx context.Context, grant, path, contentType string, limit int) ([]byte, error) {
	if !validSecret(grant) {
		return nil, errors.New("explicit device grant required")
	}
	if err := c.Identify(ctx); err != nil {
		return nil, err
	}
	return c.request(ctx, "GET", path, grant, nil, contentType, limit)
}

func (c *Client) List(ctx context.Context, grant, after string, limit int) (Page, error) {
	var out Page
	if (after != "" && !digest.MatchString(after)) || limit < 1 || limit > 50 {
		return out, errors.New("invalid edition page")
	}
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if after != "" {
		q.Set("after", after)
	}
	raw, err := c.authorized(ctx, grant, "library/editions?"+q.Encode(), "application/json", maxJSON)
	if err != nil {
		return out, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&out) != nil || out.Items == nil || len(out.Items) > limit || (out.Next != "" && !digest.MatchString(out.Next)) {
		return Page{}, errors.New("invalid edition list")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return Page{}, errors.New("invalid edition list")
	}
	previous := after
	for _, item := range out.Items {
		if !digest.MatchString(item.ID) || item.ID <= previous || !item.Committed ||
			(item.LastCheck != "ready" && item.LastCheck != "damaged" && item.LastCheck != "unknown") ||
			(item.CheckedAt != nil && *item.CheckedAt < 0) ||
			(item.PayloadByteSize != nil && (*item.PayloadByteSize < 1 || *item.PayloadByteSize > 64<<20)) ||
			(item.ByteSize != nil && (*item.ByteSize < 1 || *item.ByteSize > 128<<20)) ||
			(item.ResourceType != "" && item.ResourceType != "character" && item.ResourceType != "worldbook" &&
				item.ResourceType != "skill" && item.ResourceType != "collection" && item.ResourceType != "live2d") ||
			(item.Origin != "" && item.Origin != "local" && item.Origin != "official_delivery") ||
			(item.PayloadFormat != "" && item.PayloadFormat != "formal" && item.PayloadFormat != "durable") ||
			len([]rune(item.Title)) > 256 {
			return Page{}, errors.New("invalid installed edition")
		}
		previous = item.ID
	}
	if out.Next != "" && (len(out.Items) == 0 || out.Next != previous) {
		return Page{}, errors.New("invalid edition cursor")
	}
	return out, nil
}

// InstallIntent identifies one already-held account receipt; not a new acquisition.
// Preserve all fields, especially OperationID, when the install outcome is unknown.
type InstallIntent struct {
	OperationID  string `json:"operation_id"`
	EditionID    string `json:"edition_id"`
	ResourceType string `json:"resource_type"`
	RequestKey   string `json:"request_key"`
	AccountID    string `json:"account_id"`
	ContextID    string `json:"context_id"`
}

func (c *Client) Install(ctx context.Context, grant string, in InstallIntent) (Edition, error) {
	if !validSecret(grant) || !validSecret(in.ContextID) || !accountID.MatchString(in.AccountID) ||
		!intentKey.MatchString(in.OperationID) || !intentKey.MatchString(in.RequestKey) || !digest.MatchString(in.EditionID) {
		return Edition{}, errors.New("explicit pairing, account context, and stable held installation intent required")
	}
	switch in.ResourceType {
	case "character", "worldbook", "skill", "collection":
	default:
		return Edition{}, errors.New("invalid held delivery type")
	}
	if err := c.Identify(ctx); err != nil {
		return Edition{}, err
	}
	data, err := json.Marshal(in)
	if err != nil {
		return Edition{}, err
	}
	res, err := c.request(ctx, http.MethodPost, "library/editions/install", grant, strings.NewReader(string(data)), "application/json", maxJSON)
	if err != nil {
		return Edition{}, err
	}
	var out Edition
	if json.Unmarshal(res, &out) != nil || out.ID != in.EditionID || out.Status != "ready" {
		return Edition{}, errors.New("device Host did not confirm the same ready edition; preserve the installation intent")
	}
	return out, nil
}

func (c *Client) Read(ctx context.Context, grant, edition, hash string) ([]byte, error) {
	r, err := c.OpenRead(ctx, grant, edition, hash, "")
	if err != nil {
		return nil, err
	}
	defer r.Close()
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// OpenRead verifies a bounded stream at EOF. Callers must consume it completely
// before publishing bytes; Close releases the connection after cancellation.
func (c *Client) OpenRead(ctx context.Context, grant, edition, hash, export string) (io.ReadCloser, error) {
	if !digest.MatchString(edition) || (hash != "" && !digest.MatchString(hash)) {
		return nil, errors.New("invalid edition or blob digest")
	}
	if !validSecret(grant) || (export != "" && !digest.MatchString(export)) {
		return nil, errors.New("invalid device read authorization")
	}
	if err := c.Identify(ctx); err != nil {
		return nil, err
	}
	suffix := "/manifest"
	expected := edition
	limit := 700 << 10
	if hash != "" {
		suffix = "/blobs/" + hash
		expected = hash
		limit = maxBlob
	}
	path := "library/editions/" + edition + suffix
	if export != "" {
		path += "?export=" + export
	}
	r, err := c.openRequestBody(ctx, "GET", path, grant, nil, "application/json", -1, "application/octet-stream", limit)
	if err != nil {
		return nil, err
	}
	return &verifiedReader{body: r, digest: sha256.New(), expected: expected, remaining: int64(limit)}, nil
}

type verifiedReader struct {
	body      io.ReadCloser
	digest    hash.Hash
	expected  string
	remaining int64
}

func (r *verifiedReader) Read(b []byte) (int, error) {
	n, err := r.body.Read(b)
	r.remaining -= int64(n)
	if r.remaining < 0 {
		return 0, errors.New("device Host response too large")
	}
	r.digest.Write(b[:n])
	if err == io.EOF && hex.EncodeToString(r.digest.Sum(nil)) != r.expected {
		err = errors.New("device data digest mismatch")
	}
	return n, err
}
func (r *verifiedReader) Close() error { return r.body.Close() }

func (c *Client) request(ctx context.Context, method, path, grant string, body io.Reader, contentType string, limit int) ([]byte, error) {
	return c.requestBody(ctx, method, path, grant, body, "application/json", -1, contentType, limit)
}

var errIncompleteHostResponse = errors.New("device Host response incomplete or too large")

func (c *Client) requestBody(ctx context.Context, method, path, grant string, body io.Reader, inputType string, inputBytes int64, contentType string, limit int, operation ...string) ([]byte, error) {
	r, err := c.openRequestBody(ctx, method, path, grant, body, inputType, inputBytes, contentType, limit, operation...)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	raw, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil || len(raw) > limit {
		return nil, errIncompleteHostResponse
	}
	return raw, nil
}

func (c *Client) openRequestBody(ctx context.Context, method, path, grant string, body io.Reader, inputType string, inputBytes int64, contentType string, limit int, operation ...string) (io.ReadCloser, error) {
	return c.openRequestBodySelected(ctx, method, path, grant, body, inputType, inputBytes, contentType, limit, "", operation...)
}

func (c *Client) openRequestBodySelected(ctx context.Context, method, path, grant string, body io.Reader, inputType string, inputBytes int64, contentType string, limit int, selection string, operation ...string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.origin+basePath+path, body)
	if err != nil {
		return nil, errors.New("invalid device Host request")
	}
	req.Header.Set(componentHeader, c.cfg.ComponentsDigest)
	req.Header.Set("Accept", contentType)
	if len(operation) > 0 {
		if len(operation) != 1 || !intentKey.MatchString(operation[0]) {
			return nil, errors.New("invalid local operation ID")
		}
		req.Header.Set("X-Starry-Operation-ID", operation[0])
	}
	if selection != "" {
		req.Header.Set("X-Starry-File-Selection", selection)
	}
	if method == "POST" || method == http.MethodPut {
		req.Header.Set("Content-Type", inputType)
		if inputBytes >= 0 {
			req.ContentLength = inputBytes
		}
	}
	if grant != "" {
		req.Header.Set("Authorization", "Bearer "+grant)
	}
	res, err := c.http.Do(req)
	if err != nil {
		code := "host_unavailable"
		if method == http.MethodPost || method == http.MethodPut {
			code = "outcome_unknown"
		}
		return nil, &transport.APIError{Status: 503, Code: code, Message: "Inspect the selected Host and preserve the original operation before retrying"}
	}
	accepted := false
	defer func() {
		if !accepted {
			res.Body.Close()
		}
	}()
	if res.Header.Get(componentHeader) != c.cfg.ComponentsDigest {
		return nil, errors.New("device Host response components do not match")
	}
	if res.StatusCode != http.StatusOK {
		raw, readErr := io.ReadAll(io.LimitReader(res.Body, 4097))
		var failure struct {
			Code string `json:"error"`
		}
		code := "host_request_refused"
		if readErr == nil && len(raw) <= 4096 && json.Unmarshal(raw, &failure) == nil &&
			regexp.MustCompile(`^[a-z][a-z0-9_]{1,63}$`).MatchString(failure.Code) {
			code = failure.Code
		}
		return nil, &transport.APIError{Status: res.StatusCode, Code: code, Message: code}
	}
	received, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || received != contentType || res.ContentLength > int64(limit) {
		return nil, errors.New("invalid device Host response type or size")
	}
	accepted = true
	return res.Body, nil
}
