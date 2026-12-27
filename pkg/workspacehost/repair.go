package workspacehost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"

	"github.com/allenvissong-source/starry-cli/internal/editionbackup"
)

// Repair and restore share both limits with the Host's backup reader. The
// request includes ZIP headers; the content includes the manifest and blobs.
const (
	MaxEditionBackupContentBytes = 128 << 20
	MaxEditionRepairArchiveBytes = MaxEditionBackupContentBytes + (2 << 20)
)

// Repair only submits a locally verified edition backup. The Host must check
// both its existing installation and the admin grant again before committing.
func (c *Client) Repair(ctx context.Context, grant, edition, operation string, archive io.Reader, size int64) (Edition, error) {
	if !validSecret(grant) || !digest.MatchString(edition) || !intentKey.MatchString(operation) || size < 22 || size > MaxEditionRepairArchiveBytes || archive == nil {
		return Edition{}, errors.New("repair requires an administrator grant, fixed edition, stable operation and bounded personal archive")
	}
	snapshot, release, err := verifiedHostBackup(ctx, archive, size, edition)
	if err != nil {
		return Edition{}, err
	}
	defer release()
	session, err := c.authorized(ctx, grant, "session", "application/json", 16<<10)
	if err != nil {
		return Edition{}, err
	}
	var user struct {
		Scopes []string `json:"scopes"`
	}
	if json.Unmarshal(session, &user) != nil || !slices.Contains(user.Scopes, "read") || !slices.Contains(user.Scopes, "write") || !slices.Contains(user.Scopes, "administer") {
		return Edition{}, errors.New("repair requires a read/write administrator grant; edition reader grants cannot repair")
	}
	raw, err := c.requestBody(ctx, "POST", "library/editions/"+edition+"/repair", grant, io.NewSectionReader(snapshot, 0, size), "application/zip", size, "application/json", 16<<10, operation)
	if err != nil {
		return Edition{}, err
	}
	var result Edition
	if json.Unmarshal(raw, &result) != nil || result.ID != edition || result.Status != "ready" {
		return Edition{}, errors.New("Host did not confirm the requested edition is ready")
	}
	return result, nil
}

func verifiedHostBackup(ctx context.Context, archive io.Reader, size int64, edition string) (io.ReaderAt, func(), error) {
	snapshot, release, err := privateSnapshot(ctx, archive, size)
	if err != nil {
		return nil, nil, err
	}
	summary, err := editionbackup.Verify(ctx, snapshot, size, edition)
	if err == nil && summary.ContentBytes() > MaxEditionBackupContentBytes {
		err = errors.New("backup content exceeds the Host limit of 128 MiB including the manifest")
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	return snapshot, release, nil
}

type checkedSource struct {
	ctx context.Context
	r   io.Reader
}

func (s checkedSource) Read(b []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	return s.r.Read(b)
}

// The caller's path or open descriptor may be rewritten while network checks run.
// Only an unshared snapshot is verified and uploaded. Large inputs spill to
// a private file with cleanup tied to its open handle.
func privateSnapshot(ctx context.Context, source io.Reader, size int64) (io.ReaderAt, func(), error) {
	source = checkedSource{ctx, io.LimitReader(source, size+1)}
	bad := errors.New("cannot capture complete private backup snapshot")
	if size <= 8<<20 {
		b := make([]byte, int(size))
		if _, err := io.ReadFull(source, b); err != nil {
			return nil, nil, bad
		}
		if n, e := io.Copy(io.Discard, source); n != 0 || e != nil {
			return nil, nil, bad
		}
		return bytes.NewReader(b), func() {}, nil
	}
	f, err := createPrivateDeviceSnapshot(".starry-edition-archive-")
	if err != nil {
		return nil, nil, bad
	}
	n, err := io.Copy(f, source)
	if err != nil || n != size {
		f.Close()
		return nil, nil, bad
	}
	return f, func() { _ = f.Close() }, nil
}
