package native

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
	"github.com/tyk-swe/olp/internal/connectors/contracts/duplex"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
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

func (wildcardTestRuntime) CheckRouteFidelity(context.Context, routing.Route) error { return nil }

func TestNativeDuplexWildcardPrefixBindingAndRejection(t *testing.T) {
	t.Parallel()
	cred := uuid.NewString()
	ver := 1
	providerID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	provider := routing.Provider{
		ID:               providerID,
		Name:             "bedrock-duplex",
		Enabled:          true,
		ActiveCredential: &cred,
		VendorID:         "amazon-bedrock",
		RevisionID:       uuid.NewString(),
		Identity: config.Identity[string]{
			Kind:            "bedrock",
			ProfileID:       duplex.BedrockRealtime,
			ProfileRevision: connectors.ProfileRevision,
			Endpoint:        "https://bedrock-runtime.us-east-1.amazonaws.com",
			AuthMode:        "static",
			CloudRegion:     "us-east-1",
		},
		Capabilities: []routing.Capability{
			{Model: "amazon.nova-sonic-v1:0", Operation: "realtime", Surface: "native", Mode: "realtime"},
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
			"duplex/*": {
				ID:             routeID,
				Slug:           "duplex/*",
				Operations:     []string{"realtime"},
				OverallTimeout: 5000,
				MaxAttempts:    1,
				RoutingID:      routeID,
				RevisionID:     uuid.NewString(),
				Fidelity:       routing.RouteFidelity{Mode: routing.FidelityStrict},
				Targets: []routing.Target{{
					ID:            targetID,
					RoutingID:     targetID,
					ProviderID:    providerID,
					ProviderModel: "amazon.*",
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
			AllowedRoutes: []string{"duplex/*"},
		},
	}
	deps := resourcehttp.SurfaceDependencies{Entry: k.Entry, Retained: k.Retained, Plan: k.Plan, Settle: k.Settle, Sessions: k.Sessions}

	req := httptest.NewRequest(http.MethodGet, "/native/bedrock-realtime/sessions/duplex/nova-sonic-v1:0", nil)
	x := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.NativeDuplex, "realtime")
	k.Entry.BindAuthority(x, auth)
	tr := turn{surface: surface{kernel: deps}, r: req, x: x, authority: auth}
	route, e := tr.routeFor("duplex/nova-sonic-v1:0")
	if e != nil {
		t.Fatalf("native duplex routeFor(concrete) error = %+v", e)
	}
	if route.Slug != "duplex/*" || route.Targets[0].ProviderModel != "amazon.nova-sonic-v1:0" {
		t.Fatalf("bound duplex route = %+v", route)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pin, e := k.Retained.SelectPinSurface(ctx, x, route, "realtime", "native", "realtime", func(provider *routing.Provider, model string) bool {
		return provider.ProfileID == duplex.BedrockRealtime && provider.Supports(model, "realtime", "native", "realtime")
	})
	if e != nil {
		t.Fatalf("SelectPinSurface(native duplex) error = %+v", e)
	}
	if pin.Model != "amazon.nova-sonic-v1:0" || pin.Target.ProviderModel != "amazon.nova-sonic-v1:0" {
		t.Fatalf("native duplex pin model = (%q, %q), want amazon.nova-sonic-v1:0", pin.Model, pin.Target.ProviderModel)
	}

	if template, ok := x.Snapshot().DuplexTemplate(route, pin.Target.ID); !ok || template.Model() != pin.Model {
		t.Fatalf("missing duplex contract for %q", pin.Model)
	}

	xBad := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.NativeDuplex, "realtime")
	k.Entry.BindAuthority(xBad, auth)
	trBad := turn{surface: surface{kernel: deps}, r: req, x: xBad, authority: auth}
	if _, e := trBad.routeFor("duplex/*"); e == nil || e.Status != http.StatusNotFound {
		t.Fatalf("native duplex routeFor(\"duplex/*\") = %+v, want 404", e)
	}
}
