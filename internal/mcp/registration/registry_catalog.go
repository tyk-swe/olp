package registration

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
)

//go:embed registry_catalog.json
var embeddedRegistryCatalog []byte

type RegistryCatalogOAuth struct {
	AuthorizationEndpoint       string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint               string   `json:"token_endpoint"`
	DeviceAuthorizationEndpoint string   `json:"device_authorization_endpoint,omitempty"`
	Audience                    string   `json:"audience,omitempty"`
	DefaultScopes               []string `json:"default_scopes"`
}

type RegistryCatalogEntry struct {
	Slug             string                `json:"slug"`
	DisplayName      string                `json:"display_name"`
	Description      string                `json:"description"`
	Category         string                `json:"category"`
	Transport        string                `json:"transport"`
	Endpoint         string                `json:"endpoint"`
	AuthMode         string                `json:"auth_mode"`
	OAuth            *RegistryCatalogOAuth `json:"oauth,omitempty"`
	DocumentationURL string                `json:"documentation_url"`
}

type RegistryCatalog struct {
	Version string                 `json:"version"`
	Items   []RegistryCatalogEntry `json:"items"`
}

var (
	registryCatalogOnce sync.Once
	registryCatalogData RegistryCatalog
	registryCatalogErr  error
)

func loadRegistryCatalog() (RegistryCatalog, error) {
	registryCatalogOnce.Do(func() {
		var parsed RegistryCatalog
		if err := json.Unmarshal(embeddedRegistryCatalog, &parsed); err != nil {
			registryCatalogErr = fmt.Errorf("parse embedded MCP server catalog: %w", err)
			return
		}
		registryCatalogData = parsed
	})
	return registryCatalogData, registryCatalogErr
}

func (s *Server) listCatalog(_ *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	catalog, err := loadRegistryCatalog()
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(catalog, ""), nil
}
