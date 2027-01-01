package core

import (
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

func TestCompareHandoffRequiresReader(t *testing.T) {
	c, user := syntheticCore(t)
	delete(user.Roles, contract.RoleReader)
	if _, _, err := c.CompareHandoff(t.Context(), user, contract.CompareHandoffRequest{}); err != errForbidden {
		t.Fatalf("capture without reader: %v", err)
	}
}
