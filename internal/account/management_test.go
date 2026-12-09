package account

import (
	"slices"
	"testing"

	"main/internal/authorization"
)

func TestCanManageUserEnforcesRankBoundaries(t *testing.T) {
	t.Parallel()

	owner := ManagedUserTarget{UserID: 1, Role: authorization.RoleOwner, Status: StatusActive}
	user := ManagedUserTarget{UserID: 2, Role: authorization.RoleUser, Status: StatusActive}
	otherOwner := ManagedUserTarget{UserID: 3, Role: authorization.RoleOwner, Status: StatusActive}

	for _, tc := range []struct {
		name   string
		actor  ManagedUserTarget
		target ManagedUserTarget
		action ManagedUserAction
		want   bool
	}{
		{name: "owner manages user", actor: owner, target: user, action: ManagedUserActionUpdate, want: true},
		{name: "owner disables user", actor: owner, target: user, action: ManagedUserActionDisable, want: true},
		{name: "owner cannot manage self", actor: owner, target: owner, action: ManagedUserActionUpdate, want: false},
		{name: "owner cannot manage peer owner", actor: owner, target: otherOwner, action: ManagedUserActionUpdate, want: false},
		{name: "user cannot manage peer user", actor: user, target: ManagedUserTarget{UserID: 4, Role: authorization.RoleUser, Status: StatusActive}, action: ManagedUserActionDisable, want: false},
		{name: "user cannot manage owner", actor: user, target: owner, action: ManagedUserActionUpdate, want: false},
		{name: "unknown actor role is rejected", actor: ManagedUserTarget{UserID: 9, Role: "auditor", Status: StatusActive}, target: user, action: ManagedUserActionUpdate, want: false},
		{name: "unknown target role is rejected", actor: owner, target: ManagedUserTarget{UserID: 8, Role: "auditor", Status: StatusActive}, action: ManagedUserActionUpdate, want: false},
		{name: "empty target role is rejected", actor: owner, target: ManagedUserTarget{UserID: 7, Status: StatusActive}, action: ManagedUserActionUpdate, want: false},
		{name: "unknown action is rejected", actor: owner, target: user, action: ManagedUserAction("delete"), want: false},
	} {
		if got := CanManageUser(tc.actor, tc.target, tc.action); got != tc.want {
			t.Fatalf("%s: expected %v, got %v", tc.name, tc.want, got)
		}
	}
}

func TestManagedUserActionsFollowTargetStatus(t *testing.T) {
	t.Parallel()

	owner := ManagedUserTarget{UserID: 1, Role: authorization.RoleOwner, Status: StatusActive}

	for _, tc := range []struct {
		name   string
		target ManagedUserTarget
		want   []ManagedUserAction
	}{
		{
			name:   "active user exposes update and disable",
			target: ManagedUserTarget{UserID: 2, Role: authorization.RoleUser, Status: StatusActive},
			want:   []ManagedUserAction{ManagedUserActionUpdate, ManagedUserActionDisable},
		},
		{
			name:   "disabled user exposes update and enable",
			target: ManagedUserTarget{UserID: 2, Role: authorization.RoleUser, Status: StatusDisabled},
			want:   []ManagedUserAction{ManagedUserActionUpdate, ManagedUserActionEnable},
		},
		{
			name:   "self exposes nothing",
			target: owner,
			want:   []ManagedUserAction{},
		},
		{
			name:   "unknown status exposes only update",
			target: ManagedUserTarget{UserID: 3, Role: authorization.RoleUser, Status: "pending"},
			want:   []ManagedUserAction{ManagedUserActionUpdate},
		},
	} {
		got := ManagedUserActions(owner, tc.target)
		if got == nil {
			t.Fatalf("%s: expected a non-nil action slice", tc.name)
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("%s: expected %v, got %v", tc.name, tc.want, got)
		}
	}
}
