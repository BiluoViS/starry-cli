package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/allenvissong-source/starry-cli/pkg/actions"
)

func TestRemoteCommandHelpUsesSharedDescriptionWithoutCredentials(t *testing.T) {
	for _, d := range actions.All() {
		if d.Command == "" {
			continue
		}
		var stdout, stderr bytes.Buffer
		args := append(strings.Fields(d.Command), "--help")
		if status := Run(context.Background(), args, nil, &stdout, &stderr); status != 0 {
			t.Fatal(d.Command, status, stderr.String())
		}
		if !strings.Contains(stdout.String(), d.Name) || !strings.Contains(stdout.String(), d.Description) {
			t.Fatal("CLI lost the shared action description", d.Command)
		}
	}
}
