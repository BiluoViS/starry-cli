package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
)

func runLocalReaderInvite(ctx context.Context, args []string, out, stderr io.Writer) int {
	f := flag.NewFlagSet("local-reader-invite", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("workspace-root", "", "")
	credential := f.String("credential-file", "", "")
	destination := f.String("output", "", "")
	if f.Parse(args) != nil || f.NArg() != 0 || *credential == "" {
		return report(stderr, errors.New("a selected workspace, local administrator credential and new invitation file are required"))
	}
	if err := privateNewPath(*destination); err != nil {
		return report(stderr, err)
	}
	canonical, err := canonicalWorkspaceRoot(*root)
	if err != nil {
		return report(stderr, err)
	}
	c, grant, err := connectLocalCredential(ctx, canonical, *credential)
	if err != nil {
		return report(stderr, err)
	}
	file, err := os.OpenFile(*destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return report(stderr, errors.New("cannot reserve private invitation file"))
	}
	defer file.Close()
	created, err := file.Stat()
	if err != nil {
		return report(stderr, errors.New("cannot inspect private invitation file"))
	}
	done := false
	defer func() {
		if !done {
			_ = file.Close()
			if current, err := os.Lstat(*destination); err == nil && os.SameFile(current, created) {
				_ = os.Remove(*destination)
			}
		}
	}()
	invitation, err := c.IssueReaderInvitation(ctx, grant)
	if err != nil {
		return report(stderr, err)
	}
	if invitation.Connection.WorkspaceRoot != canonical {
		return report(stderr, errors.New("invitation does not match the selected workspace root"))
	}
	if current, err := os.Lstat(*destination); err != nil || !os.SameFile(current, created) || !plainPath(*destination) {
		return report(stderr, errors.New("private invitation file changed"))
	}
	if err := json.NewEncoder(file).Encode(invitation); err != nil {
		return report(stderr, errors.New("cannot write private invitation"))
	}
	if err := file.Sync(); err != nil {
		return report(stderr, errors.New("cannot sync private invitation"))
	}
	if err := file.Close(); err != nil {
		return report(stderr, errors.New("cannot close private invitation"))
	}
	if err := syncProgramDirectory(filepath.Dir(*destination)); err != nil {
		return report(stderr, errors.New("cannot sync private invitation directory"))
	}
	done = true
	return reportDeviceJSON(out, stderr, map[string]bool{"invitation_created": true})
}
