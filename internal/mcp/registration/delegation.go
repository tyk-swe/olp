package registration

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/routing"
)

func validateDelegation(in *Input) error {
	if !in.Delegation.Valid() {
		return problem.Invalid("delegation", "Supply an HTTPS issuer and bounded audience.")
	}
	if in.Delegation != nil && in.OAuth == nil {
		return problem.Invalid("delegation", "Delegation requires personal OAuth grants.")
	}
	if in.DelegationPrivateKey == nil {
		return nil
	}
	if in.Delegation == nil {
		return problem.Invalid("delegation_private_key", "Configure delegation before supplying its signing key.")
	}
	key, err := secrets.MCPPrivateKey([]byte(*in.DelegationPrivateKey))
	if err != nil {
		return problem.Invalid("delegation_private_key", "Supply a PKCS8 Ed25519 private key.")
	}
	clear(key)
	return nil
}

func (s *Server) saveDelegationKey(ctx context.Context, tx pgx.Tx, in Input, previous *Definition) (*string, error) {
	if in.Delegation == nil {
		return nil, nil
	}
	if in.DelegationPrivateKey != nil {
		id := ids.New()
		material := []byte(*in.DelegationPrivateKey)
		defer clear(material)
		if err := s.secrets.Keys.Store(ctx, tx, s.secrets.Installation, id, secrets.MCPDelegationSigning, material, nil); err != nil {
			return nil, err
		}
		return &id, nil
	}
	if CanRetainDelegationKey(previous, in.Endpoint, in.Delegation) {
		return previous.DelegationKeyID, nil
	}
	return nil, problem.Invalid("delegation_private_key", "Supply this installation's signing key when enabling delegation or changing its endpoint, issuer, or audience.")
}

func CanRetainDelegationKey(previous *Definition, endpoint string, next *routing.MCPDelegation) bool {
	if previous == nil || previous.DelegationKeyID == nil || previous.Delegation == nil || next == nil {
		return false
	}
	return previous.Endpoint == endpoint && previous.Delegation.Issuer == next.Issuer && previous.Delegation.Audience == next.Audience
}
