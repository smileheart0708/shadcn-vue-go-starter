package authorization

import "slices"

// roleCapabilities is the only place a role receives capabilities.
//
// Adding a role means two edits: one entry in the role table and one
// entry here. Anything that is not a plain role grant (policy-driven abilities,
// object-level relationships) belongs elsewhere on purpose.
var roleCapabilities = map[string][]Capability{
	RoleOwner: {
		CapabilitySystemSettingsRead,
		CapabilitySystemSettingsUpdate,
		CapabilityManagementUsersRead,
		CapabilityManagementUsersCreate,
		CapabilityManagementUsersUpdate,
		CapabilityManagementUsersDisable,
		CapabilityManagementUsersEnable,
		CapabilityManagementSystemLogsRead,
	},
	RoleUser: {},
}

// ViewerAuthorization is the domain view of what a role may do right now.
//
// It deliberately carries no JSON tags: transport shapes belong to httpapi, so
// renaming a response field never reaches into the permission model.
type ViewerAuthorization struct {
	Role         string
	Capabilities []Capability
}

// Resolve combines role grants with the current account policy. The highest role
// must retain access to the installation, even when self-deletion is enabled.
func Resolve(role string, selfDeletionEnabled bool) ViewerAuthorization {
	grants, known := roleCapabilities[role]
	capabilities := slices.Clone(grants)
	if known && selfDeletionEnabled && !IsHighestRole(role) {
		capabilities = append(capabilities, CapabilityAccountDeleteSelf)
	}
	slices.Sort(capabilities)
	return ViewerAuthorization{Role: role, Capabilities: capabilities}
}

func (v ViewerAuthorization) Allows(capability Capability) bool {
	return slices.Contains(v.Capabilities, capability)
}
