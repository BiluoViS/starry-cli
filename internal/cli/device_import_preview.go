package cli

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
	"io"
	"os"
	"path/filepath"
	"slices"
)

type filePreviewReceipt struct {
	Version  int    `json:"file_ingress"`
	Type     string `json:"resource_type"`
	Format   string `json:"format"`
	Bytes    int64  `json:"size"`
	Digest   string `json:"sha256"`
	Offline  bool   `json:"offline"`
	Uploaded *bool  `json:"uploaded_to_official"`
}
type formatIngressProbe func(context.Context, string, string, string, string) error

// No Workspace client (or credential reader) is constructed on this route.
// The packaged, sibling codec owns recognition. Only its bounded receipt is read.
func previewDeviceImport(ctx context.Context, args []string, out, stderr io.Writer, probe formatIngressProbe) int {
	f := flag.NewFlagSet("device preview-import", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	source := f.String("input", "", "")
	kind := f.String("type", "auto", "")
	if f.Parse(args) != nil || f.NArg() != 0 || !filepath.IsAbs(*source) || !plainPath(*source) || !slices.Contains([]string{"auto", "character", "worldbook", "skill", "collection"}, *kind) {
		return report(stderr, errors.New("preview-import requires an absolute regular input and supported type; no grant or Host option is allowed"))
	}
	st, err := os.Lstat(*source)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > workspacehost.ImportDraftLimit {
		return report(stderr, errors.New("input must be a regular file of 1 byte to 64 MiB"))
	}
	if ctx.Err() != nil {
		return report(stderr, ctx.Err())
	}
	dir, err := os.MkdirTemp("", "starry-file-ingress-preview-")
	if err != nil {
		return report(stderr, errors.New("cannot create private preview receipt"))
	}
	defer os.Remove(dir)
	dest := filepath.Join(dir, "receipt.json")
	defer os.Remove(dest)
	if err = probe(ctx, "probe-ingress", *kind, *source, dest); err != nil {
		return report(stderr, errors.New("offline format helper could not confirm the file; no device was contacted"))
	}
	rr, err := os.Open(dest)
	if err != nil {
		return report(stderr, errors.New("offline format helper did not return a receipt"))
	}
	defer rr.Close()
	raw, err := io.ReadAll(io.LimitReader(rr, 4097))
	var r filePreviewReceipt
	if err != nil || len(raw) > 4096 || json.Unmarshal(raw, &r) != nil || r.Version != 1 || r.Bytes != st.Size() || !r.Offline || r.Uploaded == nil || *r.Uploaded || !slices.Contains([]string{"character", "worldbook", "skill", "collection"}, r.Type) || (*kind != "auto" && *kind != r.Type) || !slices.Contains([]string{"starry", "png", "json", "charx", "md", "zip"}, r.Format) {
		return report(stderr, errors.New("invalid offline file intake receipt"))
	}
	digest, err := hex.DecodeString(r.Digest)
	if err != nil || len(digest) != 32 {
		return report(stderr, errors.New("invalid file digest"))
	}
	if err = json.NewEncoder(out).Encode(r); err != nil {
		return report(stderr, errors.New("cannot write preview receipt"))
	}
	return 0
}
