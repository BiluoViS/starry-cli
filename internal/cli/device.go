package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/allenvissong-source/starry-cli/pkg/transport"
	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

const deviceHelp = `Device library (no Starry cloud login):
S1 V1 active commands (supported against V1 starry-host-desktop and offline):
  device host-install --package ABS_COMPLETE_DISTRIBUTION --programs-sha256 TRUSTED_DIGEST [--program-directory ABS_PRIVATE_DIRECTORY]
  device host-start --workspace ABS_PRIVATE_DIRECTORY [--create] [--program-directory ABS_PRIVATE_DIRECTORY] [--foreground] [--port LOOPBACK_PORT] [--edition-pairing-file ABS_NEW_FILE]
  device host-start --workspace ABS_PRIVATE_DIRECTORY --programs-sha256 TRUSTED_DIGEST (CLI inside a complete distribution)
  device host-discover --workspace ABS_PRIVATE_DIRECTORY
  device host-stop --workspace ABS_PRIVATE_DIRECTORY [--credential-file ABS_ADMIN_FILE] (V1 starry-host-desktop uses verified local-connection.json)
  device host-restart --workspace ABS_PRIVATE_DIRECTORY [--credential-file ABS_ADMIN_FILE] [--program-directory ABS_PRIVATE_DIRECTORY]
  device host-upgrade --workspace ABS_PRIVATE_DIRECTORY [--credential-file ABS_ADMIN_FILE] --package ABS_COMPLETE_DISTRIBUTION --programs-sha256 TRUSTED_DIGEST [--program-directory ABS_PRIVATE_DIRECTORY]
  device host-status --origin URL --workspace ID --instance ID --components SHA256
  device diagnostics --workspace ABS_PRIVATE_DIRECTORY
  device recover-admission --workspace ABS_PRIVATE_DIRECTORY [--operation-id ID] [--run-id ID] [--workspace-id ID] (one or both original IDs)
  device recover-admission --workspace ABS_PRIVATE_DIRECTORY --operation-kind chat.compact --operation-id ID [--workspace-id ID] (lookup only)
  device reconcile-compaction --workspace ABS_PRIVATE_DIRECTORY --operation-id ID --audit-id ID --fact-summary TEXT [--workspace-id ID] (record review only)
  device reconcile-run --workspace ABS_PRIVATE_DIRECTORY --run-id ID --expected-revision N --target-status STATUS --fact-summary TEXT
  device reconcile-operation --workspace ABS_PRIVATE_DIRECTORY --authority-id ID --run-id ID --call-id ID --step-key KEY --expected-revision N --action ACTION --outcome-class CLASS --fact-summary TEXT [--unlock-conflict-lock] [--audit-id ID]
  device backup-verify --edition EXPECTED_SHA256 --input ABS_ARCHIVE (offline; no grant, install or restore)
  device preview-import --input ABS_FILE [--type character|worldbook|skill|collection] (offline; no device or credentials)

Legacy Workspace Host / S2.4-deferred commands (not supported on V1 starry-host-desktop until S2.4):
  device local-pair --workspace-root ABS_PRIVATE_DIRECTORY --ticket-file ABS_PRIVATE_TICKET --credential-file ABS_NEW_FILE [--scope editionRead]
  device local-reader-invite --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_ADMIN_FILE --output ABS_NEW_INVITATION
  device local-renew --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_PRIVATE_FILE
  device local-revoke --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_ADMIN_FILE --client-id ID
  device local-reference-authority --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_ADMIN_FILE --client-id ID --enabled=true|false
  device pair --invite-file ABS_PRIVATE_INVITE --grant-file ABS_NEW_FILE
  device pair --origin URL --workspace ID --instance ID --components SHA256 --grant-file NEW_FILE
  device list --origin URL --workspace ID --instance ID --components SHA256 [--grant-file FILE] [--after SHA256] [--limit N]
  device manifest --origin URL --workspace ID --instance ID --components SHA256 [--grant-file FILE] --edition SHA256
  device blob --origin URL --workspace ID --instance ID --components SHA256 [--grant-file FILE] --edition SHA256 --hash SHA256
  device backup-export --origin URL --workspace ID --instance ID --components SHA256 [--grant-file FILE] --edition SHA256 --output ABS_NEW_ARCHIVE
  device backup-repair --origin URL --workspace ID --instance ID --components SHA256 [--grant-file ADMIN_FILE] --edition EXPECTED_SHA256 --input ABS_ARCHIVE --operation-id ID
  device backup-restore --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_WRITER_FILE --edition EXPECTED_SHA256 --input ABS_ARCHIVE --operation-id KEY
  device import-target --origin URL --workspace ID --instance ID --components SHA256 [--grant-file WRITER_FILE]
  device import-draft [same pinned Host and writer grant] --library-key local --generation N --target-revision R --type TYPE --format FORMAT --input ABS_FILE --size BYTES --sha256 SHA256 --operation-id KEY --confirm-device-import [--include-embedded-worldbooks]
  device import-status [same pinned Host and writer grant] --library-key local --generation N --target-revision R --type TYPE --format FORMAT --size BYTES --sha256 SHA256 --operation-id KEY [--include-embedded-worldbooks]
Import requires offline preview and capability review before confirmation. Status
reads the original operation without file access or a refreshed target revision.
  device source-graph --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_READER_FILE --id RESOURCE_ID
  device freeze --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_WRITER_FILE --id RESOURCE_ID --expected-revision GRAPH_SHA256 --operation-id KEY
  device copy-to-draft --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_WRITER_FILE --edition SHA256 --operation-id KEY
  device operation --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_READER_FILE --operation-id KEY
  device operation-cancel --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_WRITER_FILE --operation-id KEY
  device reference-register --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_WRITER_FILE --edition SHA256 --client-key KEY --reference-key KEY
  device reference-release --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_WRITER_FILE --edition SHA256 --client-key KEY --reference-key KEY
  device removal-preview --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_READER_FILE --edition SHA256
  device edition-remove --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_WRITER_FILE --edition SHA256 --expected-revision PREVIEW_SHA256 --operation-id KEY [--force-unbind] [--acknowledge-external-unknown]
  device install --origin URL --workspace ID --instance ID --components SHA256 [--grant-file FILE] --edition SHA256 --type TYPE --request-key KEY --operation-id ID --account ID
Install requires a held durable receipt and the paired Host's current bound official
account context in STARRY_DEVICE_OFFICIAL_CONTEXT. It does not acquire a new copy.
After an unknown outcome, retry with the exact same operation ID and parameters.
Personal backups are unencrypted and cover the fixed graph and its media only.
Run backup-verify before repair or restore to see if the archive fits both Host
size limits: 130 MiB per request (ZIP), 128 MiB of content (manifest and blobs).
Offline verification allows up to 512 MiB of distinct blobs, plus manifest and
ZIP overhead. Passing offline verification or fitting the limits does not check
the target library, its authorization, or available space.
Restore creates local content; source declarations remain unverified.
Pair reads the private edition invitation on macOS/Linux or uses explicit identity plus STARRY_DEVICE_TICKET, and creates a new private grant file. Other actions
read that file or STARRY_DEVICE_GRANT. Manifest and blob write verified raw bytes.
Host startup shares a detached service by default. Use --foreground for diagnostics.
Installed programs default to the user's config directory/starry-workspace/programs.
Local actions may replace all explicit identity/grant options with
--workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_PRIVATE_FILE.
They verify public discovery and renew the same local registration without cloud login.
`

func runDevice(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 0 || len(args) == 1 && (args[0] == "--help" || args[0] == "help") {
		fmt.Fprint(out, deviceHelp)
		return 0
	}
	action := args[0]
	if action == "preview-import" {
		return previewDeviceImport(ctx, args[1:], out, stderr, formatHost)
	}
	if action == "backup-verify" {
		return verifyBackup(ctx, args[1:], out, stderr)
	}
	if action == "host-start" || action == "host-status" || action == "host-install" ||
		action == "host-discover" || action == "host-stop" || action == "host-restart" || action == "host-upgrade" {
		return runDeviceHost(ctx, args, out, stderr, os.Executable, detachedHost)
	}
	if action == "diagnostics" || action == "recover-admission" || action == "reconcile-compaction" || action == "reconcile-run" || action == "reconcile-operation" {
		return runDeviceV1Control(ctx, args, out, stderr)
	}
	if action == "local-reader-invite" {
		return runLocalReaderInvite(ctx, args[1:], out, stderr)
	}
	if action == "local-pair" || action == "local-renew" || action == "local-revoke" || action == "local-reference-authority" {
		return runLocalPair(ctx, args, out, stderr)
	}
	if action != "pair" && action != "list" && action != "manifest" && action != "blob" && action != "backup-export" && action != "backup-repair" && action != "backup-restore" && action != "install" && action != "import-draft" && action != "import-target" && action != "import-status" &&
		action != "source-graph" && action != "freeze" && action != "copy-to-draft" && action != "operation" && action != "operation-cancel" &&
		action != "reference-register" && action != "reference-release" && action != "removal-preview" && action != "edition-remove" {
		return report(stderr, errors.New("unknown device action"))
	}
	f := flag.NewFlagSet("device "+action, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	var cfg workspacehost.Config
	f.StringVar(&cfg.Origin, "origin", "", "")
	f.StringVar(&cfg.WorkspaceID, "workspace", "", "")
	f.StringVar(&cfg.InstanceID, "instance", "", "")
	f.StringVar(&cfg.ComponentsDigest, "components", "", "")
	file := f.String("grant-file", "", "")
	localFile := f.String("credential-file", "", "")
	localRoot := f.String("workspace-root", "", "")
	var invite string
	if action == "pair" {
		f.StringVar(&invite, "invite-file", "", "")
	}
	var edition, hash, after, backup string
	if action == "backup-repair" || action == "backup-restore" {
		f.StringVar(&backup, "input", "", "")
	}
	if action == "backup-export" {
		f.StringVar(&backup, "output", "", "")
	}
	var limit int
	var install workspacehost.InstallIntent
	var draft workspacehost.DraftIntent
	var draftInput string
	var fixed workspacehost.FreezeIntent
	var removal workspacehost.RemovalIntent
	var clientKey, referenceKey string
	if action == "reference-register" || action == "reference-release" {
		f.StringVar(&clientKey, "client-key", "", "")
		f.StringVar(&referenceKey, "reference-key", "", "")
	}
	if action == "edition-remove" {
		f.StringVar(&removal.OperationID, "operation-id", "", "")
		f.StringVar(&removal.ExpectedRevision, "expected-revision", "", "")
		f.BoolVar(&removal.ForceUnbind, "force-unbind", false, "")
		f.BoolVar(&removal.AcknowledgeUnknown, "acknowledge-external-unknown", false, "")
	}
	if action == "source-graph" || action == "freeze" {
		f.StringVar(&fixed.ID, "id", "", "")
	}
	if action == "freeze" {
		f.StringVar(&fixed.Revision, "expected-revision", "", "")
	}
	if action == "freeze" || action == "copy-to-draft" || action == "operation" || action == "operation-cancel" || action == "backup-restore" || action == "backup-repair" {
		f.StringVar(&fixed.OperationID, "operation-id", "", "")
	}
	if action == "import-draft" || action == "import-status" {
		f.StringVar(&draft.Target.LibraryKey, "library-key", "", "original device library")
		f.Int64Var(&draft.Target.Generation, "generation", -1, "original Host generation")
		f.Int64Var(&draft.Target.Revision, "target-revision", -1, "original library revision")
		f.Int64Var(&draft.Size, "size", 0, "confirmed source size")
		f.StringVar(&draft.SHA256, "sha256", "", "digest from offline preview")
		f.StringVar(&draft.Type, "type", "", "")
		f.StringVar(&draft.Format, "format", "", "")
		f.BoolVar(&draft.ImportEmbeddedWorldbooks, "include-embedded-worldbooks", false, "Explicitly include character card worldbooks")
		f.StringVar(&draft.OperationID, "operation-id", "", "")
		if action == "import-draft" {
			f.StringVar(&draftInput, "input", "", "")
			f.BoolVar(&draft.Confirmed, "confirm-device-import", false, "Confirm this exact device, library and selection; no official upload")
		}
	}
	if action == "install" {
		f.StringVar(&install.OperationID, "operation-id", "", "")
		f.StringVar(&install.RequestKey, "request-key", "", "")
		f.StringVar(&install.ResourceType, "type", "", "")
		f.StringVar(&install.AccountID, "account", "", "")
	}
	if action == "manifest" || action == "blob" || action == "backup-export" || action == "backup-repair" || action == "backup-restore" || action == "install" || action == "copy-to-draft" ||
		action == "reference-register" || action == "reference-release" || action == "removal-preview" || action == "edition-remove" {
		f.StringVar(&edition, "edition", "", "")
	}
	if action == "blob" {
		f.StringVar(&hash, "hash", "", "")
	}
	if action == "list" {
		f.StringVar(&after, "after", "", "")
		f.IntVar(&limit, "limit", 25, "")
	}
	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 {
		return report(stderr, errors.New("invalid device options; do not pass credentials as arguments"))
	}
	if action == "import-target" || action == "import-status" || action == "import-draft" {
		if *localFile != "" || *localRoot != "" {
			return report(stderr, errors.New("import requires explicit Host identity and the original writer grant; renewal is not supported"))
		}
		if action == "import-draft" && !draft.Confirmed {
			return report(stderr, errors.New("review the original device, library revision and offline preview before --confirm-device-import"))
		}
		if action != "import-target" {
			draft.Target.Version = 1
			draft.Target.WorkspaceID = cfg.WorkspaceID
			draft.Target.DeviceID = cfg.InstanceID
		}
	}
	var archive *os.File
	var archiveSize int64
	if action == "backup-repair" || action == "backup-restore" {
		var err error
		archive, archiveSize, err = openBackup(backup)
		if err != nil {
			return report(stderr, err)
		}
		defer archive.Close()
		if archiveSize > workspacehost.MaxEditionRepairArchiveBytes {
			return report(stderr, deviceFailure("backup_request_too_large", fmt.Sprintf(
				"backup archive is %d bytes and exceeds the Host request limit of 130 MiB; use device backup-verify for offline verification", archiveSize)))
		}
	}
	ticket := ""
	if action == "pair" {
		ticket = os.Getenv("STARRY_DEVICE_TICKET")
		if invite != "" {
			if cfg != (workspacehost.Config{}) || ticket != "" {
				return report(stderr, errors.New("do not mix a pairing invitation with other identity or ticket inputs"))
			}
			if err := privateNewPath(*file); err != nil {
				return report(stderr, err)
			}
			var err error
			cfg, ticket, err = readEditionInvitation(invite)
			if err != nil {
				return report(stderr, err)
			}
		}
	}
	var c *workspacehost.Client
	var err error
	localGrant := ""
	if *localFile != "" {
		if cfg != (workspacehost.Config{}) || *file != "" || action == "pair" || *localRoot == "" {
			return report(stderr, errors.New("local credentials require only the selected workspace root; do not mix explicit identities or grants"))
		}
		canonical, rootErr := canonicalWorkspaceRoot(*localRoot)
		if rootErr != nil {
			return report(stderr, rootErr)
		}
		c, localGrant, err = connectLocalCredential(ctx, canonical, *localFile)
	} else {
		if *localRoot != "" {
			return report(stderr, errors.New("workspace-root requires a private local credential file"))
		}
		c, err = workspacehost.New(cfg)
	}
	if err != nil {
		return report(stderr, err)
	}
	if action == "pair" {
		if *file == "" || ticket == "" {
			return report(stderr, errors.New("a new grant file and STARRY_DEVICE_TICKET are required"))
		}
		w, err := os.OpenFile(*file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return report(stderr, errors.New("cannot create new private grant file"))
		}
		pair := c.Pair
		if invite != "" {
			pair = c.PairEditionReader
		}
		grant, err := pair(ctx, ticket)
		if err == nil {
			if _, err = w.WriteString(grant); err != nil {
				err = errors.New("cannot write private grant")
			}
		}
		made, statErr := w.Stat()
		closeErr := w.Close()
		if err == nil && closeErr != nil {
			err = errors.New("cannot close private grant")
		}
		if err != nil {
			// Keep a possibly successful write when the close outcome is unknown,
			// but do not leave an empty grant after a rejected exchange.
			if grant == "" && statErr == nil {
				if current, currentErr := os.Lstat(*file); currentErr == nil && os.SameFile(made, current) {
					_ = os.Remove(*file)
				}
			}
			return report(stderr, err)
		}
		if err := json.NewEncoder(out).Encode(map[string]bool{"paired": true}); err != nil {
			return report(stderr, errors.New("cannot write pairing status"))
		}
		return 0
	}
	grant := os.Getenv("STARRY_DEVICE_GRANT")
	if *localFile != "" {
		grant = localGrant
	}
	if *file != "" {
		raw, err := readFile(*file, 256, true)
		if err != nil {
			return report(stderr, errors.New("cannot read private device grant"))
		}
		grant = string(raw)
	}
	if action == "import-target" {
		cap, err := c.DraftImportTarget(ctx, grant)
		if err != nil {
			return report(stderr, err)
		}
		return reportDeviceJSON(out, stderr, cap)
	}
	if action == "import-status" {
		outcome, err := c.ImportDraftStatus(ctx, grant, draft)
		if err != nil {
			return report(stderr, err)
		}
		return reportDeviceJSON(out, stderr, outcome)
	}
	if action == "import-draft" {
		return importDeviceDraft(ctx, c, grant, draft, draftInput, out, stderr)
	}
	if action == "reference-register" || action == "reference-release" {
		result, err := c.EditionReference(ctx, grant, edition, clientKey, referenceKey, action == "reference-release")
		if err != nil {
			return report(stderr, err)
		}
		return reportDeviceJSON(out, stderr, result)
	}
	if action == "removal-preview" {
		result, err := c.RemovalPreview(ctx, grant, edition)
		if err != nil {
			return report(stderr, err)
		}
		return reportDeviceJSON(out, stderr, result)
	}
	if action == "edition-remove" {
		result, err := c.RemoveEdition(ctx, grant, edition, removal)
		if err != nil {
			return report(stderr, err)
		}
		return reportDeviceJSON(out, stderr, result)
	}
	if action == "source-graph" {
		result, err := c.SourceGraph(ctx, grant, fixed.ID)
		if err != nil {
			return report(stderr, err)
		}
		return reportDeviceJSON(out, stderr, result)
	}
	if action == "freeze" {
		result, err := c.Freeze(ctx, grant, fixed)
		if err != nil {
			return report(stderr, err)
		}
		return reportDeviceJSON(out, stderr, result)
	}
	if action == "copy-to-draft" {
		result, err := c.CopyToDraft(ctx, grant, edition, fixed.OperationID)
		if err != nil {
			return report(stderr, err)
		}
		return reportDeviceJSON(out, stderr, result)
	}
	if action == "operation" {
		result, err := c.FixedOperation(ctx, grant, fixed.OperationID)
		if err != nil {
			return report(stderr, err)
		}
		return reportDeviceJSON(out, stderr, result)
	}
	if action == "operation-cancel" {
		result, err := c.CancelFixedOperation(ctx, grant, fixed.OperationID)
		if err != nil {
			return report(stderr, err)
		}
		return reportDeviceJSON(out, stderr, result)
	}
	if action == "backup-repair" {
		ready, err := c.Repair(ctx, grant, edition, fixed.OperationID, archive, archiveSize)
		if err != nil {
			return report(stderr, err)
		}
		if err = json.NewEncoder(out).Encode(ready); err != nil {
			return report(stderr, errors.New("cannot write repaired edition status"))
		}
		return 0
	}
	if action == "backup-restore" {
		result, err := c.Restore(ctx, grant, edition, fixed.OperationID, archive, archiveSize)
		if err != nil {
			return report(stderr, err)
		}
		return reportDeviceJSON(out, stderr, result)
	}
	if action == "backup-export" {
		if err := privateNewPath(backup); err != nil {
			return report(stderr, err)
		}
		export, err := c.BeginExport(ctx, grant, edition)
		if err != nil {
			return report(stderr, err)
		}
		s, err := exportBackup(ctx, backup, edition, func(ctx context.Context, h string) (io.ReadCloser, error) {
			return c.OpenRead(ctx, grant, edition, h, export)
		})
		releaseContext, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		releaseErr := c.EndExport(releaseContext, grant, edition, export)
		cancel()
		if err != nil {
			return report(stderr, err)
		}
		if releaseErr != nil {
			return report(stderr, errors.New("complete backup published; source release unconfirmed and expires after inactivity"))
		}
		return writeBackupSummary(out, stderr, "exported", s)
	}
	if action == "list" {
		page, err := c.List(ctx, grant, after, limit)
		if err != nil {
			return report(stderr, err)
		}
		if err := json.NewEncoder(out).Encode(page); err != nil {
			return report(stderr, errors.New("cannot write edition list"))
		}
		return 0
	}
	if action == "install" {
		install.EditionID = edition
		install.ContextID = os.Getenv("STARRY_DEVICE_OFFICIAL_CONTEXT")
		ready, err := c.Install(ctx, grant, install)
		if err != nil {
			return report(stderr, err)
		}
		if err = json.NewEncoder(out).Encode(ready); err != nil {
			return report(stderr, errors.New("cannot write confirmed edition status"))
		}
		return 0
	}
	if action == "blob" && hash == "" {
		return report(stderr, errors.New("blob digest is required"))
	}
	raw, err := c.Read(ctx, grant, edition, hash)
	if err != nil {
		return report(stderr, err)
	}
	if n, err := out.Write(raw); err != nil || n != len(raw) {
		return report(stderr, errors.New("cannot write verified edition bytes"))
	}
	return 0
}

func readEditionInvitation(p string) (workspacehost.Config, string, error) {
	var cfg workspacehost.Config
	bad := errors.New("invalid or unprotected device edition invitation")
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || !plainPath(p) || !safeHostTree(p) {
		return cfg, "", bad
	}
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		return cfg, "", bad
	}
	raw, err := smallRegular(p, 16<<10)
	if err != nil {
		return cfg, "", bad
	}
	var invitation workspacehost.ReaderInvitation
	if transport.DecodeInput(raw, &invitation) != nil || invitation.Ticket == "" {
		return cfg, "", bad
	}
	if root := invitation.Connection.WorkspaceRoot; !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return cfg, "", bad
	}
	return invitation.Config(), invitation.Ticket, nil
}
