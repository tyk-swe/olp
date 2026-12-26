package openai

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type wildcardFileRuntime struct {
	kernel.Runtime
	installed *release.Release
}

func (rt wildcardFileRuntime) Release() *release.Release           { return rt.installed }
func (wildcardFileRuntime) GrantGeneration(string) int64           { return 0 }
func (wildcardFileRuntime) Eligibility(string) routing.Eligibility { return routing.Eligible }
func (wildcardFileRuntime) RoutingInputs() *signals.Inputs         { return nil }
func (wildcardFileRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte("secret"), 1, nil
}

func TestOpenAIFilesWildcardPrefixBindingAndRejection(t *testing.T) {
	t.Parallel()
	cred := uuid.NewString()
	ver := 1
	providerID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	provider := routing.Provider{
		ID:               providerID,
		Name:             "openai-main",
		Enabled:          true,
		ActiveCredential: &cred,
		RevisionID:       uuid.NewString(),
		Identity: config.Identity[string]{
			Kind:            "openai",
			ProfileID:       "openai-responses",
			ProfileRevision: connectors.ProfileRevision,
			Endpoint:        "https://api.openai.com/v1",
			AuthMode:        "api_key",
		},
		Capabilities: []routing.Capability{
			{Model: "gpt-4.1", Operation: "batch", Surface: "openai", Mode: "unary"},
		},
		Slots: []routing.Slot{{
			ID:                uuid.NewString(),
			Name:              "default",
			Enabled:           true,
			Weight:            1,
			CredentialID:      &cred,
			CredentialVersion: &ver,
		}},
	}
	snapshot := &routing.Snapshot{
		Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()},
		Providers:  map[string]routing.Provider{providerID: provider},
		Routes: map[string]routing.Route{
			"openai/*": {
				ID:             routeID,
				Slug:           "openai/*",
				Operations:     []string{"batch"},
				OverallTimeout: 5000,
				MaxAttempts:    1,
				RoutingID:      routeID,
				RevisionID:     uuid.NewString(),
				Fidelity:       routing.RouteFidelity{Mode: routing.FidelityTransformed},
				Targets: []routing.Target{{
					ID:            targetID,
					RoutingID:     targetID,
					ProviderID:    providerID,
					ProviderModel: "*",
					Weight:        100,
					Timeout:       5000,
				}},
			},
		},
	}
	installed, err := release.NewRelease(uuid.NewString(), 1, snapshot, nil)
	if err != nil {
		t.Fatal(err)
	}
	k := kernel.New(kernel.Options{
		Runtime: wildcardFileRuntime{installed: installed},
		Log:     slog.New(slog.DiscardHandler),
		Getenv:  func(string) string { return "" },
		Egress:  &egress.Policy{},
	}, kernel.Config{MaxBodyBytes: 64 << 10})
	auth := keyauthority.Authority{
		ID: uuid.NewString(),
		Policy: keyauthority.KeyPolicy{
			Scopes:        []string{"inference"},
			AllowedRoutes: []string{"openai/*"},
		},
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
	req.Header.Set(kernel.StateRouteHeader, "openai/gpt-4.1")
	x := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.File, "unary")
	k.Entry.BindAuthority(x, auth)
	route, e := uploadRoute(req, x)
	if e != nil {
		t.Fatalf("uploadRoute(concrete) error = %+v", e)
	}
	if route.Slug != "openai/*" || route.Targets[0].ProviderModel != "gpt-4.1" {
		t.Fatalf("bound upload route = %+v", route)
	}
	pin, e := k.Retained.SelectPinSurface(t.Context(), x, route, "batch", "openai", "unary", func(p *routing.Provider, model string) bool {
		return p.Supports(model, "batch", "openai", "unary")
	})
	if e != nil {
		t.Fatalf("SelectPinSurface(file upload) error = %+v", e)
	}
	if pin.Model != "gpt-4.1" || pin.Target.ProviderModel != "gpt-4.1" {
		t.Fatalf("file upload pin model = (%q, %q), want gpt-4.1", pin.Model, pin.Target.ProviderModel)
	}

	reqBad := httptest.NewRequest(http.MethodPost, "/v1/files", nil)
	reqBad.Header.Set(kernel.StateRouteHeader, "openai/*")
	xBad := k.Entry.SessionCall(httptest.NewRecorder(), reqBad, wire.File, "unary")
	k.Entry.BindAuthority(xBad, auth)
	if _, e := uploadRoute(reqBad, xBad); e == nil || e.Status != http.StatusNotFound {
		t.Fatalf("uploadRoute(\"openai/*\") = %+v, want 404", e)
	}
}
