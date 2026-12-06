package main

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access/audit"
	"github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/projects/budgets"
	"github.com/tyk-swe/olp/internal/projects/settings"
)

func (m Management) registerAccess(mux *http.ServeMux) {
	m.Identity.Register(mux)
	projects.New(m.Access, m.stores.installation).Register(mux)
	settings.NewAPI(m.Access, m.stores.installation, publishRuntime).Register(mux)
	budgets.NewAPI(m.Access, m.stores.installation).Register(mux)
	keys.NewAPI(m.Access, m.serving.overlaps, m.core.auth).Register(mux)
	audit.NewAPI(m.Access).Register(mux)
}
