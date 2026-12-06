package main

import (
	"context"

	"github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/code/sessions/accounts"
	"github.com/tyk-swe/olp/internal/code/sessions/allowance"
)

func (r *running) codeWorkers() []func(context.Context) {
	pool, core := r.stores.pool, r.core
	allowanceReader := &allowance.Reader{
		Pool: pool, Store: sessions.New(pool),
		Authorizer: &accounts.Authorizer{Pool: pool, Credentials: core.rt, Plugins: core.pluginHost},
		Egress:     core.policy,
		NetworkSecret: func(ctx context.Context, providerID, credentialID string) ([]byte, error) {
			return core.rt.NetworkSecret(ctx, nil, providerID, credentialID)
		},
		Log: r.log,
	}
	return []func(context.Context){allowanceReader.Run}
}
