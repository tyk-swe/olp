package release

import (
	"context"

	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/workload"
)

func (m *Manager) VerifyEntraUser(ctx context.Context, raw string, expected authority.Authority, issuer, audience string) (workload.UserAssertion, error) {
	if ctx.Err() != nil || expected.WorkloadIssuerID == nil || expected.EndUserDigest == "" {
		return workload.UserAssertion{}, ErrInvalidKey
	}
	current, err := m.Authenticate(raw)
	if err != nil || current.WorkloadIssuerID == nil || *current.WorkloadIssuerID != *expected.WorkloadIssuerID || current.ID != expected.ID || current.EndUserDigest != expected.EndUserDigest || current.WorkloadRevision != expected.WorkloadRevision {
		return workload.UserAssertion{}, ErrInvalidKey
	}
	token, parseErr := workload.Parse(raw)
	if parseErr != nil {
		return workload.UserAssertion{}, ErrInvalidKey
	}
	return token.EntraUser(issuer, audience)
}
