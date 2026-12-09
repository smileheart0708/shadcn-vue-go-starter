package authorization

import "testing"

// IsHighestRole is what object-level rules use instead of comparing against RoleOwner.
// Unknown and empty roles are never top-level; the declaration order itself is guarded by
// TestRolesAreOrderedByDescendingRank.
func TestIsHighestRole(t *testing.T) {
	t.Parallel()

	if !IsHighestRole(RoleOwner) {
		t.Fatal("expected owner to hold the highest rank")
	}
	if IsHighestRole(RoleUser) {
		t.Fatal("expected user not to hold the highest rank")
	}

	if IsHighestRole("auditor") {
		t.Fatal("expected unknown role not to hold the highest rank")
	}
	if IsHighestRole("") {
		t.Fatal("expected empty role not to hold the highest rank")
	}
}

func TestRoleRankRejectsUnknownRoles(t *testing.T) {
	t.Parallel()

	if _, ok := RoleRank("auditor"); ok {
		t.Fatal("expected unknown role to have no rank")
	}
	if _, ok := RoleRank(""); ok {
		t.Fatal("expected empty role to have no rank")
	}
	if _, ok := RoleRank(RoleOwner); !ok {
		t.Fatal("expected owner role to be ranked")
	}
}

func TestRolesAreOrderedByDescendingRank(t *testing.T) {
	t.Parallel()

	roles := Roles()
	if len(roles) < 2 {
		t.Fatalf("expected at least two roles, got %v", roles)
	}
	for index := 1; index < len(roles); index++ {
		if roles[index-1].Rank <= roles[index].Rank {
			t.Fatalf("expected roles ordered by descending rank, got %v", roles)
		}
	}

	// Roles returns a copy: mutating it must not corrupt the declaration.
	declaredRank := roles[0].Rank
	roles[0].Rank = -1
	if fresh := Roles(); fresh[0].Rank != declaredRank {
		t.Fatalf("expected Roles to return a defensive copy, got %v", fresh)
	}
}
