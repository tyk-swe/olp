package providers

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/providers/connection"
)

type credentialSource interface{ credentialSource() }

type pastedCredential string

type externalCredential store.Reference

func (pastedCredential) credentialSource() {}

func (externalCredential) credentialSource() {}

func decodeCredential(plain *string, reference *store.Reference) (credentialSource, error) {
	switch {
	case plain != nil && reference != nil:
		return nil, problem.Invalid("credential_reference", "Choose a sealed credential or an external reference.")
	case plain != nil:
		if err := connection.ValidCredential(*plain); err != nil {
			return nil, err
		}
		return pastedCredential(strings.TrimRight(*plain, "\r\n")), nil
	case reference != nil:
		if reference.Validate() != nil {
			return nil, problem.Invalid("credential_reference", "Use an immutable, version-pinned external credential reference.")
		}
		return externalCredential(*reference), nil
	}
	return nil, nil
}

// External references spend the installation's workload authority. An
// installation operator must approve the exact version for this provider;
// project managers may use approved versions but cannot introduce references.
func authorizeCredential(p authz.Principal, source credentialSource) error {
	if _, external := source.(externalCredential); external {
		return p.Authorize(authz.Settings)
	}
	return nil
}

func referencing(ctx context.Context, id string, source credentialSource) func(pgx.Tx, authz.Principal) (*record, error) {
	lock := changeable(ctx, id)
	return func(tx pgx.Tx, p authz.Principal) (*record, error) {
		if err := authorizeCredential(p, source); err != nil {
			return nil, err
		}
		return lock(tx, p)
	}
}
