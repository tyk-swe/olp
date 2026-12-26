package batches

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

func TestBatchesWildcardPrefixBindingAndRejection(t *testing.T) {
	t.Parallel()
	cred := uuid.NewString()
	ver := 1
	providerID := uuid.NewString()
	routeID := uuid.NewString()
	targetID := uuid.NewString()
	provider := routing.Provider{
		ID:               providerID,
		Name:             "bedrock-batch",
		Enabled:          true,
		ActiveCredential: &cred,
		RevisionID:       uuid.NewString(),
		Identity: config.Identity[string]{
			Kind:            "bedrock",
			ProfileID:       "bedrock-converse",
			ProfileRevision: connectors.ProfileRevision,
			Endpoint:        "https://bedrock-runtime.us-east-1.amazonaws.com",
			AuthMode:        "static",
			CloudRegion:     "us-east-1",
		},
		Capabilities: []routing.Capability{
			{Model: "us.anthropic.claude-sonnet-4-6", Operation: "batch", Surface: "native", Mode: "unary"},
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
			"batch/*": {
				ID:             routeID,
				Slug:           "batch/*",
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
					ProviderModel: "us.anthropic.*",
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
			AllowedRoutes: []string{"batch/*"},
		},
	}

	req := httptest.NewRequest(http.MethodPost, "/native/bedrock-converse/batches", nil)
	x := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.CloudBatch, "unary")
	k.Entry.BindAuthority(x, auth)
	route, e := batchRoute(x, auth, "batch/claude-sonnet-4-6", time.Now())
	if e != nil {
		t.Fatalf("batchRoute(concrete) error = %+v", e)
	}
	if route.Slug != "batch/*" || route.Targets[0].ProviderModel != "us.anthropic.claude-sonnet-4-6" {
		t.Fatalf("bound batch route = %+v", route)
	}
	pin, e := k.Retained.SelectPinSurface(t.Context(), x, route, "batch", "native", "unary", func(p *routing.Provider, model string) bool {
		return p.Supports(model, "batch", "native", "unary")
	})
	if e != nil {
		t.Fatalf("SelectPinSurface(batch) error = %+v", e)
	}
	if pin.Model != "us.anthropic.claude-sonnet-4-6" || pin.Target.ProviderModel != "us.anthropic.claude-sonnet-4-6" {
		t.Fatalf("batch pin model = (%q, %q), want us.anthropic.claude-sonnet-4-6", pin.Model, pin.Target.ProviderModel)
	}

	xBad := k.Entry.SessionCall(httptest.NewRecorder(), req, wire.CloudBatch, "unary")
	k.Entry.BindAuthority(xBad, auth)
	if _, e := batchRoute(xBad, auth, "batch/*", time.Now()); e == nil || e.Status != http.StatusNotFound {
		t.Fatalf("batchRoute(\"batch/*\") = %+v, want 404", e)
	}
}
