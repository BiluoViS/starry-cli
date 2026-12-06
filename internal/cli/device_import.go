package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

func importDeviceDraft(ctx context.Context, c *workspacehost.Client, grant string, in workspacehost.DraftIntent, path string, out, stderr io.Writer) int {
	if !filepath.IsAbs(path) || !plainPath(path) {
		return report(stderr, errors.New("draft import requires an absolute non-symlink input file"))
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() < 1 || st.Size() > workspacehost.ImportDraftLimit {
		return report(stderr, errors.New("draft input must be a nonempty regular file of at most 64 MiB"))
	}
	f, err := os.Open(path)
	if err != nil {
		return report(stderr, errors.New("cannot open draft input"))
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(actual, st) || actual.Size() != st.Size() {
		return report(stderr, errors.New("draft input changed"))
	}
	result, err := c.ImportDraft(ctx, grant, in, f, actual.Size())
	if err != nil {
		return report(stderr, err)
	}
	if err = json.NewEncoder(out).Encode(result); err != nil {
		return report(stderr, errors.New("cannot write local draft receipt"))
	}
	return 0
}
