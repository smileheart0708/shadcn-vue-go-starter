package account

import (
	"context"

	"main/internal/authorization"
)

// These types carry no JSON tags on purpose: the wire shape belongs to internal/httpapi
// (see accountPoliciesResponse and publicAuthConfigResponse). A tag here would be a
// second, silently authoritative definition of the API contract — renaming a field for
// the domain would rename it on the wire and only the frontend zod schema would notice.
type Policies struct {
	PublicRegistrationEnabled         bool
	SelfServiceAccountDeletionEnabled bool
}

type PolicyUpdate struct {
	PublicRegistrationEnabled         *bool
	SelfServiceAccountDeletionEnabled *bool
}

func (s *Service) GetPolicies(ctx context.Context) (Policies, error) {
	return s.repository.GetPolicies(ctx)
}

func (s *Service) UpdatePolicies(ctx context.Context, input PolicyUpdate) (Policies, error) {
	return s.repository.UpdatePolicies(ctx, input)
}

func (p Policies) Authorization(role string) authorization.ViewerAuthorization {
	return authorization.Resolve(role, p.SelfServiceAccountDeletionEnabled)
}
