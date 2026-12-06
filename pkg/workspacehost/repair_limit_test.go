package workspacehost

import (
	"context"
	"strings"
	"testing"
)

type failIfRead struct{ t *testing.T }

func (r failIfRead) Read([]byte) (int, error) {
	r.t.Fatal("over-limit workspace repair opened the archive")
	return 0, nil
}

func TestOversizedRepairIsRejectedBeforePrivateSnapshot(t *testing.T) {
	var c Client
	_, err := c.Repair(context.Background(), "valid-fixture-grant", strings.Repeat("0", 64), "repair-limit", failIfRead{t}, MaxEditionRepairArchiveBytes+1)
	if err == nil {
		t.Fatal("accepted archive above the device Host repair limit")
	}
}

func TestRepairRequiresStableOperationBeforeReadingSnapshot(t *testing.T) {
	var c Client
	for _, operation := range []string{"", "../repair", strings.Repeat("x", 129)} {
		_, err := c.Repair(context.Background(), "fixture-admin", strings.Repeat("0", 64), operation, failIfRead{t}, 22)
		if err == nil {
			t.Fatal("accepted invalid repair operation")
		}
	}
}
