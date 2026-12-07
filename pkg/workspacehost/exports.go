package workspacehost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

func (c *Client) BeginExport(ctx context.Context, grant, edition string) (string, error) {
	if !digest.MatchString(edition) || !validSecret(grant) {
		return "", errors.New("explicit edition read authorization required")
	}
	if err := c.Identify(ctx); err != nil {
		return "", err
	}
	raw, err := c.request(ctx, "POST", "library/editions/"+edition+"/exports", grant, strings.NewReader("{}"), "application/json", maxJSON)
	if err != nil {
		return "", err
	}
	var result struct {
		Edition string `json:"edition_id"`
		ID      string `json:"export_id"`
		Expires int64  `json:"expires_at"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Edition != edition || !digest.MatchString(result.ID) || result.Expires <= 0 {
		return "", errors.New("invalid export retention receipt")
	}
	return result.ID, nil
}

func (c *Client) EndExport(ctx context.Context, grant, edition, export string) error {
	if !digest.MatchString(edition) || !digest.MatchString(export) || !validSecret(grant) {
		return errors.New("invalid export release")
	}
	if err := c.Identify(ctx); err != nil {
		return err
	}
	raw, err := c.request(ctx, "POST", "library/editions/"+edition+"/export-release", grant, strings.NewReader(`{"export_id":"`+export+`"}`), "application/json", maxJSON)
	if err != nil {
		return err
	}
	var result struct {
		Released bool `json:"released"`
	}
	if json.Unmarshal(raw, &result) != nil || !result.Released {
		return errors.New("export release not confirmed")
	}
	return nil
}
