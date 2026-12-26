package resourcehttp

import (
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
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func TestNativeStateRouteWildcardPrefixBindingAndRejection(t *testing.T) {
	t.Parallel()
	cred := uuid.NewString()
	ver := 1
	providerID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	provider := routing.Provider{
		ID:               providerID,
		Name:             "anthropic-main",
		Enabled:          true,
		ActiveCredential: &cred,
		RevisionID:       uuid.NewString(),
		Identity: config.Identity[string]{
			Kind:            "anthropic",
			ProfileID:       "anthropic-messages",
			ProfileRevision: connectors.ProfileRevision,
			Endpoint:        "https://api.anthropic.com",
			AuthMode:        "api_key",
		},
		Capabilities: []routing.Capability{
			{Model: "claude-sonnet-4-6", Operation: "batch", Surface: "anthropic", Mode: "unary"},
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
			"anthropic/*": {
				ID:             routeID,
				Slug:           "anthropic/*",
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
		Runtime: testRuntime{installed: installed},
		Log:     slog.New(slog.DiscardHandler),
		Getenv:  func(string) string { return "" },
		Egress:  &egress.Policy{},
	}, kernel.Config{MaxBodyBytes: 64 << 10})
	svc := fileService(t, k)
	auth := authority.Authority{
		ID: uuid.NewString(),
		Policy: authority.KeyPolicy{
			Scopes:        []string{"inference"},
			AllowedRoutes: []string{"anthropic/*"},
		},
	}
	wording := StateRouteWording{MissingRoute: "missing", StrictRoute: "strict"}

	req := httptest.NewRequest(http.MethodPost, "/anthropic/v1/messages/batches", nil)
	req.Header.Set(kernel.StateRouteHeader, "anthropic/claude-sonnet-4-6")
	x := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.AnthropicBatch, "unary")
	k.Entry.BindAuthority(x, auth)
	route, e := svc.NativeStateRoute(x, auth, req, "", wording)
	if e != nil {
		t.Fatalf("NativeStateRoute(concrete) error = %+v", e)
	}
	if route.Slug != "anthropic/*" || route.Targets[0].ProviderModel != "claude-sonnet-4-6" {
		t.Fatalf("bound state route = %+v", route)
	}
	pin, e := svc.NativeStatePin(t.Context(), x, route, "anthropic")
	if e != nil {
		t.Fatalf("NativeStatePin(concrete) error = %+v", e)
	}
	if pin.Model != "claude-sonnet-4-6" || pin.Target.ProviderModel != "claude-sonnet-4-6" {
		t.Fatalf("state pin model = (%q, %q), want claude-sonnet-4-6", pin.Model, pin.Target.ProviderModel)
	}

	reqBad := httptest.NewRequest(http.MethodPost, "/anthropic/v1/messages/batches", nil)
	reqBad.Header.Set(kernel.StateRouteHeader, "anthropic/*")
	xBad := k.Entry.SessionCall(httptest.NewRecorder(), reqBad, wire.AnthropicBatch, "unary")
	k.Entry.BindAuthority(xBad, auth)
	if _, e := svc.NativeStateRoute(xBad, auth, reqBad, "", wording); e == nil || e.Status != http.StatusNotFound {
		t.Fatalf("NativeStateRoute(\"anthropic/*\") = %+v, want 404", e)
	}
}
