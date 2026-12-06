package workspacehost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
)

// Restore admits verified archive content as a new personal edition. Original
// source declarations do not establish cloud ownership or delivery authority.
func (c *Client) Restore(ctx context.Context, grant, source, operation string, archive io.Reader, size int64) (LocalEdition, error) {
	if !validSecret(grant) || !digest.MatchString(source) || !intentKey.MatchString(operation) ||
		size < 22 || size > MaxEditionRepairArchiveBytes || archive == nil {
		return LocalEdition{}, errors.New("restore requires local write authorization, an expected edition and a stable operation")
	}
	snapshot, release, err := verifiedHostBackup(ctx, archive, size, source)
	if err != nil {
		return LocalEdition{}, err
	}
	defer release()
	session, err := c.authorized(ctx, grant, "session", "application/json", 16<<10)
	if err != nil {
		return LocalEdition{}, err
	}
	var user struct {
		Scopes []string `json:"scopes"`
	}
	if json.Unmarshal(session, &user) != nil || !slices.Contains(user.Scopes, "read") || !slices.Contains(user.Scopes, "write") {
		return LocalEdition{}, errors.New("restore requires a local read/write grant")
	}
	raw, err := c.requestBody(ctx, "POST", "library/editions/"+source+"/restore", grant,
		io.NewSectionReader(snapshot, 0, size), "application/zip", size, "application/json", 16<<10, operation)
	if err != nil {
		return LocalEdition{}, err
	}
	var result LocalEdition
	if json.Unmarshal(raw, &result) != nil || !digest.MatchString(result.ID) ||
		result.ID == source || result.Status != "ready" || result.Origin != "local" {
		return LocalEdition{}, errors.New("Host did not confirm restored personal content; preserve the original operation")
	}
	return result, nil
}
