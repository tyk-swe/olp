package main

import (
	"context"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/plugins"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/providers/grants"
)

func (m Management) registerProviders(mux *http.ServeMux, activated func(context.Context, pgx.Tx, string, string) error) *providers.Server {
	providerServer := providers.New(providers.Deps{
		Access: m.Access, Secrets: m.installationSecrets(), Egress: m.core.policy, Getenv: os.Getenv, ExternalSecrets: store.New(*m.core.policy, os.Getenv),
		Log: m.log, Plugins: m.core.pluginHost, Catalog: m.documents.catalog,
		Activated: activated,
		Quotas: func() providers.QuotaSource {
			if m.stores.shared == nil {
				return nil
			}
			return m.stores.shared.Fleet
		}(),
	})
	providerServer.Register(mux)
	plugins.NewAPI(m.Access, m.PluginRuntime, m.core.pluginHost, m.documents.pluginIndex, grants.RetireByPlugin).Register(mux)
	return providerServer
}
