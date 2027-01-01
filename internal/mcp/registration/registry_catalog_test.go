package registration

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
)

func TestEmbeddedRegistryCatalogValid(t *testing.T) {
	catalog, err := loadRegistryCatalog()
	if err != nil {
		t.Fatalf("loadRegistryCatalog() error = %v", err)
	}
	if strings.TrimSpace(catalog.Version) == "" {
		t.Fatal("catalog version must not be empty")
	}
	if len(catalog.Items) == 0 {
		t.Fatal("catalog items must not be empty")
	}

	seenSlugs := make(map[string]struct{}, len(catalog.Items))
	for _, entry := range catalog.Items {
		if entry.Slug == "" {
			t.Fatal("catalog entry has empty slug")
		}
		if _, dup := seenSlugs[entry.Slug]; dup {
			t.Fatalf("duplicate catalog slug %q", entry.Slug)
		}
		seenSlugs[entry.Slug] = struct{}{}

		if strings.TrimSpace(entry.DisplayName) == "" {
			t.Fatalf("entry %q missing display_name", entry.Slug)
		}
		if strings.TrimSpace(entry.Description) == "" {
			t.Fatalf("entry %q missing description", entry.Slug)
		}
		if strings.TrimSpace(entry.Category) == "" {
			t.Fatalf("entry %q missing category", entry.Slug)
		}
		if entry.Transport != "streamable_http" {
			t.Fatalf("entry %q transport = %q, want streamable_http", entry.Slug, entry.Transport)
		}
		if parsed, err := url.Parse(entry.Endpoint); err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			t.Fatalf("entry %q has invalid https endpoint %q", entry.Slug, entry.Endpoint)
		}
		if parsed, err := url.Parse(entry.DocumentationURL); err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			t.Fatalf("entry %q has invalid https documentation_url %q", entry.Slug, entry.DocumentationURL)
		}

		switch entry.AuthMode {
		case "oauth":
			if entry.OAuth == nil {
				t.Fatalf("entry %q has auth_mode=oauth without oauth metadata", entry.Slug)
			}
			if parsed, err := url.Parse(entry.OAuth.TokenEndpoint); err != nil || parsed.Scheme != "https" || parsed.Host == "" {
				t.Fatalf("entry %q has invalid oauth.token_endpoint %q", entry.Slug, entry.OAuth.TokenEndpoint)
			}
			if entry.OAuth.AuthorizationEndpoint != "" {
				if parsed, err := url.Parse(entry.OAuth.AuthorizationEndpoint); err != nil || parsed.Scheme != "https" || parsed.Host == "" {
					t.Fatalf("entry %q has invalid oauth.authorization_endpoint %q", entry.Slug, entry.OAuth.AuthorizationEndpoint)
				}
			}
			if entry.OAuth.DeviceAuthorizationEndpoint != "" {
				if parsed, err := url.Parse(entry.OAuth.DeviceAuthorizationEndpoint); err != nil || parsed.Scheme != "https" || parsed.Host == "" {
					t.Fatalf("entry %q has invalid oauth.device_authorization_endpoint %q", entry.Slug, entry.OAuth.DeviceAuthorizationEndpoint)
				}
			}
			if len(entry.OAuth.DefaultScopes) == 0 {
				t.Fatalf("entry %q missing oauth.default_scopes", entry.Slug)
			}
		case "bearer", "none":
			if entry.OAuth != nil {
				t.Fatalf("entry %q with auth_mode=%q should not set oauth metadata", entry.Slug, entry.AuthMode)
			}
		default:
			t.Fatalf("entry %q has unsupported auth_mode %q", entry.Slug, entry.AuthMode)
		}
	}
}

func TestListCatalogHandler(t *testing.T) {
	srv := &Server{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp-servers/catalog", http.NoBody)
	reply, err := srv.listCatalog(req, authz.Principal{})
	if err != nil {
		t.Fatalf("listCatalog() error = %v", err)
	}
	if reply.Status != http.StatusOK {
		t.Fatalf("listCatalog() status = %d, want %d", reply.Status, http.StatusOK)
	}
	catalog, ok := reply.Body.(RegistryCatalog)
	if !ok {
		t.Fatalf("listCatalog() body type = %T, want RegistryCatalog", reply.Body)
	}
	if catalog.Version != "1" || len(catalog.Items) == 0 {
		t.Fatalf("unexpected catalog response: %+v", catalog)
	}
}
