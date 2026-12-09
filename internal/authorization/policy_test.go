package authorization

import (
	"testing"
)

func TestViewerAuthorizationAppliesDynamicCapabilities(t *testing.T) {
	t.Parallel()

	viewer := Resolve(RoleUser, true)

	if viewer.Allows(CapabilityManagementUsersCreate) {
		t.Fatal("expected regular users to never receive management.users.create")
	}
	if !viewer.Allows(CapabilityAccountDeleteSelf) {
		t.Fatal("expected account.delete_self capability to be added when allowed")
	}
}

func TestViewerAuthorizationDeniesUnknownRole(t *testing.T) {
	t.Parallel()

	viewer := Resolve("auditor", true)
	if len(viewer.Capabilities) != 0 {
		t.Fatalf("expected unknown role to receive no capabilities, got %v", viewer.Capabilities)
	}
}
