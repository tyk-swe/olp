package retained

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

type wildcardTestRuntime struct {
	kernel.Runtime
	installed *release.Release
}

func (rt wildcardTestRuntime) Release() *release.Release           { return rt.installed }
func (wildcardTestRuntime) GrantGeneration(string) int64           { return 0 }
func (wildcardTestRuntime) Eligibility(string) routing.Eligibility { return routing.Eligible }
func (wildcardTestRuntime) RoutingInputs() *signals.Inputs         { return nil }
func (wildcardTestRuntime) Secret(context.Context, *release.Release, string) ([]byte, int64, error) {
	return []byte("secret"), 1, nil
}

func TestRetainedWildcardPrefixBindingAndRejection(t *testing.T) {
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
			{Model: "gpt-4.1", Operation: "generation", Surface: "openai", Mode: "unary"},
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
			"retained/*": {
				ID:             routeID,
				Slug:           "retained/*",
				Operations:     []string{"generation"},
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
		Runtime: wildcardTestRuntime{installed: installed},
		Log:     slog.New(slog.DiscardHandler),
		Getenv:  func(string) string { return "" },
		Egress:  &egress.Policy{},
	}, kernel.Config{MaxBodyBytes: 64 << 10})
	auth := keyauthority.Authority{
		ID: uuid.NewString(),
		Policy: keyauthority.KeyPolicy{
			Scopes:        []string{"inference"},
			AllowedRoutes: []string{"retained/*"},
		},
	}
	s := surface{kernel: Dependencies{Entry: k.Entry, Retained: k.Retained, Settle: k.Settle}}

	req := httptest.NewRequest(http.MethodPost, "/v1/vector_stores", nil)
	x := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.File, "unary")
	k.Entry.BindAuthority(x, auth)
	route, e := s.admitRoute(x, auth, "retained/gpt-4.1", "generation", false)
	if e != nil {
		t.Fatalf("retained admitRoute(concrete) error = %+v", e)
	}
	if route.Slug != "retained/*" || route.Targets[0].ProviderModel != "gpt-4.1" {
		t.Fatalf("bound retained route = %+v", route)
	}
	pin, e := k.Retained.SelectPinSurface(t.Context(), x, route, "generation", "openai", "unary", func(p *routing.Provider, model string) bool {
		return p.Supports(model, "generation", "openai", "unary")
	})
	if e != nil {
		t.Fatalf("SelectPinSurface(retained) error = %+v", e)
	}
	if pin.Model != "gpt-4.1" || pin.Target.ProviderModel != "gpt-4.1" {
		t.Fatalf("retained pin model = (%q, %q), want gpt-4.1", pin.Model, pin.Target.ProviderModel)
	}

	xBad := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.File, "unary")
	k.Entry.BindAuthority(xBad, auth)
	if _, e := s.admitRoute(xBad, auth, "retained/*", "generation", false); e == nil || e.Status != http.StatusNotFound {
		t.Fatalf("retained admitRoute(\"retained/*\") = %+v, want 404", e)
	}
}
