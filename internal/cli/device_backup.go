package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"

	"github.com/allenvissong-source/starry-cli/internal/editionbackup"
	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

func verifyBackup(ctx context.Context, args []string, out, stderr io.Writer) int {
	f := flag.NewFlagSet("backup-verify", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	id := f.String("edition", "", "")
	src := f.String("input", "", "")
	if f.Parse(args) != nil || f.NArg() != 0 || !filepath.IsAbs(*src) || !plainPath(*src) {
		return report(stderr, errors.New("offline verification requires an expected edition and absolute non-symlink archive"))
	}
	r, size, e := openBackup(*src)
	if e != nil {
		return report(stderr, e)
	}
	defer r.Close()
	summary, e := editionbackup.Verify(ctx, r, size, *id)
	if e != nil {
		return report(stderr, e)
	}
	return reportDeviceJSON(out, stderr, struct {
		Status string `json:"status"`
		editionbackup.Summary
		ArchiveBytes        int64 `json:"archive_bytes"`
		ContentBytes        int64 `json:"content_bytes"`
		OfflineBlobMaxBytes int64 `json:"offline_blob_max_bytes"`
		OfflineZIPMaxBytes  int64 `json:"offline_archive_max_bytes"`
		HostRequestMaxBytes int64 `json:"host_request_max_bytes"`
		HostContentMaxBytes int64 `json:"host_content_max_bytes"`
		FitsHostSizeLimits  bool  `json:"fits_host_size_limits"`
	}{
		Status:              "verified",
		Summary:             summary,
		ArchiveBytes:        size,
		ContentBytes:        summary.ContentBytes(),
		OfflineBlobMaxBytes: editionbackup.MaxDistinctBlobBytes,
		OfflineZIPMaxBytes:  editionbackup.MaxArchiveBytes,
		HostRequestMaxBytes: workspacehost.MaxEditionRepairArchiveBytes,
		HostContentMaxBytes: workspacehost.MaxEditionBackupContentBytes,
		FitsHostSizeLimits: size <= workspacehost.MaxEditionRepairArchiveBytes &&
			summary.ContentBytes() <= workspacehost.MaxEditionBackupContentBytes,
	})
}
func openBackup(path string) (*os.File, int64, error) {
	if !filepath.IsAbs(path) || !plainPath(path) {
		return nil, 0, errors.New("backup input requires a non-symlink absolute regular file")
	}
	s, e := os.Lstat(path)
	if e != nil || !s.Mode().IsRegular() {
		return nil, 0, errors.New("invalid backup input file")
	}
	r, e := os.Open(path)
	if e != nil {
		return nil, 0, errors.New("cannot open backup archive")
	}
	got, e := r.Stat()
	if e != nil || !os.SameFile(s, got) {
		r.Close()
		return nil, 0, errors.New("backup input changed")
	}
	return r, got.Size(), nil
}
func exportBackup(ctx context.Context, target, id string, open editionbackup.Open) (editionbackup.Summary, error) {
	if err := privateNewPath(target); err != nil {
		return editionbackup.Summary{}, errors.New("backup requires a new absolute path under a protected local directory")
	}
	parent := filepath.Dir(target)
	f, e := os.CreateTemp(parent, ".starry-backup-*")
	if e != nil {
		return editionbackup.Summary{}, errors.New("cannot create private backup staging file")
	}
	defer f.Close()
	name := f.Name()
	st, e := f.Stat()
	if e != nil {
		return editionbackup.Summary{}, errors.New("cannot inspect backup staging file")
	}
	defer func() {
		if cur, err := os.Lstat(name); err == nil && os.SameFile(cur, st) && filepath.Dir(name) == parent {
			_ = os.Remove(name)
		}
	}()
	s, e := editionbackup.WriteStream(ctx, f, id, open)
	if e != nil {
		// Close before the deferred removal: Windows cannot delete an open file.
		_ = f.Close()
		return editionbackup.Summary{}, e
	}
	if e = f.Sync(); e != nil {
		_ = f.Close()
		return editionbackup.Summary{}, errors.New("cannot sync complete backup")
	}
	if e = f.Close(); e != nil {
		return editionbackup.Summary{}, errors.New("cannot close complete backup")
	}
	if e = ctx.Err(); e != nil {
		return editionbackup.Summary{}, e
	}
	current, statErr := os.Lstat(name)
	if statErr != nil || !os.SameFile(current, st) || !plainPath(parent) {
		return editionbackup.Summary{}, errors.New("backup staging file changed before publication")
	}
	if e = os.Link(name, target); e != nil {
		return editionbackup.Summary{}, errors.New("cannot publish backup without overwriting; destination must be new and support hard links")
	}
	if e = syncProgramDirectory(parent); e != nil {
		return editionbackup.Summary{}, errors.New("complete backup published but directory sync failed")
	}
	return s, nil
}
func writeBackupSummary(out, stderr io.Writer, status string, s editionbackup.Summary) int {
	if e := json.NewEncoder(out).Encode(struct {
		Status string `json:"status"`
		editionbackup.Summary
	}{status, s}); e != nil {
		return report(stderr, errors.New("cannot write backup summary"))
	}
	return 0
}
