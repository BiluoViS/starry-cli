package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/allenvissong-source/starry-cli/pkg/workspacehost"
)

func runDeviceV1Control(ctx context.Context, args []string, out, stderr io.Writer) int {
	action := args[0]
	f := flag.NewFlagSet("device "+action, flag.ContinueOnError)
	f.SetOutput(io.Discard)

	workspace := f.String("workspace", "", "")
	workspaceID := f.String("workspace-id", "", "")
	operationID := f.String("operation-id", "", "")
	var operationKind string
	if action == "recover-admission" {
		f.StringVar(&operationKind, "operation-kind", "chat.send", "")
	}
	runID := f.String("run-id", "", "")
	authorityID := f.String("authority-id", "", "")
	callID := f.String("call-id", "", "")
	stepKey := f.String("step-key", "", "")
	expectedRev := f.Uint64("expected-revision", 0, "")
	targetStatus := f.String("target-status", "", "")
	opAction := f.String("action", "", "")
	outcomeClass := f.String("outcome-class", "", "")
	factSummary := f.String("fact-summary", "", "")
	unlockConflict := f.Bool("unlock-conflict-lock", false, "")
	auditID := f.String("audit-id", "", "")

	if err := f.Parse(args[1:]); err != nil || f.NArg() != 0 {
		return report(stderr, errors.New("invalid device "+action+" arguments"))
	}
	if *workspace == "" || !filepath.IsAbs(*workspace) || filepath.Clean(*workspace) != *workspace {
		return report(stderr, errors.New("provide an absolute --workspace directory"))
	}

	if action == "recover-admission" {
		invalid := *runID == "" && *operationID == ""
		if operationKind == "chat.compact" {
			invalid = *operationID == "" || *runID != ""
		} else if operationKind != "chat.send" {
			invalid = true
		}
		f.Visit(func(option *flag.Flag) {
			switch option.Name {
			case "workspace", "workspace-id", "operation-id", "run-id", "operation-kind":
			default:
				invalid = true
			}
		})
		if invalid {
			return report(stderr, errors.New("recover-admission requires the original --operation-id or --run-id in this workspace"))
		}
	} else if action == "reconcile-compaction" {
		invalid := *operationID == "" || *auditID == "" || *factSummary == ""
		f.Visit(func(option *flag.Flag) {
			switch option.Name {
			case "workspace", "workspace-id", "operation-id", "audit-id", "fact-summary":
			default:
				invalid = true
			}
		})
		if invalid {
			return report(stderr, errors.New("reconcile-compaction requires the original operation-id, audit-id and fact-summary only"))
		}
	} else if *operationID != "" {
		return report(stderr, errors.New("unexpected operation-id"))
	}
	canonicalRoot, err := canonicalWorkspaceRoot(*workspace)
	if err != nil {
		return report(stderr, err)
	}
	if canonicalRoot != *workspace {
		return report(stderr, errors.New("workspace root must be canonical and without links"))
	}
	_, owner, err := discoverLocalService(ctx, canonicalRoot)
	if err != nil {
		return report(stderr, err)
	}
	if owner == nil {
		return report(stderr, deviceFailure("host_not_running", "Host is not running for the selected workspace"))
	}
	if !owner.V1 || owner.V1Ticket == nil {
		return report(stderr, deviceFailure("host_incompatible", "device "+action+" requires a verified running V1 Host"))
	}
	ticket := *owner.V1Ticket
	client, err := workspacehost.NewV1HostClient(ticket)
	if err != nil {
		return report(stderr, err)
	}

	wsID := *workspaceID
	if wsID == "" {
		wsID = ticket.WorkspaceID
	}

	switch action {
	case "recover-admission":
		if operationKind == "chat.compact" {
			receipt, err := client.RecoverCompaction(ctx, wsID, *operationID)
			if err != nil {
				return report(stderr, err)
			}
			return writeJSONLine(out, stderr, receipt)
		}
		receipt, err := client.RecoverAdmission(ctx, wsID, *operationID, *runID)
		if err != nil {
			return report(stderr, err)
		}
		return writeJSONLine(out, stderr, receipt)
	case "reconcile-compaction":
		receipt, err := client.ReviewCompaction(ctx, wsID, *operationID, *auditID, *factSummary, ticket.PrincipalID)
		if err != nil {
			return report(stderr, err)
		}
		return writeJSONLine(out, stderr, receipt)
	case "diagnostics":
		diag, err := client.Diagnostics(ctx)
		if err != nil {
			return report(stderr, err)
		}
		return writeJSONLine(out, stderr, diag)
	case "reconcile-run":
		if *runID == "" || *targetStatus == "" || *factSummary == "" {
			return report(stderr, errors.New("reconcile-run requires --run-id, --target-status, and --fact-summary"))
		}
		res, err := client.ReconcileRun(ctx, wsID, *runID, *expectedRev, *targetStatus, *factSummary, *auditID)
		if err != nil {
			return report(stderr, err)
		}
		return writeJSONLine(out, stderr, res)
	case "reconcile-operation":
		if *authorityID == "" || *runID == "" || *callID == "" || *stepKey == "" ||
			*opAction == "" || *outcomeClass == "" || *factSummary == "" {
			return report(stderr, errors.New("reconcile-operation requires --authority-id, --run-id, --call-id, --step-key, --action, --outcome-class, and --fact-summary"))
		}
		res, err := client.ReconcileOperation(
			ctx,
			wsID,
			*authorityID,
			*runID,
			*callID,
			*stepKey,
			*expectedRev,
			*opAction,
			*outcomeClass,
			*factSummary,
			*unlockConflict,
			*auditID,
		)
		if err != nil {
			return report(stderr, err)
		}
		return writeJSONLine(out, stderr, res)
	default:
		return report(stderr, errors.New("unknown device V1 control action"))
	}
}

func writeJSONLine(out, stderr io.Writer, v any) int {
	raw, err := json.Marshal(v)
	if err != nil {
		return report(stderr, err)
	}
	_, _ = fmt.Fprintln(out, string(raw))
	return 0
}
