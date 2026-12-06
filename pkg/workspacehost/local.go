package workspacehost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
)

// Registration is stored only in the client's protected local credential file.
// It is independent of a cloud account and of the Host's current address.
type Registration struct {
	ClientID   string   `json:"client_id"`
	Credential string   `json:"credential,omitempty"`
	Grant      string   `json:"grant"`
	Scopes     []string `json:"scopes"`
}

// ReaderInvitation is one-use local pairing material; keep the ticket private.
type ReaderInvitation struct {
	Connection struct {
		Origin           string `json:"origin"`
		WorkspaceID      string `json:"workspaceId"`
		InstanceID       string `json:"instanceId"`
		ComponentsDigest string `json:"componentsDigest"`
		WorkspaceRoot    string `json:"workspaceRoot"`
	} `json:"connection"`
	Ticket string `json:"ticket"`
}

func (i ReaderInvitation) Config() Config {
	c := i.Connection
	return Config{Origin: c.Origin, WorkspaceID: c.WorkspaceID, InstanceID: c.InstanceID, ComponentsDigest: c.ComponentsDigest}
}

// IssueReaderInvitation requires an existing local administrator grant. The
// Host issues an edition-only ticket and never passes administrator authority on.
func (c *Client) IssueReaderInvitation(ctx context.Context, grant string) (ReaderInvitation, error) {
	var invitation ReaderInvitation
	if !validSecret(grant) {
		return invitation, errors.New("an explicit administrator grant is required")
	}
	if err := c.Identify(ctx); err != nil {
		return invitation, err
	}
	raw, err := c.request(ctx, "POST", "pair/device-reader", grant, strings.NewReader("{}"), "application/json", 16<<10)
	if err != nil {
		return invitation, err
	}
	if transport.DecodeInput(raw, &invitation) != nil || !validSecret(invitation.Ticket) ||
		invitation.Config() != (Config{Origin: c.origin, WorkspaceID: c.cfg.WorkspaceID,
			InstanceID: c.cfg.InstanceID, ComponentsDigest: c.cfg.ComponentsDigest}) || invitation.Connection.WorkspaceRoot == "" {
		return ReaderInvitation{}, errors.New("Host returned an invalid or mismatched reader invitation")
	}
	return invitation, nil
}

func (c *Client) PairLocal(ctx context.Context, ticket string, editionsOnly bool) (Registration, error) {
	if !validSecret(ticket) {
		return Registration{}, errors.New("invalid local pairing ticket")
	}
	input := map[string]string{"ticket": ticket, "workspace_id": c.cfg.WorkspaceID, "instance_id": c.cfg.InstanceID}
	if editionsOnly {
		input["scope"] = "editionRead"
	}
	out, err := c.registration(ctx, "pair", input)
	if err == nil && (!validSecret(out.Credential) || (editionsOnly && !editionScopes(out.Scopes))) {
		err = errors.New("local registration did not preserve the requested scope")
	}
	return out, err
}

func editionScopes(scopes []string) bool {
	return len(scopes) == 1 && scopes[0] == "editionRead"
}

func (c *Client) RenewLocal(ctx context.Context, held Registration) (Registration, error) {
	if !validSecret(held.ClientID) || !validSecret(held.Credential) || len(held.Scopes) == 0 {
		return Registration{}, errors.New("private local registration required")
	}
	out, err := c.registration(ctx, "renew", map[string]string{
		"client_id": held.ClientID, "credential": held.Credential,
		"workspace_id": c.cfg.WorkspaceID, "instance_id": c.cfg.InstanceID,
	})
	if err == nil {
		old, current := map[string]bool{}, map[string]bool{}
		for _, scope := range held.Scopes {
			old[scope] = true
		}
		for _, scope := range out.Scopes {
			current[scope] = true
		}
		if held.ClientID != out.ClientID || len(old) != len(current) {
			err = errors.New("local renewal changed client or scope")
		}
		for scope := range current {
			if !old[scope] {
				err = errors.New("local renewal changed scope")
			}
		}
		out.Credential = held.Credential
	}
	return out, err
}

func (c *Client) registration(ctx context.Context, action string, input map[string]string) (Registration, error) {
	var out Registration
	if err := c.Identify(ctx); err != nil {
		return out, err
	}
	body, err := json.Marshal(input)
	if err != nil {
		return out, err
	}
	raw, err := c.request(ctx, "POST", "local-clients/"+action, "", strings.NewReader(string(body)), "application/json", maxJSON)
	if err != nil {
		return out, err
	}
	if _, err = c.verify(raw); err != nil {
		return out, err
	}
	if json.Unmarshal(raw, &out) != nil || !validSecret(out.ClientID) || !validSecret(out.Grant) ||
		len(out.Scopes) == 0 || len(out.Scopes) > 3 {
		return Registration{}, errors.New("invalid local registration response")
	}
	seen := map[string]bool{}
	for _, scope := range out.Scopes {
		if seen[scope] || (scope != "read" && scope != "write" && scope != "administer" && scope != "editionRead") {
			return Registration{}, errors.New("invalid local registration scopes")
		}
		seen[scope] = true
	}
	if seen["editionRead"] && !editionScopes(out.Scopes) {
		return Registration{}, errors.New("edition-only access cannot contain management scopes")
	}
	return out, nil
}

func (c *Client) Stop(ctx context.Context, grant string) error {
	if err := c.control(ctx, grant, "service/stop", map[string]string{}, "status", "draining"); err != nil {
		return err
	}
	return nil
}

func (c *Client) RevokeLocal(ctx context.Context, grant, clientID string) error {
	if !validSecret(clientID) {
		return errors.New("local client ID required")
	}
	return c.control(ctx, grant, "local-clients/revoke", map[string]string{"client_id": clientID}, "revoked", true)
}

// SetLocalReferenceAuthority lets the Host owner separately authorize a local
// edition reader to maintain only its own references. Disabling preserves pins.
func (c *Client) SetLocalReferenceAuthority(ctx context.Context, grant, clientID string, enabled bool) error {
	if !validSecret(clientID) {
		return errors.New("local client ID required")
	}
	return c.control(ctx, grant, "local-clients/reference-authority",
		map[string]any{"client_id": clientID, "enabled": enabled}, "enabled", enabled)
}

func (c *Client) control(ctx context.Context, grant, route string, input any, key string, expected any) error {
	if !validSecret(grant) {
		return errors.New("explicit management grant required")
	}
	if err := c.Identify(ctx); err != nil {
		return err
	}
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	raw, err := c.request(ctx, "POST", route, grant, strings.NewReader(string(body)), "application/json", maxJSON)
	if err != nil {
		return err
	}
	var result map[string]any
	if json.Unmarshal(raw, &result) != nil || result[key] != expected {
		return errors.New("Host did not confirm the management operation")
	}
	return nil
}

// VerifyProcess binds public discovery to the currently responding process.
func (c *Client) VerifyProcess(ctx context.Context, pid int, generation string) error {
	raw, err := c.request(ctx, "GET", "identity", "", nil, "application/json", maxJSON)
	if err != nil {
		return err
	}
	if _, err = c.verify(raw); err != nil {
		return err
	}
	var process struct {
		PID        int    `json:"service_pid"`
		Generation string `json:"generation"`
	}
	if json.Unmarshal(raw, &process) != nil || process.PID != pid || generation == "" || process.Generation != generation {
		return &transport.APIError{Status: 409, Code: "host_process_mismatch", Message: "Host process generation does not match discovery"}
	}
	return nil
}
