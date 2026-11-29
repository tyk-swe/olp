package main

import (
	"context"

	"github.com/tyk-swe/olp/internal/codesessions"
	"github.com/tyk-swe/olp/internal/codesessions/codeaccounts"
	"github.com/tyk-swe/olp/internal/codesessions/codeallowance"
)

func (r *running) codeWorkers() []func(context.Context) {
	pool, core := r.stores.pool, r.core
	allowanceReader := &codeallowance.Reader{
		Pool: pool, Store: codesessions.New(pool),
		Authorizer: &codeaccounts.Authorizer{Pool: pool, Credentials: core.rt, Plugins: core.pluginHost},
		Egress:     core.policy,
		NetworkSecret: func(ctx context.Context, providerID, credentialID string) ([]byte, error) {
			return core.rt.NetworkSecret(ctx, nil, providerID, credentialID)
		},
		Log: r.log,
	}
	return []func(context.Context){allowanceReader.Run}
}
