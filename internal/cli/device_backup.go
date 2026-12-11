package cli

import (
	"context"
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
	if f.Parse(args) != nil || f.NArg() != 0 {
		return report(stderr, errors.New("offline verification accepts only --edition and --input"))
	}
	if !validDigest(*id) {
		return report(stderr, errors.New("backup requires --edition with the expected SHA-256 edition ID"))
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
	return reportDeviceJSON(out, stderr, backupReceipt("verified", summary, size))
}

type backupResult struct {
	Status string `json:"status"`
	editionbackup.Summary
	ArchiveBytes        int64 `json:"archive_bytes"`
	ContentBytes        int64 `json:"content_bytes"`
	OfflineBlobMaxBytes int64 `json:"offline_blob_max_bytes"`
	OfflineZIPMaxBytes  int64 `json:"offline_archive_max_bytes"`
	HostRequestMaxBytes int64 `json:"host_request_max_bytes"`
	HostContentMaxBytes int64 `json:"host_content_max_bytes"`
	FitsHostSizeLimits  bool  `json:"fits_host_size_limits"`
}

func backupReceipt(status string, summary editionbackup.Summary, size int64) backupResult {
	return backupResult{
		Status:              status,
		Summary:             summary,
		ArchiveBytes:        size,
		ContentBytes:        summary.ContentBytes(),
		OfflineBlobMaxBytes: editionbackup.MaxDistinctBlobBytes,
		OfflineZIPMaxBytes:  editionbackup.MaxArchiveBytes,
		HostRequestMaxBytes: workspacehost.MaxEditionRepairArchiveBytes,
		HostContentMaxBytes: workspacehost.MaxEditionBackupContentBytes,
		FitsHostSizeLimits: size <= workspacehost.MaxEditionRepairArchiveBytes &&
			summary.ContentBytes() <= workspacehost.MaxEditionBackupContentBytes,
	}
}

func openBackup(path string) (*os.File, int64, error) {
	if !filepath.IsAbs(path) {
		return nil, 0, errors.New("backup requires --input with an absolute archive path")
	}
	s, e := os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		return nil, 0, errors.New("backup archive specified by --input does not exist")
	}
	if e != nil || !s.Mode().IsRegular() || !plainPath(path) {
		return nil, 0, errors.New("backup input requires a readable non-symlink regular file")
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
func exportBackup(ctx context.Context, target, id string, open editionbackup.Open) (backupResult, error) {
	if err := privateNewPath(target); err != nil {
		return backupResult{}, errors.New("backup requires a new absolute path under a protected local directory")
	}
	parent := filepath.Dir(target)
	f, e := os.CreateTemp(parent, ".starry-backup-*")
	if e != nil {
		return backupResult{}, errors.New("cannot create private backup staging file")
	}
	defer f.Close()
	name := f.Name()
	st, e := f.Stat()
	if e != nil {
		return backupResult{}, errors.New("cannot inspect backup staging file")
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
		return backupResult{}, e
	}
	if e = f.Sync(); e != nil {
		_ = f.Close()
		return backupResult{}, errors.New("cannot sync complete backup")
	}
	if e = f.Close(); e != nil {
		return backupResult{}, errors.New("cannot close complete backup")
	}
	if e = ctx.Err(); e != nil {
		return backupResult{}, e
	}
	current, statErr := os.Lstat(name)
	if statErr != nil || !os.SameFile(current, st) || !plainPath(parent) {
		return backupResult{}, errors.New("backup staging file changed before publication")
	}
	if e = os.Link(name, target); e != nil {
		return backupResult{}, errors.New("cannot publish backup without overwriting; destination must be new and support hard links")
	}
	removeErr := os.Remove(name)
	if e = syncProgramDirectory(parent); e != nil {
		return backupResult{}, errors.New("complete backup published but directory sync failed")
	}
	if removeErr != nil {
		return backupResult{}, errors.New("complete backup published but staging cleanup failed")
	}
	return backupReceipt("exported", s, current.Size()), nil
}
