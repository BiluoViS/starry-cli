package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
)

const deviceHelp = `Device library (no Starry cloud login):
  device host-install --package ABS_COMPLETE_DISTRIBUTION --programs-sha256 TRUSTED_DIGEST [--program-directory ABS_PRIVATE_DIRECTORY]
  device host-start --workspace ABS_PRIVATE_DIRECTORY [--create] [--program-directory ABS_PRIVATE_DIRECTORY] [--foreground] [--port LOOPBACK_PORT] [--edition-pairing-file ABS_NEW_FILE]
  device host-start --workspace ABS_PRIVATE_DIRECTORY --programs-sha256 TRUSTED_DIGEST (CLI inside a complete distribution)
  device host-discover --workspace ABS_PRIVATE_DIRECTORY
  device host-stop --workspace ABS_PRIVATE_DIRECTORY --credential-file ABS_ADMIN_FILE
  device host-restart --workspace ABS_PRIVATE_DIRECTORY --credential-file ABS_ADMIN_FILE [--program-directory ABS_PRIVATE_DIRECTORY]
  device host-upgrade --workspace ABS_PRIVATE_DIRECTORY --credential-file ABS_ADMIN_FILE --package ABS_COMPLETE_DISTRIBUTION --programs-sha256 TRUSTED_DIGEST [--program-directory ABS_PRIVATE_DIRECTORY]
  device host-status --origin URL --workspace ID --instance ID --components SHA256
  device local-pair --workspace-root ABS_PRIVATE_DIRECTORY --ticket-file ABS_PRIVATE_TICKET --credential-file ABS_NEW_FILE [--scope editionRead]
  device local-reader-invite --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_ADMIN_FILE --output ABS_NEW_INVITATION
  device local-renew --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_PRIVATE_FILE
  device local-revoke --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_ADMIN_FILE --client-id ID
  device local-reference-authority --workspace-root ABS_PRIVATE_DIRECTORY --credential-file ABS_ADMIN_FILE --client-id ID --enabled=true|false
`

func runDevice(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 0 || len(args) == 1 && (args[0] == "--help" || args[0] == "help") {
		fmt.Fprint(out, deviceHelp)
		return 0
	}
	action := args[0]
	if action == "host-start" || action == "host-status" || action == "host-install" ||
		action == "host-discover" || action == "host-stop" || action == "host-restart" || action == "host-upgrade" {
		return runDeviceHost(ctx, args, out, stderr, os.Executable, detachedHost)
	}
	if action == "local-reader-invite" {
		return runLocalReaderInvite(ctx, args[1:], out, stderr)
	}
	if action == "local-pair" || action == "local-renew" || action == "local-revoke" || action == "local-reference-authority" {
		return runLocalPair(ctx, args, out, stderr)
	}
	return report(stderr, errors.New("unknown device action"))
}
