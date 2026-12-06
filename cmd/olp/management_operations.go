package main

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/mcp/tools"
	"github.com/tyk-swe/olp/internal/notifications"
	"github.com/tyk-swe/olp/internal/observability"
	"github.com/tyk-swe/olp/internal/promotion/admin"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
)

func (m Management) registerOperations(mux *http.ServeMux) {
	access.RegisterOpenAPI(mux)
	tools.NewMCP(m.Access, mux).Register(mux)
	notifications.NewManagement(m.Access, *m.core.policy, m.installationSecrets()).Register(mux)
	(&access.Overview{Access: m.Access}).Register(mux)
	(&observability.Management{Access: m.Access, Cache: m.health, Pool: m.Access.Pool, Fleet: m.fleetHealth()}).Register(mux)
}

func (m Management) registerPromotion(mux *http.ServeMux, providerServer *providers.Server) {
	admin.Register(mux, admin.Deps{
		Access:           m.Access,
		SignIn:           m.Identity,
		Egress:           m.core.policy,
		MCPExecutables:   m.core.mcpExecutables,
		Identity:         m.IdentityClient,
		Normalizer:       pricebook.NewNormalizer(vendors.Kind),
		Drafts:           providerServer,
		Secrets:          m.installationSecrets(),
		RuntimePublisher: publishRuntime,
	})
}
